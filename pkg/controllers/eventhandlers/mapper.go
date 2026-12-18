package eventhandlers

import (
	"context"
	"fmt"

	anv1alpha1 "github.com/aws/aws-application-networking-k8s/pkg/apis/applicationnetworking/v1alpha1"
	k8sutils "github.com/aws/aws-application-networking-k8s/pkg/k8s"
	"github.com/aws/aws-application-networking-k8s/pkg/k8s/policyhelper"
	"github.com/aws/aws-application-networking-k8s/pkg/model/core"
	"github.com/aws/aws-application-networking-k8s/pkg/utils/gwlog"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
)

type resourceMapper struct {
	log    gwlog.Logger
	client client.Client
}

const (
	serviceKind       = "Service"
	serviceImportKind = "ServiceImport"
	gatewayKind       = "Gateway"
)

func (r *resourceMapper) ServiceToRoutes(ctx context.Context, svc *corev1.Service, routeType core.RouteType) []core.Route {
	if svc == nil {
		return nil
	}
	return r.backendRefToRoutes(ctx, svc, corev1.GroupName, serviceKind, routeType)
}

func (r *resourceMapper) ServiceImportToRoutes(ctx context.Context, svc *anv1alpha1.ServiceImport, routeType core.RouteType) []core.Route {
	if svc == nil {
		return nil
	}
	return r.backendRefToRoutes(ctx, svc, anv1alpha1.GroupName, serviceImportKind, routeType)
}

// ReferenceGrantToRoutes returns the routes of routeType that a change to grant may affect:
// routes in a namespace named by one of the grant's From entries that have a backendRef
// into the grant's namespace. It over-selects within those namespaces and lets each
// route's reconcile recompute correctness.
func (r *resourceMapper) ReferenceGrantToRoutes(ctx context.Context, grant *gwv1.ReferenceGrant, routeType core.RouteType) []core.Route {
	if grant == nil {
		return nil
	}

	var routes []core.Route
	seen := map[types.NamespacedName]bool{}
	for _, from := range grant.Spec.From {
		if from.Kind != gwv1.Kind(core.RouteKindForType(routeType)) {
			continue
		}
		fromNamespace := string(from.Namespace)
		for _, route := range r.listRoutesInNamespace(ctx, routeType, fromNamespace) {
			name := k8sutils.NamespacedName(route.K8sObject())
			if seen[name] {
				continue
			}
			if routeHasBackendRefIntoNamespace(route, grant.Namespace) {
				seen[name] = true
				routes = append(routes, route)
			}
		}
	}
	return routes
}

func (r *resourceMapper) listRoutesInNamespace(ctx context.Context, routeType core.RouteType, namespace string) []core.Route {
	opts := &client.ListOptions{Namespace: namespace}
	var routes []core.Route
	switch routeType {
	case core.HttpRouteType:
		routeList := &gwv1.HTTPRouteList{}
		if err := r.client.List(ctx, routeList, opts); err != nil {
			r.log.Errorw(ctx, "failed to list HTTPRoutes for ReferenceGrant mapping", "namespace", namespace, "reason", err.Error())
			return nil
		}
		for _, k8sRoute := range routeList.Items {
			routes = append(routes, core.NewHTTPRoute(k8sRoute))
		}
	case core.GrpcRouteType:
		routeList := &gwv1.GRPCRouteList{}
		if err := r.client.List(ctx, routeList, opts); err != nil {
			r.log.Errorw(ctx, "failed to list GRPCRoutes for ReferenceGrant mapping", "namespace", namespace, "reason", err.Error())
			return nil
		}
		for _, k8sRoute := range routeList.Items {
			routes = append(routes, core.NewGRPCRoute(k8sRoute))
		}
	case core.TlsRouteType:
		routeList := &gwv1.TLSRouteList{}
		if err := r.client.List(ctx, routeList, opts); err != nil {
			r.log.Errorw(ctx, "failed to list TLSRoutes for ReferenceGrant mapping", "namespace", namespace, "reason", err.Error())
			return nil
		}
		for _, k8sRoute := range routeList.Items {
			routes = append(routes, core.NewTLSRoute(k8sRoute))
		}
	}
	return routes
}

