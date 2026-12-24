package controllers

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	testclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1alpha2 "sigs.k8s.io/gateway-api/apis/v1alpha2"

	anv1alpha1 "github.com/aws/aws-application-networking-k8s/pkg/apis/applicationnetworking/v1alpha1"
	"github.com/aws/aws-application-networking-k8s/pkg/k8s"
	"github.com/aws/aws-application-networking-k8s/pkg/utils/gwlog"
)

// The Gateway must not be deleted while a VpcAssociationPolicy targets it, so the policy's
// finalizer can delete the VPC association before the Gateway (and the SN mapping) disappear.
func TestGatewayReconcileDelete_WaitsForVpcAssociationPolicies(t *testing.T) {
	const ns = "tenant"
	const vapFinalizer = "vpcassociationpolicies.application-networking.k8s.aws/resources"
	vap := func(targetGw string, withFinalizer bool) *anv1alpha1.VpcAssociationPolicy {
		p := &anv1alpha1.VpcAssociationPolicy{
			ObjectMeta: metav1.ObjectMeta{Name: "vap", Namespace: ns},
			Spec: anv1alpha1.VpcAssociationPolicySpec{
				TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{Group: gwv1.GroupName, Kind: "Gateway", Name: gwv1.ObjectName(targetGw)},
			},
		}
		if withFinalizer {
			p.Finalizers = []string{vapFinalizer}
		}
		return p
	}

	tests := []struct {
		name    string
		policy  *anv1alpha1.VpcAssociationPolicy
		blocked bool
	}{
		{name: "no policy", blocked: false},
		{name: "policy targeting the gateway", policy: vap("gw", true), blocked: true},
		{name: "policy for another gateway", policy: vap("other", true), blocked: false},
		{name: "policy without finalizer holds nothing to clean up", policy: vap("gw", false), blocked: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.TODO()
			scheme := runtime.NewScheme()
			clientgoscheme.AddToScheme(scheme)
			gwv1.Install(scheme)
			gwv1alpha2.Install(scheme)
			anv1alpha1.Install(scheme)

			gw := &gwv1.Gateway{ObjectMeta: metav1.ObjectMeta{
				Name: "gw", Namespace: ns, Finalizers: []string{gatewayFinalizer},
				DeletionTimestamp: &metav1.Time{Time: time.Now()},
			}}
			objs := []client.Object{gw}
			if tt.policy != nil {
				objs = append(objs, tt.policy)
			}
			k8sClient := testclient.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).
				WithStatusSubresource(&gwv1.Gateway{}).Build()
			r := &gatewayReconciler{
				log:              gwlog.FallbackLogger,
				client:           k8sClient,
				finalizerManager: k8s.NewDefaultFinalizerManager(k8sClient),
			}

			err := r.reconcileDelete(ctx, gw)

			got := &gwv1.Gateway{}
			getErr := k8sClient.Get(ctx, client.ObjectKeyFromObject(gw), got)
			if tt.blocked {
				assert.ErrorContains(t, err, "VpcAssociationPolicy")
				assert.NoError(t, getErr)
				assert.Contains(t, got.Finalizers, gatewayFinalizer)
			} else {
				assert.NoError(t, err)
				assert.True(t, apierrors.IsNotFound(getErr), "gateway should be gone, got %v", getErr)
			}
		})
	}
}
