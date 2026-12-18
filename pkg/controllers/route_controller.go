/*
Copyright 2021.

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package controllers

import (
	"context"
	stderrors "errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"time"

	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/external-dns/endpoint"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	discoveryv1 "k8s.io/api/discovery/v1"

	anv1alpha1 "github.com/aws/aws-application-networking-k8s/pkg/apis/applicationnetworking/v1alpha1"
	"github.com/aws/aws-application-networking-k8s/pkg/aws"
	"github.com/aws/aws-application-networking-k8s/pkg/aws/services"
	"github.com/aws/aws-application-networking-k8s/pkg/config"
	"github.com/aws/aws-application-networking-k8s/pkg/controllers/eventhandlers"
	"github.com/aws/aws-application-networking-k8s/pkg/controllers/predicates"
	"github.com/aws/aws-application-networking-k8s/pkg/deploy"
	"github.com/aws/aws-application-networking-k8s/pkg/deploy/lattice"
	"github.com/aws/aws-application-networking-k8s/pkg/gateway"
	"github.com/aws/aws-application-networking-k8s/pkg/k8s"
	"github.com/aws/aws-application-networking-k8s/pkg/model/core"
	latticemodel "github.com/aws/aws-application-networking-k8s/pkg/model/lattice"
	lattice_runtime "github.com/aws/aws-application-networking-k8s/pkg/runtime"
	k8sutils "github.com/aws/aws-application-networking-k8s/pkg/utils"
	"github.com/aws/aws-application-networking-k8s/pkg/utils/gwlog"
)

var routeTypeToFinalizer = map[core.RouteType]string{
	core.HttpRouteType: "httproute.k8s.aws/resources",
	core.GrpcRouteType: "grpcroute.k8s.aws/resources",
	core.TlsRouteType:  "tlsroute.k8s.aws/resources",
}

type routeReconciler struct {
	routeType        core.RouteType
	log              gwlog.Logger
	client           client.Client
	scheme           *runtime.Scheme
	finalizerManager k8s.FinalizerManager
	eventRecorder    record.EventRecorder
	modelBuilder     gateway.LatticeServiceBuilder
	stackDeployer    deploy.StackDeployer
	stackMarshaller  deploy.StackMarshaller
	cloud            aws.Cloud
	// lastCrossNamespaceWarning records, per route (kind/namespace/name), the last
	// cross-namespace warning message emitted, so the Warning event is only re-emitted
	// when the set of unpermitted references changes. This avoids exhausting the route's
	// client-go event budget, which is shared across all Warning reasons on that object.
	lastCrossNamespaceWarning *sync.Map
}

const (
	LatticeAssignedDomainName = "application-networking.k8s.aws/lattice-assigned-domain-name"
	LatticeServiceArn         = "application-networking.k8s.aws/lattice-service-arn"
)

func RegisterAllRouteControllers(
	log gwlog.Logger,
	cloud aws.Cloud,
	finalizerManager k8s.FinalizerManager,
	mgr ctrl.Manager,
) error {
	mgrClient := mgr.GetClient()
	if err := eventhandlers.IndexRouteBackendRefs(context.Background(), mgr.GetFieldIndexer()); err != nil {
		return err
	}
	gwEventHandler := eventhandlers.NewEnqueueRequestGatewayEvent(log, mgrClient)
	svcEventHandler := eventhandlers.NewServiceEventHandler(log, mgrClient)

	routeInfos := []struct {
		routeType      core.RouteType
		gatewayApiType client.Object
	}{
		{core.HttpRouteType, &gwv1.HTTPRoute{}},
		{core.GrpcRouteType, &gwv1.GRPCRoute{}},
		{core.TlsRouteType, &gwv1.TLSRoute{}},
	}

	certDiscovery := services.NewCertificateDiscovery(cloud.ACM())

	referenceGrantServed, err := k8s.IsGVKSupported(mgr, gwv1.GroupVersion.String(), "ReferenceGrant")
	if err != nil {
		return err
	}
	if referenceGrantServed {
		if err := checkReferenceGrantAccess(context.TODO(), mgr.GetAPIReader()); err != nil {
			return err
		}
	} else {
		log.Infof(context.TODO(), "ReferenceGrant %s CRD is not served, so cross-namespace backendRefs are blocked", gwv1.GroupVersion.String())
	}
	gateway.SetReferenceGrantServed(referenceGrantServed)

	for _, routeInfo := range routeInfos {
		brTgBuilder := gateway.NewBackendRefTargetGroupBuilder(log, mgrClient)
		reconciler := routeReconciler{
			routeType:        routeInfo.routeType,
			log:              log,
			client:           mgrClient,
			scheme:           mgr.GetScheme(),
			finalizerManager: finalizerManager,
			eventRecorder:    mgr.GetEventRecorderFor(string(routeInfo.routeType) + "route"),
			modelBuilder:     gateway.NewLatticeServiceBuilder(log, mgrClient, brTgBuilder, certDiscovery, cloud.Lattice()),
			stackDeployer:    deploy.NewLatticeServiceStackDeploy(log, cloud, mgrClient),
			stackMarshaller:  deploy.NewDefaultStackMarshaller(),
			cloud:            cloud,

			lastCrossNamespaceWarning: &sync.Map{},
		}

		svcImportEventHandler := eventhandlers.NewServiceImportEventHandler(log, mgrClient)
		rgEventHandler := eventhandlers.NewReferenceGrantEventHandler(log, mgrClient)

		builder := ctrl.NewControllerManagedBy(mgr).
			For(routeInfo.gatewayApiType, builder.WithPredicates(predicate.Or(predicates.NewRouteChangedPredicate(), predicates.AdditionalTagsAnnotationChangedPredicate, predicates.AllowTakeoverFromAnnotationChangedPredicate, predicates.IdleTimeoutSecondsAnnotationChangedPredicate, predicates.DnsEndpointAnnotationChangedPredicate))).
			Watches(&gwv1.Gateway{}, gwEventHandler).
			Watches(&corev1.Service{}, svcEventHandler.MapToRoute(routeInfo.routeType)).
			Watches(&anv1alpha1.ServiceImport{}, svcImportEventHandler.MapToRoute(routeInfo.routeType)).
			Watches(&discoveryv1.EndpointSlice{}, svcEventHandler.MapToRoute(routeInfo.routeType)).
			WithOptions(controller.Options{
				MaxConcurrentReconciles: config.RouteMaxConcurrentReconciles,
			})

		if referenceGrantServed {
			builder.Watches(&gwv1.ReferenceGrant{}, rgEventHandler.MapToRoute(routeInfo.routeType))
		}

		if ok, err := k8s.IsGVKSupported(mgr, anv1alpha1.GroupVersion.String(), anv1alpha1.TargetGroupPolicyKind); ok {
			builder.Watches(&anv1alpha1.TargetGroupPolicy{}, svcEventHandler.MapToRoute(routeInfo.routeType))
		} else {
			if err != nil {
				return err
			}
			log.Infof(context.TODO(), "TargetGroupPolicy CRD is not installed, skipping watch")
		}

		if ok, err := k8s.IsGVKSupported(mgr, "externaldns.k8s.io/v1alpha1", "DNSEndpoint"); ok {
			builder.Owns(&endpoint.DNSEndpoint{})
		} else {
			if err != nil {
				return err
			}
			log.Infof(context.TODO(), "DNSEndpoint CRD is not installed, skipping watch")
		}

		err := builder.Complete(&reconciler)
		if err != nil {
			return err
		}
	}

	return nil
}

// checkReferenceGrantAccess fails startup when ReferenceGrants can't be listed: blocking every
// cross-namespace backendRef would break valid grants, and allowing them would skip the check.
func checkReferenceGrantAccess(ctx context.Context, reader client.Reader) error {
	err := reader.List(ctx, &gwv1.ReferenceGrantList{}, client.Limit(1))
	if apierrors.IsForbidden(err) {
		return fmt.Errorf("controller cannot list referencegrants.gateway.networking.k8s.io; "+
			"apply the controller ClusterRole from this release: %w", err)
	}
	return nil
}

func (r *routeReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	ctx = gwlog.StartReconcileTrace(ctx, r.log, "route", req.Name, req.Namespace)
	defer func() {
		gwlog.EndReconcileTrace(ctx, r.log)
	}()

	recErr := r.reconcile(ctx, req)
	return handleReconcileError(ctx, r.log, req.Name, recErr)
}

func (r *routeReconciler) reconcile(ctx context.Context, req ctrl.Request) error {
	route, err := r.getRoute(ctx, req)
	if err != nil {
		if apierrors.IsNotFound(err) {
			r.clearCrossNamespaceWarning(core.RouteKindForType(r.routeType), req.Namespace, req.Name)
		}
		return client.IgnoreNotFound(err)
	}

	if err = r.client.Get(ctx, req.NamespacedName, route.K8sObject()); err != nil {
		if apierrors.IsNotFound(err) {
			r.clearCrossNamespaceWarning(core.RouteKindForType(r.routeType), req.Namespace, req.Name)
		}
		return client.IgnoreNotFound(err)
	}

	if !r.isRouteRelevant(ctx, route) {
		r.clearCrossNamespaceWarning(route.GroupKind().Kind, route.Namespace(), route.Name())
		return nil
	}

	if !route.DeletionTimestamp().IsZero() {
		return r.reconcileDelete(ctx, req, route)
	} else {
		return r.reconcileUpsert(ctx, req, route)
	}
}

func (r *routeReconciler) reconcileDelete(ctx context.Context, req ctrl.Request, route core.Route) error {
	r.log.Infow(ctx, "reconcile, deleting", "name", req.Name)
	r.eventRecorder.Event(route.K8sObject(), corev1.EventTypeNormal,
		k8s.RouteEventReasonReconcile, "Deleting Reconcile")

	if _, err := r.buildAndDeployModel(ctx, route); err != nil {
		if k8s.IsInvalidServiceNameOverrideError(err) {
			r.log.Infof(ctx, "Route %s deletion proceeding, no VPC Lattice resources created due to error: %v", route.Name(), err)
		} else {
			return fmt.Errorf("failed to cleanup route %s, %s: %w", route.Name(), route.Namespace(), err)
		}
	}

	if err := updateRouteListenerStatus(ctx, r.client, route); err != nil {
		return err
	}

	r.log.Infow(ctx, "reconciled", "name", req.Name)
	r.clearCrossNamespaceWarning(route.GroupKind().Kind, route.Namespace(), route.Name())
	return r.finalizerManager.RemoveFinalizers(ctx, route.K8sObject(), routeTypeToFinalizer[r.routeType])
}

func (r *routeReconciler) getRoute(ctx context.Context, req ctrl.Request) (core.Route, error) {
	switch r.routeType {
	case core.HttpRouteType:
		return core.GetHTTPRoute(ctx, r.client, req.NamespacedName)
	case core.GrpcRouteType:
		return core.GetGRPCRoute(ctx, r.client, req.NamespacedName)
	case core.TlsRouteType:
		return core.GetTLSRoute(ctx, r.client, req.NamespacedName)
	default:
		return nil, fmt.Errorf("unknown route type for type %s", string(r.routeType))
	}
}

func updateRouteListenerStatus(ctx context.Context, k8sClient client.Client, route core.Route) error {
	gws, err := k8s.FindControlledParents(ctx, k8sClient, route)
	if len(gws) <= 0 {
		return fmt.Errorf("failed to get gateway for route %s: %w", route.Name(), err)
	}
	// TODO assume one parent for now and point to service network
	gw := gws[0]
	return UpdateGWListenerStatus(ctx, k8sClient, gw, route)

}

func (r *routeReconciler) isRouteRelevant(ctx context.Context, route core.Route) bool {
	if len(route.Spec().ParentRefs()) == 0 {
		r.log.Infof(ctx, "Ignore Route which has no ParentRefs gateway %s ", route.Name())
		return false
	}
	// if route has gateway parentRef that is controlled by lattice gateway controller,
	// then it is relevant
	gws, _ := k8s.FindControlledParents(ctx, r.client, route)
	return len(gws) > 0
}

func (r *routeReconciler) buildAndDeployModel(
	ctx context.Context,
	route core.Route,
) (core.Stack, error) {
	stack, err := r.modelBuilder.Build(ctx, route)

	if err != nil {
		r.eventRecorder.Event(route.K8sObject(), corev1.EventTypeWarning,
			k8s.RouteEventReasonFailedBuildModel, fmt.Sprintf("Failed build model due to %s", err))
		r.log.Infof(ctx, "buildAndDeployModel, Failed build model for %s due to %s", route.Name(), err)

		// Build failed
		// TODO continue deploy to trigger reconcile of stale Route and policy
		return nil, err
	}

	json, err := r.stackMarshaller.Marshal(stack)
	if err != nil {
		r.log.Errorf(ctx, "error on r.stackMarshaller.Marshal error %s", err)
	}

	r.log.Debugf(ctx, "stack: %s", json)

	if err := r.stackDeployer.Deploy(ctx, stack); err != nil {
		var requeueNeededAfter *lattice_runtime.RequeueNeededAfter
		if errors.As(err, &requeueNeededAfter) {
			r.eventRecorder.Event(route.K8sObject(), corev1.EventTypeNormal,
				k8s.RouteEventReasonRetryReconcile, "retry reconcile...")
		} else if _, isRuleQuota := lattice.AsRuleQuotaExceeded(err); !isRuleQuota {
			// rule quota failures get their own, more specific event from handleRuleQuotaExceeded
			r.eventRecorder.Event(route.K8sObject(), corev1.EventTypeWarning,
				k8s.RouteEventReasonFailedDeployModel, fmt.Sprintf("Failed deploy model due to %s", err))
		}
		// the partially deployed stack is returned so callers can still report what was created
		return stack, err
	}

	return stack, err
}

// serviceStatusFromStack extracts the ServiceStatus from the deployed stack.
// Each route produces exactly one Service in the stack, so we return the first with a non-nil Status.
func serviceStatusFromStack(stack core.Stack) *latticemodel.ServiceStatus {
	var resServices []*latticemodel.Service
	if err := stack.ListResources(&resServices); err != nil {
		return nil
	}
	for _, resSvc := range resServices {
		if resSvc.Status != nil {
			return resSvc.Status
		}
	}
	return nil
}

func (r *routeReconciler) findControlledParentRef(ctx context.Context, route core.Route) (gwv1.ParentReference, error) {
	gws, err := k8s.FindControlledParents(ctx, r.client, route)
	if len(gws) <= 0 {
		return gwv1.ParentReference{}, fmt.Errorf("failed to get gateway for route %s: %w", route.Name(), err)
	}
	// TODO assume one parent for now and point to service network
	gw := gws[0]
	for _, parentRef := range route.Spec().ParentRefs() {
		if string(parentRef.Name) == gw.Name {
			return parentRef, nil
		}
	}
	return gwv1.ParentReference{}, fmt.Errorf("parentRef not found for route %s", route.Name())
}

func (r *routeReconciler) setResolvedRefsFalse(ctx context.Context, route core.Route, reason, msg string) error {
	parentRef, err := r.findControlledParentRef(ctx, route)
	if err != nil {
		return err
	}
	route.Status().UpdateParentRefs(parentRef, config.LatticeGatewayControllerName)
	route.Status().UpdateRouteCondition(parentRef,
		r.newCondition(route, gwv1.RouteConditionResolvedRefs, gwv1.RouteConditionReason(reason), msg))
	if err := r.client.Status().Update(ctx, route.K8sObject()); err != nil {
		return fmt.Errorf("failed to update route status for %s: %w", reason, err)
	}
	return nil
}

func (r *routeReconciler) reconcileUpsert(ctx context.Context, req ctrl.Request, route core.Route) error {
	r.log.Infow(ctx, "reconcile, adding or updating", "name", req.Name)
	r.eventRecorder.Event(route.K8sObject(), corev1.EventTypeNormal,
		k8s.RouteEventReasonReconcile, "Adding/Updating Reconcile")

	if err := r.finalizerManager.AddFinalizers(ctx, route.K8sObject(), routeTypeToFinalizer[r.routeType]); err != nil {
		r.eventRecorder.Event(route.K8sObject(), corev1.EventTypeWarning, k8s.RouteEventReasonFailedAddFinalizer, fmt.Sprintf("Failed add finalizer due to %s", err))
	}

	if err := r.validateRoute(ctx, route); err != nil {
		// TODO: we suppose to stop reconciliation here, but that will create problem when
		// we delete Service and we suppose to delete TargetGroup, this validation will
		// throw error if Service is not found.  For now just update route status and log
		// error.
		r.log.Infof(ctx, "route: %s: %s", route.Name(), err)
	}

	r.reportUnpermittedCrossNamespaceRefs(ctx, route)

	backendRefIPFamiliesErr := r.validateBackendRefsIpFamilies(ctx, route)

	if backendRefIPFamiliesErr != nil {
		httpRouteOld := route.DeepCopy()
		parentRef, err := r.findControlledParentRef(ctx, route)
		if err != nil {
			return err
		}

		route.Status().UpdateParentRefs(parentRef, config.LatticeGatewayControllerName)
		removePartiallyInvalid(route, &parentRef)
		route.Status().UpdateRouteCondition(parentRef, metav1.Condition{
			Type:               string(gwv1.RouteConditionAccepted),
			Status:             metav1.ConditionFalse,
			ObservedGeneration: route.K8sObject().GetGeneration(),
			Reason:             string(gwv1.RouteReasonUnsupportedValue),
			Message:            "Dual stack Service is not supported",
		})

		if err := r.client.Status().Patch(ctx, route.K8sObject(), client.MergeFrom(httpRouteOld.K8sObject())); err != nil {
			return errors.Wrapf(err, "failed to update httproute status")
		}

		return backendRefIPFamiliesErr
	}

	stack, err := r.buildAndDeployModel(ctx, route)
	if err != nil {
		if services.IsConflictError(err) {
			// Stop reconciliation of this route if the route cannot be owned / has conflict
			parentRef, parentRefErr := r.findControlledParentRef(ctx, route)
			if parentRefErr != nil {
				// if parentRef not found, we cannot update route status
				return parentRefErr
			}
			route.Status().UpdateParentRefs(parentRef, config.LatticeGatewayControllerName)
			removePartiallyInvalid(route, &parentRef)
			route.Status().UpdateRouteCondition(parentRef, metav1.Condition{
				Type:               string(gwv1.RouteConditionAccepted),
				Status:             metav1.ConditionFalse,
				ObservedGeneration: route.K8sObject().GetGeneration(),
				Reason:             "Conflicted",
				Message:            err.Error(),
			})
			if err = r.client.Status().Update(ctx, route.K8sObject()); err != nil {
				return fmt.Errorf("failed to update route status for conflict due to err %w", err)
			}
			return nil
		}
		if stderrors.Is(err, gateway.ErrCertificateNotFound) {
			parentRef, parentRefErr := r.findControlledParentRef(ctx, route)
			if parentRefErr != nil {
				return parentRefErr
			}
			route.Status().UpdateParentRefs(parentRef, config.LatticeGatewayControllerName)
			removePartiallyInvalid(route, &parentRef)
			route.Status().UpdateRouteCondition(parentRef, metav1.Condition{
				Type:               string(gwv1.RouteConditionAccepted),
				Status:             metav1.ConditionFalse,
				ObservedGeneration: route.K8sObject().GetGeneration(),
				Reason:             "CertificateNotFound",
				Message:            err.Error(),
			})
			if statusErr := r.client.Status().Update(ctx, route.K8sObject()); statusErr != nil {
				return fmt.Errorf("failed to update route status: %w", statusErr)
			}
			return lattice_runtime.NewRequeueNeededAfter("certificate not found, retrying", 1*time.Minute)
		}
		if ruleQuotaErr, ok := lattice.AsRuleQuotaExceeded(err); ok {
			return r.handleRuleQuotaExceeded(ctx, route, stack, ruleQuotaErr)
		}
		switch {
		case k8s.IsInvalidExternalTargetGroupError(err):
			if statusErr := r.setResolvedRefsFalse(ctx, route, "InvalidExternalTargetGroup", err.Error()); statusErr != nil {
				return statusErr
			}
			return ErrExternalTargetGroupInvalid
		case k8s.IsConflictingServiceImportAnnotationsError(err):
			if statusErr := r.setResolvedRefsFalse(ctx, route, "ConflictingServiceImportAnnotations", err.Error()); statusErr != nil {
				return statusErr
			}
			return ErrConflictingServiceImportConfig
		case k8s.IsExternalTargetGroupNotFoundError(err):
			if statusErr := r.setResolvedRefsFalse(ctx, route, "ExternalTargetGroupNotFound", err.Error()); statusErr != nil {
				return statusErr
			}
			return lattice_runtime.NewRequeueNeededAfter("external target group not found, retrying", 1*time.Minute)
		}
		return err
	}

	r.eventRecorder.Event(route.K8sObject(), corev1.EventTypeNormal,
		k8s.RouteEventReasonDeploySucceed, "Adding/Updating reconcile Done!")

	// everything was applied, so a PartiallyInvalid condition from an earlier quota failure is stale
	if removePartiallyInvalid(route, nil) {
		if err := r.client.Status().Update(ctx, route.K8sObject()); err != nil {
			return err
		}
	}

	svcStatus := serviceStatusFromStack(stack)
	if err := r.updateRouteStatusWithServiceInfo(ctx, route, svcStatus); err != nil {
		return err
	}

	// TODO: UpdateGWListenerStatus calls ListAllRoutes() (3 List API calls). With concurrent
	// reconciles, this can cause transient count inaccuracies that self-correct on next reconcile.
	// Consider debouncing gateway status updates or using an informer cache.
	if err := updateRouteListenerStatus(ctx, r.client, route); err != nil {
		r.log.Warnf(ctx, "failed to update gateway listener status: %v", err)
	}

	r.log.Infow(ctx, "reconciled", "name", req.Name)
	return nil
}

func (r *routeReconciler) handleRuleQuotaExceeded(ctx context.Context, route core.Route, stack core.Stack, ruleErr *lattice.RuleQuotaExceededError) error {
	msg := droppedRulesMessage(ruleErr)
	if quotaErr, ok := services.AsServiceQuotaExceeded(ruleErr); ok && quotaErr.Message != nil {
		msg = fmt.Sprintf("%s. VPC Lattice error: %s", msg, *quotaErr.Message)
	}
	r.log.Warnf(ctx, "route %s/%s: %s", route.Namespace(), route.Name(), msg)

	alreadyReported := false
	var quotaSince time.Time
	// the spec forbids PartiallyInvalid on a parent that did not accept the route
	parents := route.Status().Parents()
	for i := range parents {
		if parents[i].ControllerName != config.LatticeGatewayControllerName ||
			!meta.IsStatusConditionTrue(parents[i].Conditions, string(gwv1.RouteConditionAccepted)) {
			continue
		}
		if cnd := meta.FindStatusCondition(parents[i].Conditions, string(gwv1.RouteConditionPartiallyInvalid)); cnd != nil {
			if cnd.Message == msg {
				alreadyReported = true
			}
			if cnd.Status == metav1.ConditionTrue && cnd.Reason == k8s.RouteEventReasonServiceQuotaExceeded &&
				(quotaSince.IsZero() || cnd.LastTransitionTime.Time.Before(quotaSince)) {
				quotaSince = cnd.LastTransitionTime.Time
			}
		}
		parents[i].Conditions = k8sutils.GetNewConditions(parents[i].Conditions, metav1.Condition{
			Type:               string(gwv1.RouteConditionPartiallyInvalid),
			Status:             metav1.ConditionTrue,
			ObservedGeneration: route.K8sObject().GetGeneration(),
			// same reason as the event on purpose, so both can be found by one name
			Reason:  k8s.RouteEventReasonServiceQuotaExceeded,
			Message: msg,
		})
	}
	if err := r.client.Status().Update(ctx, route.K8sObject()); err != nil {
		return fmt.Errorf("failed to update route status for quota exceeded: %w", err)
	}
	// Warning events on a route share one client-go spam budget, so repeating an unchanged one on every retry
	// would crowd out other warnings, such as the ReferenceGrant one.
	if !alreadyReported {
		r.eventRecorder.Event(route.K8sObject(), corev1.EventTypeWarning, k8s.RouteEventReasonServiceQuotaExceeded, msg)
	}

	// the service itself is live, so still publish its ARN/DNS and the Gateway listener status
	if stack != nil {
		if err := r.updateRouteStatusWithServiceInfo(ctx, route, serviceStatusFromStack(stack)); err != nil {
			return err
		}
		if err := updateRouteListenerStatus(ctx, r.client, route); err != nil {
			r.log.Warnf(ctx, "failed to update gateway listener status: %v", err)
		}
	}
	// The quota can be raised out of band, so retry on a timer instead of waiting for a spec change. Each retry
	// is a full deploy, so the interval grows with how long the route has been over quota.
	retryAfter := quotaRetryInterval(quotaSince, time.Now())
	if ruleErr.TargetsPending {
		// pod readiness gates are waiting on target health; a long wait would stall rollouts past their deadline
		retryAfter = quotaRetryMinInterval
	}
	return lattice_runtime.NewRequeueNeededAfter("service quota exceeded, retrying", retryAfter)
}

const (
	quotaRetryMinInterval = 1 * time.Minute
	quotaRetryMaxInterval = 15 * time.Minute
)

// quotaRetryInterval returns the time since the route went over quota, clamped to [1m, 15m]. Retries are
// therefore about 1m, 1m, 2m, 4m, 8m, then every 15m, without keeping a counter.
func quotaRetryInterval(since, now time.Time) time.Duration {
	if since.IsZero() {
		return quotaRetryMinInterval
	}
	return min(max(now.Sub(since), quotaRetryMinInterval), quotaRetryMaxInterval)
}

// droppedRulesMessage builds the PartiallyInvalid message. The Gateway API requires it to start with
// "Dropped Rule" and say which rules were dropped. A rule that could not be updated is listed separately,
// because it keeps its previous backends.
func droppedRulesMessage(ruleErr *lattice.RuleQuotaExceededError) string {
	// a rule that is dropped on several listeners is listed once, with all of its listeners
	type entry struct {
		lattice.DroppedRule
		listeners []string
	}
	type key struct {
		index      int
		notUpdated bool
	}
	byKey := map[key]*entry{}
	var notCreated, notUpdated []*entry
	for _, d := range ruleErr.Dropped {
		k := key{d.RuleIndex, d.NotUpdated}
		e, ok := byKey[k]
		if !ok {
			e = &entry{DroppedRule: d}
			byKey[k] = e
			if d.NotUpdated {
				notUpdated = append(notUpdated, e)
			} else {
				notCreated = append(notCreated, e)
			}
		}
		e.listeners = append(e.listeners, fmt.Sprintf("%s:%d", d.ListenerProtocol, d.ListenerPort))
	}
	list := func(entries []*entry) string {
		sort.Slice(entries, func(i, j int) bool { return entries[i].RuleIndex < entries[j].RuleIndex })
		var listed []string
		for _, e := range entries {
			id := fmt.Sprintf("rules[%d]", e.RuleIndex)
			if e.RuleName != "" {
				id = fmt.Sprintf("%s %q", id, e.RuleName)
			}
			listed = append(listed, fmt.Sprintf("%s (priority %d, listener %s)", id, e.Priority, strings.Join(e.listeners, ", ")))
		}
		return strings.Join(listed, ", ")
	}

	parts := []string{"Dropped Rule: a VPC Lattice service quota was exceeded, so some rule changes were not applied and will be retried"}
	if len(notCreated) > 0 {
		parts = append(parts, "Not created: "+list(notCreated))
	}
	if len(notUpdated) > 0 {
		parts = append(parts, "Not updated, still using their previous backends: "+list(notUpdated))
	}
	if ruleErr.Applied > 0 {
		parts = append(parts, "All other rules were applied")
	}
	return strings.Join(parts, ". ")
}

// removePartiallyInvalid removes the PartiallyInvalid condition from the given parent, or from every parent
// this controller owns if parentRef is nil, and reports whether anything was removed.
func removePartiallyInvalid(route core.Route, parentRef *gwv1.ParentReference) bool {
	removed := false
	parents := route.Status().Parents()
	for i := range parents {
		if parents[i].ControllerName != config.LatticeGatewayControllerName ||
			(parentRef != nil && parents[i].ParentRef.Name != parentRef.Name) {
			continue
		}
		if meta.RemoveStatusCondition(&parents[i].Conditions, string(gwv1.RouteConditionPartiallyInvalid)) {
			removed = true
		}
	}
	return removed
}

func (r *routeReconciler) updateRouteStatusWithServiceInfo(ctx context.Context, route core.Route, svcStatus *latticemodel.ServiceStatus) error {
	if svcStatus == nil {
		return nil
	}

	routeOld := route.DeepCopy()

	// Initialize annotations map if it doesn't exist
	if len(route.K8sObject().GetAnnotations()) == 0 {
		route.K8sObject().SetAnnotations(make(map[string]string))
	}

	if svcStatus.Arn != "" {
		route.K8sObject().GetAnnotations()[LatticeServiceArn] = svcStatus.Arn
		r.log.Debugf(ctx, "Updated route %s-%s with service ARN %s", route.Name(), route.Namespace(), svcStatus.Arn)
	}

	if svcStatus.Dns != "" {
		route.K8sObject().GetAnnotations()[LatticeAssignedDomainName] = svcStatus.Dns
		r.log.Debugf(ctx, "Updated route %s-%s with DNS %s", route.Name(), route.Namespace(), svcStatus.Dns)
	}

	if err := r.client.Patch(ctx, route.K8sObject(), client.MergeFrom(routeOld.K8sObject())); err != nil {
		return fmt.Errorf("failed to update route annotations due to err %w", err)
	}

	r.log.Debugf(ctx, "Successfully updated route %s-%s with service information", route.Name(), route.Namespace())
	return nil
}

func (r *routeReconciler) validateBackendRefsIpFamilies(ctx context.Context, route core.Route) error {
	rules := route.Spec().Rules()

	for _, rule := range rules {
		backendRefs := rule.BackendRefs()

		for _, backendRef := range backendRefs {
			// For now we skip checking service import
			if *backendRef.Kind() == "ServiceImport" {
				continue
			}

			if allowed, err := gateway.IsBackendRefAllowedByReferenceGrant(ctx, r.client, route, backendRef); err != nil || !allowed {
				continue
			}

			svc, err := gateway.GetServiceForBackendRef(ctx, r.client, route, backendRef)
			if err != nil {
				// Ignore error since Service might not be created yet
				continue
			}

			if len(svc.Spec.IPFamilies) > 1 {
				return errors.New("Invalid IpFamilies, Lattice Target Group doesn't support dual stack ip addresses")
			}
		}
	}

	return nil
}

func (r *routeReconciler) reportUnpermittedCrossNamespaceRefs(ctx context.Context, route core.Route) {
	if r.lastCrossNamespaceWarning == nil {
		return
	}

	var targets []string
	seen := map[string]bool{}
	evalFailed := false
	for _, rule := range route.Spec().Rules() {
		for _, backendRef := range rule.BackendRefs() {
			if backendRef.Namespace() == nil || string(*backendRef.Namespace()) == route.Namespace() {
				continue
			}

			allowed, err := gateway.IsBackendRefAllowedByReferenceGrant(ctx, r.client, route, backendRef)
			if err != nil {
				evalFailed = true
				r.log.Warnw(ctx, "failed to evaluate ReferenceGrant for cross-namespace backendRef; skipping warning",
					"route", route.Namespace()+"/"+route.Name(),
					"backendRef", string(*backendRef.Namespace())+"/"+string(backendRef.Name()),
					"error", err)
				continue
			}
			if allowed {
				continue
			}

			kind := "Service"
			if backendRef.Kind() != nil {
				kind = string(*backendRef.Kind())
			}
			target := string(*backendRef.Namespace()) + "/" + string(backendRef.Name()) + " (" + kind + ")"
			if seen[target] {
				continue
			}
			seen[target] = true
			targets = append(targets, target)
		}
	}
	sort.Strings(targets)

	warnKey := route.GroupKind().Kind + "/" + route.Namespace() + "/" + route.Name()
	fullTargets := strings.Join(targets, ", ")

	if len(targets) == 0 {
		// Only forget the route once we are sure it has no unpermitted reference; a
		// transient evaluation error must not look like a fix.
		if !evalFailed {
			r.lastCrossNamespaceWarning.Delete(warnKey)
		}
		return
	}

	// The log line carries the complete target list on every reconcile; the event is only
	// re-emitted when the set of unpermitted references changes, so repeated reconciles do
	// not exhaust the route's shared Warning event budget.
	r.log.Warnw(ctx, "cross-namespace backendRefs not permitted by any ReferenceGrant",
		"route", route.Namespace()+"/"+route.Name(),
		"backendRefs", fullTargets)

	// A partial evaluation error must not rewrite the remembered set: a transient failure
	// must not look like a change. Still record it once if nothing is stored yet, so a
	// persistent error does not re-emit on every reconcile.
	if prev, known := r.lastCrossNamespaceWarning.Load(warnKey); known && (prev == fullTargets || evalFailed) {
		return
	}
	r.lastCrossNamespaceWarning.Store(warnKey, fullTargets)
	r.eventRecorder.Event(route.K8sObject(), corev1.EventTypeWarning,
		k8s.RouteEventReasonCrossNamespaceRefNotPermitted,
		fmt.Sprintf("backendRefs %s are in a different namespace than route %s/%s and no "+
			"ReferenceGrant permits them; they are not routed",
			summarizeTargets(targets), route.Namespace(), route.Name()))
}

func summarizeTargets(targets []string) string {
	const max = 10
	if len(targets) <= max {
		return strings.Join(targets, ", ")
	}
	return fmt.Sprintf("%s and %d more", strings.Join(targets[:max], ", "), len(targets)-max)
}

// clearCrossNamespaceWarning forgets the remembered warning for a route so a later
// unpermitted reference re-emits the event. Called when a route is deleted, becomes
// irrelevant, or no longer exists.
func (r *routeReconciler) clearCrossNamespaceWarning(routeKind, namespace, name string) {
	if r.lastCrossNamespaceWarning != nil {
		r.lastCrossNamespaceWarning.Delete(routeKind + "/" + namespace + "/" + name)
	}
}

var (
	ErrValidation                     = errors.New("validation")
	ErrParentRefsNotFound             = errors.New("parentRefs are not found")
	ErrRouteGKNotSupported            = errors.New("route GroupKind is not supported")
	ErrExternalTargetGroupInvalid     = errors.New("external target group annotation invalid; see route ResolvedRefs status")
	ErrConflictingServiceImportConfig = errors.New("conflicting ServiceImport annotations; see route ResolvedRefs status")
)

// Validation for route spec. Will validate and update route status. Returns error if not valid.
// Validation rules are suppose to be compliant to Gateway API Spec.
//
//	https://gateway-api.sigs.k8s.io/reference/spec/#gateway.networking.k8s.io%2fv1.RouteConditionType
//
// There are 3 condition types: Accepted, PartiallyInvalid, ResolvedRefs.
// Validation rejects the entire route if there is at least one invalid field. The only PartiallyInvalid use is
// handleRuleQuotaExceeded, which is set at deploy time; it is carried over below so it survives retries, and it
// is removed once a deploy fully succeeds or the route is rejected.
// Accepted type is related to parentRefs, and ResolvedRefs to backendRefs. These 2 are validated independently.
func (r *routeReconciler) validateRoute(ctx context.Context, route core.Route) error {
	parentRefsAccepted, err := r.validateRouteParentRefs(ctx, route)
	if err != nil {
		return err
	}

	resolvedRefsCnd, err := r.validateBackedRefs(ctx, route)
	if err != nil {
		return err
	}

	// we need to update each parentRef with backendRef status
	previousPartiallyInvalid := make(map[gwv1.ObjectName]metav1.Condition)
	for _, prev := range route.Status().Parents() {
		if cnd := meta.FindStatusCondition(prev.Conditions, string(gwv1.RouteConditionPartiallyInvalid)); cnd != nil {
			previousPartiallyInvalid[prev.ParentRef.Name] = *cnd
		}
	}

	parentRefsAcceptedResolvedRefs := make([]gwv1.RouteParentStatus, len(parentRefsAccepted))
	for i, rps := range parentRefsAccepted {
		meta.SetStatusCondition(&rps.Conditions, resolvedRefsCnd)
		// the spec forbids PartiallyInvalid on a route that is not accepted
		if cnd, ok := previousPartiallyInvalid[rps.ParentRef.Name]; ok && meta.IsStatusConditionTrue(rps.Conditions, string(gwv1.RouteConditionAccepted)) {
			meta.SetStatusCondition(&rps.Conditions, cnd)
		}
		parentRefsAcceptedResolvedRefs[i] = rps
	}

	route.Status().SetParents(parentRefsAcceptedResolvedRefs)

	err = r.client.Status().Update(ctx, route.K8sObject())
	if err != nil {
		return fmt.Errorf("validate route: %w", err)
	}

	if core.HasAllParentRefsRejected(route) {
		r.eventRecorder.Event(route.K8sObject(), corev1.EventTypeWarning,
			k8s.RouteEventReasonFailedBuildModel,
			"No VPC Lattice resources created. Route's parentRefs rejected by all Gateway listeners due to allowedRoutes policies. Check route status conditions for more detail.")
		return fmt.Errorf("%w: route has validation errors, see status", ErrValidation)
	}

	// Additional broader validation check for any issues
	if r.hasNotAcceptedCondition(route) {
		return fmt.Errorf("%w: route has validation errors, see status", ErrValidation)
	}

	return nil
}

// checks if route has at least single condition with status = false
func (r *routeReconciler) hasNotAcceptedCondition(route core.Route) bool {
	rps := route.Status().Parents()
	for _, ps := range rps {
		for _, cnd := range ps.Conditions {
			if cnd.Status != metav1.ConditionTrue {
				return true
			}
		}
	}
	return false
}

// Validation rules for route parentRefs
//
// Will ignore status update when:
// - parentRef does not exists, includes when parentRef Kind is not Gateway
//
// If parent GW exists will check:
// - NoMatchingParent: parentRef sectionName and port matches Listener name and port
// - NotAllowedByListeners: listener allowedRoutes.namespaces allows route
// - NotAllowedByListeners: listener allowedRoutes.kinds contains route GroupKind
// - NoMatchingListenerHostname: listener hostname matches one of route hostnames
func (r *routeReconciler) validateRouteParentRefs(ctx context.Context, route core.Route) ([]gwv1.RouteParentStatus, error) {
	if len(route.Spec().ParentRefs()) == 0 {
		return nil, ErrParentRefsNotFound
	}

	parentStatuses := []gwv1.RouteParentStatus{}
	gws, err := k8s.FindControlledParents(ctx, r.client, route)
	if len(gws) <= 0 {
		return nil, fmt.Errorf("failed to get gateway for route %s: %w", route.Name(), err)
	}
	// TODO assume one parent for now and point to service network
	gw := gws[0]
	for _, parentRef := range route.Spec().ParentRefs() {
		noMatchingParent := true
		noMatchingHostname := false
		notAllowedByAnyMatchingListener := true

		for _, listener := range gw.Spec.Listeners {
			if parentRef.Port != nil && *parentRef.Port != listener.Port {
				continue
			}
			if parentRef.SectionName != nil && *parentRef.SectionName != listener.Name {
				continue
			}
			noMatchingParent = false

			if !core.HostnamesIntersect(route, listener) {
				noMatchingHostname = true
				continue
			}

			allowed, err := core.IsRouteAllowedByListener(ctx, r.client, route, gw, listener)
			if err != nil {
				return nil, err
			}

			if allowed {
				notAllowedByAnyMatchingListener = false
				break
			}
		}

		parentStatus := gwv1.RouteParentStatus{
			ParentRef:      parentRef,
			ControllerName: config.LatticeGatewayControllerName,
			Conditions:     []metav1.Condition{},
		}

		var cnd metav1.Condition
		switch {
		case noMatchingParent:
			cnd = r.newCondition(route, gwv1.RouteConditionAccepted, gwv1.RouteReasonNoMatchingParent, "")
		case noMatchingHostname && notAllowedByAnyMatchingListener:
			cnd = r.newCondition(route, gwv1.RouteConditionAccepted, gwv1.RouteReasonNoMatchingListenerHostname,
				"No matching listener hostname for this route")
		case notAllowedByAnyMatchingListener:
			cnd = r.newCondition(route, gwv1.RouteConditionAccepted, gwv1.RouteReasonNotAllowedByListeners,
				"No matching listeners allow this route. Check Gateway listener allowedRoutes policies")
		default:
			cnd = r.newCondition(route, gwv1.RouteConditionAccepted, gwv1.RouteReasonAccepted, "")
		}
		meta.SetStatusCondition(&parentStatus.Conditions, cnd)
		parentStatuses = append(parentStatuses, parentStatus)
	}

	return parentStatuses, nil
}

// set of valid Kinds for Route Backend References
var validBackendKinds = k8sutils.NewSet("Service", "ServiceImport")

// validate route's backed references, will return non-accepted
// condition if at least one backendRef not in a valid state
func (r *routeReconciler) validateBackedRefs(ctx context.Context, route core.Route) (metav1.Condition, error) {
	var empty metav1.Condition
	for _, rule := range route.Spec().Rules() {
		for _, ref := range rule.BackendRefs() {
			kind := "Service"
			if ref.Kind() != nil {
				kind = string(*ref.Kind())
			}
			if !validBackendKinds.Contains(kind) {
				return r.newCondition(route, gwv1.RouteConditionResolvedRefs, gwv1.RouteReasonInvalidKind, kind), nil
			}

			namespace := route.Namespace()
			if ref.Namespace() != nil {
				namespace = string(*ref.Namespace())
			}

			allowed, err := gateway.IsBackendRefAllowedByReferenceGrant(ctx, r.client, route, ref)
			if err != nil {
				return empty, err
			}
			if !allowed {
				msg := fmt.Sprintf("backendRef %s/%s (%s) is not permitted by any ReferenceGrant", namespace, ref.Name(), kind)
				return r.newCondition(route, gwv1.RouteConditionResolvedRefs, gwv1.RouteReasonRefNotPermitted, msg), nil
			}

			objKey := types.NamespacedName{
				Namespace: namespace,
				Name:      string(ref.Name()),
			}
			var obj client.Object

			switch kind {
			case "Service":
				obj = &corev1.Service{}
			case "ServiceImport":
				obj = &anv1alpha1.ServiceImport{}
			default:
				return empty, fmt.Errorf("invalid backed end ref kind, must be validated before, kind=%s", kind)
			}
			err = r.client.Get(ctx, objKey, obj)
			if err != nil {
				if apierrors.IsNotFound(err) {
					msg := fmt.Sprintf("backendRef name: %s", ref.Name())
					return r.newCondition(route, gwv1.RouteConditionResolvedRefs, gwv1.RouteReasonBackendNotFound, msg), nil
				}
				continue
			}
			managedTg, err := r.referencesManagedTargetGroup(ctx, obj)
			if err != nil {
				return empty, err
			}
			if managedTg != nil {
				ownCluster := managedTg.ManagedBy == r.cloud.DefaultTags()[aws.TagManagedBy]
				msg := managedTargetGroupMessage(namespace, string(ref.Name()), managedTg, ownCluster)
				return r.newCondition(route, gwv1.RouteConditionResolvedRefs, gwv1.RouteReasonRefNotPermitted, msg), nil
			}
		}
	}
	return r.newCondition(route, gwv1.RouteConditionResolvedRefs, gwv1.RouteReasonResolvedRefs, ""), nil
}

// referencesManagedTargetGroup returns the managed target group obj's target-group-arn names, if any.
// Lookup errors are returned so status, like the model build, keeps its previous state.
func (r *routeReconciler) referencesManagedTargetGroup(ctx context.Context, obj client.Object) (*gateway.ManagedTargetGroup, error) {
	if r.cloud == nil {
		return nil, nil
	}
	arn := strings.TrimSpace(obj.GetAnnotations()[k8s.TargetGroupArnAnnotation])
	if _, ok := obj.(*anv1alpha1.ServiceImport); !ok || arn == "" {
		return nil, nil
	}
	if _, err := k8s.TargetGroupIdFromArn(arn); err != nil {
		// Reported by the model build as InvalidExternalTargetGroup.
		return nil, nil
	}
	tg, err := gateway.GetManagedTargetGroup(ctx, r.cloud.Lattice(), arn)
	if services.IsNotFoundError(err) || services.IsLatticeAPINotFoundErr(err) {
		// The model build reports it as ExternalTargetGroupNotFound; failing here would stop the
		// rest of the status update.
		return nil, nil
	}
	return tg, err
}

// managedTargetGroupMessage suggests a replacement and names only the route's own ServiceImport,
// so status reveals nothing about other namespaces.
func managedTargetGroupMessage(namespace, name string, tg *gateway.ManagedTargetGroup, ownCluster bool) string {
	prefix := fmt.Sprintf("ServiceImport %s/%s sets %s to a target group", namespace, name, k8s.TargetGroupArnAnnotation)
	importExport := "use a ServiceImport without " + k8s.TargetGroupArnAnnotation +
		", named after the exported Service or with " + k8s.ExportNameAnnotation +
		", in the export's namespace. If that is not this route's namespace, also add a ReferenceGrant there that allows this route"
	switch {
	case tg.Unreadable:
		return prefix + " whose tags the controller can't read, so it can't confirm the target group isn't " +
			"controller-managed. Allow the controller vpc-lattice:ListTagsForResource on it"
	case tg.SourceType == latticemodel.SourceTypeSvcExport:
		return prefix + " created for an exported Service. Instead, " + importExport
	case ownCluster:
		return prefix + " this controller created for a Kubernetes Service. Reference that Service with a backendRef " +
			"instead, with a ReferenceGrant if it is in another namespace"
	default:
		return prefix + " another cluster's controller created for a Kubernetes Service. Export that Service with a " +
			"ServiceExport in its cluster, then " + importExport
	}
}

func (r *routeReconciler) newCondition(route core.Route, t gwv1.RouteConditionType, reason gwv1.RouteConditionReason, msg string) metav1.Condition {
	status := metav1.ConditionTrue
	if reason != gwv1.RouteReasonAccepted && reason != gwv1.RouteReasonResolvedRefs {
		status = metav1.ConditionFalse
	}
	return metav1.Condition{
		Type:               string(t),
		Status:             status,
		ObservedGeneration: route.K8sObject().GetGeneration(),
		Reason:             string(reason),
		Message:            msg,
	}
}