func routeHasBackendRefIntoNamespace(route core.Route, namespace string) bool {
	for _, rule := range route.Spec().Rules() {
		for _, backendRef := range rule.BackendRefs() {
			if backendRef.Namespace() != nil && string(*backendRef.Namespace()) == namespace {
				return true
			}
		}
	}
	return false
}

func (r *resourceMapper) ServiceToServiceExport(ctx context.Context, svc *corev1.Service) *anv1alpha1.ServiceExport {
	if svc == nil {
		return nil
	}
	// Direct name match (common case: ServiceExport name == Service name)
	svcExport := &anv1alpha1.ServiceExport{}
	if err := r.client.Get(ctx, k8sutils.NamespacedName(svc), svcExport); err == nil {
		return svcExport
	}

	// Reverse lookup: find ServiceExport with service-name annotation pointing to this Service
	svcExportList := &anv1alpha1.ServiceExportList{}
	if err := r.client.List(ctx, svcExportList, client.InNamespace(svc.Namespace)); err != nil {
		return nil
	}
	for i := range svcExportList.Items {
		if k8sutils.GetServiceNameFromServiceExport(&svcExportList.Items[i]) == svc.Name {
			return &svcExportList.Items[i]
		}
	}
	return nil
}

func (r *resourceMapper) EndpointSliceToService(ctx context.Context, epSlice *discoveryv1.EndpointSlice) *corev1.Service {
	if epSlice == nil {
		return nil
	}
	svcName, ok := epSlice.Labels[discoveryv1.LabelServiceName]
	if ok {
		svc := &corev1.Service{}
		if err := r.client.Get(ctx, types.NamespacedName{Name: svcName, Namespace: epSlice.Namespace}, svc); err != nil {
			return nil
		}
		return svc
	}
	return nil
}

func (r *resourceMapper) TargetGroupPolicyToService(ctx context.Context, tgp *anv1alpha1.TargetGroupPolicy) *corev1.Service {
	return policyToTargetRefObj(r, ctx, tgp, &corev1.Service{})
}

func (r *resourceMapper) VpcAssociationPolicyToGateway(ctx context.Context, vap *anv1alpha1.VpcAssociationPolicy) *gwv1.Gateway {
	return policyToTargetRefObj(r, ctx, vap, &gwv1.Gateway{})
}

func policyToTargetRefObj[T client.Object](r *resourceMapper, ctx context.Context, policy policyhelper.Policy, retObj T) T {
	null := *new(T)
	if policy == nil {
		return null
	}
	policyNamespacedName := k8sutils.NamespacedName(policy)

	targetRef := policy.GetTargetRef()
	if targetRef == nil {
		r.log.Infow(ctx, "Policy does not have targetRef, skipping",
			"policyName", policyNamespacedName)
		return null
	}
	expectedGroup, expectedKind, err := k8sResourceTypeToGroupAndKind(retObj)
	if err != nil {
		r.log.Errorw(ctx, "Failed to get expected GroupKind for targetRefObj",
			"policyName", policyNamespacedName,
			"targetRef", targetRef,
			"reason", err.Error())
		return null
	}

	if targetRef.Group != expectedGroup || targetRef.Kind != expectedKind {
		r.log.Infow(ctx, "Detected targetRef GroupKind and expected retObj GroupKind are different, skipping",
			"policyName", policyNamespacedName,
			"targetRef", targetRef,
			"expectedGroup", expectedGroup,
			"expectedKind", expectedKind)
		return null
	}
	if targetRef.Namespace != nil && policyNamespacedName.Namespace != string(*targetRef.Namespace) {
		r.log.Infow(ctx, "Detected Policy and TargetRef namespace are different, skipping",
			"policyNamespacedName", policyNamespacedName, "targetRef", targetRef,
			"targetRef.Namespace", targetRef.Namespace,
			"policyNamespacedName.Namespace", policyNamespacedName.Namespace)
		return null
	}

	key := types.NamespacedName{
		Namespace: policyNamespacedName.Namespace,
		Name:      string(targetRef.Name),
	}
	if err := r.client.Get(ctx, key, retObj); err != nil {
		if apierrors.IsNotFound(err) {
			r.log.Debugw(ctx, "Policy is referring to a non-existent targetRefObj, skipping",
				"policyName", policyNamespacedName, "targetRef", targetRef)
		} else {
			// Still gracefully skipping the event but errors other than NotFound are bad sign.
			r.log.Errorw(ctx, "Failed to query targetRef of TargetGroupPolicy",
				"policyName", policyNamespacedName, "targetRef", targetRef, "reason", err.Error())
		}
		return null
	}
	r.log.Debugw(ctx, "Policy change on Service detected",
		"policyName", policyNamespacedName, "targetRef", targetRef)

	return retObj
}

