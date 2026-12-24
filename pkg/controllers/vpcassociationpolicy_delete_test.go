package controllers

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"

	anv1alpha1 "github.com/aws/aws-application-networking-k8s/pkg/apis/applicationnetworking/v1alpha1"
	"github.com/aws/aws-application-networking-k8s/pkg/config"
)

func vapLatticeGatewayClass() *gwv1.GatewayClass {
	return &gwv1.GatewayClass{
		ObjectMeta: metav1.ObjectMeta{Name: "amazon-vpc-lattice"},
		Spec:       gwv1.GatewayClassSpec{ControllerName: gwv1.GatewayController(config.LatticeGatewayControllerName)},
	}
}

func deletingVapPolicy(mutate func(*anv1alpha1.VpcAssociationPolicy)) *anv1alpha1.VpcAssociationPolicy {
	vap := newVapTestPolicy(nil)
	now := metav1.Now()
	vap.DeletionTimestamp = &now
	vap.Finalizers = []string{"application-networking.k8s.aws/vpc-association-policy-finalizer"}
	if mutate != nil {
		mutate(vap)
	}
	return vap
}

// A finalizer delete must only remove the association when a controller-managed Gateway in the
// policy's namespace maps to the service network. Otherwise a tenant could target another
// namespace's service network by name and delete its VPC association on policy deletion.
func Test_VpcAssociationPolicy_Disassociate_NonLatticeGateway_SkipsDeletion(t *testing.T) {
	gw := newVapTestGateway()
	gw.Spec.GatewayClassName = "other-controller"
	otherClass := &gwv1.GatewayClass{
		ObjectMeta: metav1.ObjectMeta{Name: "other-controller"},
		Spec:       gwv1.GatewayClassSpec{ControllerName: "example.com/other"},
	}
	vap := newVapTestPolicy(func(spec *anv1alpha1.VpcAssociationPolicySpec) {
		spec.AssociateWithVpc = ptrBool(false)
	})
	e := newVapTestEnv(t, vap, gw, otherClass)
	// DeleteVpcAssociation must not be called for a Gateway of another controller.

	_, err := e.reconcile(t)
	assert.NoError(t, err)
}

func ptrBool(b bool) *bool { return &b }

// upsert must be gated the same way as delete: a VAP on a non-Lattice Gateway must not create or
// mutate the association, and must not take a finalizer, so there is nothing to leak on delete.
func Test_VpcAssociationPolicy_Upsert_NonLatticeGateway_SkipsManager(t *testing.T) {
	gw := newVapTestGateway()
	gw.Spec.GatewayClassName = "other-controller"
	otherClass := &gwv1.GatewayClass{
		ObjectMeta: metav1.ObjectMeta{Name: "other-controller"},
		Spec:       gwv1.GatewayClassSpec{ControllerName: "example.com/other"},
	}
	e := newVapTestEnv(t, newVapTestPolicy(nil), gw, otherClass)
	// UpsertVpcAssociation must not be called.

	_, err := e.reconcile(t)
	assert.NoError(t, err)

	programmed := e.programmed(t)
	if assert.NotNil(t, programmed) {
		assert.Equal(t, metav1.ConditionFalse, programmed.Status)
	}
}

func Test_VpcAssociationPolicy_Delete_WithControlledGateway_DeletesAssociation(t *testing.T) {
	e := newVapTestEnv(t, deletingVapPolicy(nil), newVapTestGateway(), vapLatticeGatewayClass())
	e.manager.EXPECT().DeleteVpcAssociation(gomock.Any(), vapTestGateway).Return(nil)

	_, err := e.reconcile(t)
	assert.NoError(t, err)
}

func Test_VpcAssociationPolicy_Delete_NoGatewayInNamespace_SkipsDeletion(t *testing.T) {
	// No Gateway object: the targetRef names a service network owned by another namespace.
	e := newVapTestEnv(t, deletingVapPolicy(nil), vapLatticeGatewayClass())
	// DeleteVpcAssociation must not be called.

	_, err := e.reconcile(t)
	assert.NoError(t, err)
}

func Test_VpcAssociationPolicy_Delete_GatewayOfAnotherController_SkipsDeletion(t *testing.T) {
	otherGateway := newVapTestGateway()
	otherGateway.Spec.GatewayClassName = "other-controller"
	otherClass := &gwv1.GatewayClass{
		ObjectMeta: metav1.ObjectMeta{Name: "other-controller"},
		Spec:       gwv1.GatewayClassSpec{ControllerName: "example.com/other"},
	}
	e := newVapTestEnv(t, deletingVapPolicy(nil), otherGateway, otherClass)
	// DeleteVpcAssociation must not be called.

	_, err := e.reconcile(t)
	assert.NoError(t, err)
}

func Test_VpcAssociationPolicy_CrossNamespaceTargetRef_Invalid(t *testing.T) {
	for _, associate := range []bool{true, false} {
		other := gwv1.Namespace("other-namespace")
		vap := newVapTestPolicy(func(spec *anv1alpha1.VpcAssociationPolicySpec) {
			spec.TargetRef.Namespace = &other
			spec.AssociateWithVpc = ptrBool(associate)
		})
		e := newVapTestEnv(t, vap, newVapTestGateway(), vapLatticeGatewayClass())
		// neither UpsertVpcAssociation nor DeleteVpcAssociation may be called.

		_, err := e.reconcile(t)
		assert.NoError(t, err)

		accepted := meta.FindStatusCondition(e.getPolicy(t).Status.Conditions, string(gwv1.PolicyConditionAccepted))
		if assert.NotNil(t, accepted) {
			assert.Equal(t, metav1.ConditionFalse, accepted.Status)
			assert.Equal(t, string(gwv1.PolicyReasonInvalid), accepted.Reason)
		}
		assert.NotContains(t, e.getPolicy(t).Finalizers, "application-networking.k8s.aws/vpc-association-policy-finalizer")
	}
}