func k8sResourceTypeToGroupAndKind(obj client.Object) (gwv1.Group, gwv1.Kind, error) {
	switch obj.(type) {
	case *corev1.Service:
		return corev1.GroupName, serviceKind, nil
	case *gwv1.Gateway:
		return gwv1.GroupName, gatewayKind, nil
	default:
		return "", "", fmt.Errorf("un-registered obj type: %T", obj)
	}
}

func (r *resourceMapper) backendRefToRoutes(ctx context.Context, obj client.Object, group, kind string, routeType core.RouteType) []core.Route {
	if obj == nil {
		return nil
	}
	key := backendRefIndexKey(kind, obj.GetNamespace(), obj.GetName())
	byBackendRef := client.MatchingFields{routeBackendRefIndex: key}
	var routes []core.Route
	var err error
	switch routeType {
	case core.HttpRouteType:
		routeList := &gwv1.HTTPRouteList{}
		err = r.client.List(ctx, routeList, byBackendRef)
		for _, k8sRoute := range routeList.Items {
			routes = append(routes, core.NewHTTPRoute(k8sRoute))
		}
	case core.GrpcRouteType:
		routeList := &gwv1.GRPCRouteList{}
		err = r.client.List(ctx, routeList, byBackendRef)
		for _, k8sRoute := range routeList.Items {
			routes = append(routes, core.NewGRPCRoute(k8sRoute))
		}
	case core.TlsRouteType:
		routeList := &gwv1.TLSRouteList{}
		err = r.client.List(ctx, routeList, byBackendRef)
		for _, k8sRoute := range routeList.Items {
			routes = append(routes, core.NewTLSRoute(k8sRoute))
		}
	default:
		return nil
	}
	if err != nil {
		r.log.Errorw(ctx, "failed to list routes by backendRef", "routeType", routeType, "backendRef", key, "reason", err.Error())
		return nil
	}

	var filteredRoutes []core.Route
	for _, route := range routes {
		if r.isBackendRefUsedByRoute(route, obj, group, kind) {
			filteredRoutes = append(filteredRoutes, route)
		}
	}
	return filteredRoutes
}

func (r *resourceMapper) isBackendRefUsedByRoute(route core.Route, obj client.Object, group, kind string) bool {
	for _, rule := range route.Spec().Rules() {
		for _, backendRef := range rule.BackendRefs() {
			var isGroupEqual bool
			if group == corev1.GroupName || (group == anv1alpha1.GroupName && kind == serviceImportKind) {
				// from spec: "When [Group] unspecified or empty string, core API group is inferred."
				// we deviate from spec slightly that for ServiceImport we have not historically required a Group
				isGroupEqual = backendRef.Group() == nil || string(*backendRef.Group()) == group
			} else {
				// otherwise, make sure the group matches
				isGroupEqual = backendRef.Group() != nil && string(*backendRef.Group()) == group
			}
			isKindEqual := backendRef.Kind() != nil && string(*backendRef.Kind()) == kind
			isNameEqual := string(backendRef.Name()) == obj.GetName()

			namespace := route.Namespace()
			if backendRef.Namespace() != nil {
				namespace = string(*backendRef.Namespace())
			}
			isNamespaceEqual := namespace == obj.GetNamespace()

			if isGroupEqual && isKindEqual && isNameEqual && isNamespaceEqual {
				return true
			}
		}
	}
	return false
}
