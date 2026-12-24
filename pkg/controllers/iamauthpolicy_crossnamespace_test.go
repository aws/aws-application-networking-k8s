package controllers

import (
	"context"
	"strings"
	"testing"

	anv1alpha1 "github.com/aws/aws-application-networking-k8s/pkg/apis/applicationnetworking/v1alpha1"
	pkg_aws "github.com/aws/aws-application-networking-k8s/pkg/aws"
	mocks "github.com/aws/aws-application-networking-k8s/pkg/aws/services"
	deploy "github.com/aws/aws-application-networking-k8s/pkg/deploy/lattice"
	"github.com/aws/aws-application-networking-k8s/pkg/k8s"
	policy "github.com/aws/aws-application-networking-k8s/pkg/k8s/policyhelper"
	model "github.com/aws/aws-application-networking-k8s/pkg/model/lattice"
	"github.com/aws/aws-application-networking-k8s/pkg/utils/gwlog"
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/vpclattice"
	latticetypes "github.com/aws/aws-sdk-go-v2/service/vpclattice/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"
	testclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1alpha2 "sigs.k8s.io/gateway-api/apis/v1alpha2"
)

// Tenant "tenant-a" attacks the Lattice service of route payments/api, which is
// managed by this cluster and tagged RouteNamespace=payments.
const (
	victimSvcName = "api-payments"
	victimSvcId   = "svc-0000000000000000v"
	victimSvcArn  = "arn:aws:vpc-lattice:us-west-2:123456789012:service/" + victimSvcId
	ownSvcId      = "svc-0000000000000000o"
	ownSvcArn     = "arn:aws:vpc-lattice:us-west-2:123456789012:service/" + ownSvcId
)

var crossNsCloudConfig = pkg_aws.CloudConfig{
	VpcId: "vpc-1", AccountId: "123456789012", Region: "us-west-2", ClusterName: "cluster",
}

func crossNsSvcTags(routeNamespace string) map[string]string {
	return map[string]string{
		pkg_aws.TagManagedBy:       "123456789012/cluster/vpc-1",
		model.K8SRouteNamespaceKey: routeNamespace,
	}
}

type crossNsHarness struct {
	r        *IAMAuthPolicyController
	lattice  *mocks.MockLattice
	client   client.Client
	recorder *record.FakeRecorder
}

func newCrossNsHarness(t *testing.T, objs ...client.Object) *crossNsHarness {
	c := gomock.NewController(t)
	s := runtime.NewScheme()
	clientgoscheme.AddToScheme(s)
	gwv1.Install(s)
	anv1alpha1.Install(s)
	k8sClient := testclient.NewClientBuilder().WithScheme(s).WithObjects(objs...).
		WithStatusSubresource(&anv1alpha1.IAMAuthPolicy{}).Build()
	lattice := mocks.NewMockLattice(c)
	cloud := pkg_aws.NewDefaultCloud(lattice, crossNsCloudConfig)
	recorder := record.NewFakeRecorder(100)
	return &crossNsHarness{
		r: &IAMAuthPolicyController{
			log: gwlog.FallbackLogger, client: k8sClient, cloud: cloud, eventRecorder: recorder,
			pm: deploy.NewIAMAuthPolicyManager(cloud),
			ph: policy.NewIAMAuthPolicyHandler(gwlog.FallbackLogger, k8sClient),
		},
		lattice: lattice, client: k8sClient, recorder: recorder,
	}
}

func (h *crossNsHarness) reconcile(t *testing.T) *metav1.Condition {
	_, err := h.r.Reconcile(context.TODO(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "tenant-a", Name: "p"}})
	assert.NoError(t, err)
	got := &anv1alpha1.IAMAuthPolicy{}
	require.NoError(t, h.client.Get(context.TODO(), types.NamespacedName{Namespace: "tenant-a", Name: "p"}, got))
	cond := meta.FindStatusCondition(got.Status.Conditions, string(gwv1.PolicyConditionAccepted))
	require.NotNil(t, cond)
	return cond
}

func (h *crossNsHarness) expectSkippedCleanupEvent(t *testing.T) {
	prefix := corev1.EventTypeWarning + " " + k8s.IAMAuthPolicyEventReasonSkippedCleanup + " "
	for {
		select {
		case e := <-h.recorder.Events:
			if strings.HasPrefix(e, prefix) {
				assert.NotContains(t, e, "payments")
				return
			}
		default:
			t.Fatal("expected a SkippedCleanup warning event")
		}
	}
}

func crossNsRoute(namespace, name string, annotations map[string]string) *gwv1.HTTPRoute {
	return &gwv1.HTTPRoute{ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: name, Annotations: annotations}}
}

func crossNsPolicy(route string, targetNamespace *string, annotations map[string]string) *anv1alpha1.IAMAuthPolicy {
	tr := &gwv1alpha2.NamespacedPolicyTargetReference{Group: gwv1.GroupName, Kind: "HTTPRoute", Name: gwv1.ObjectName(route)}
	if targetNamespace != nil {
		ns := gwv1.Namespace(*targetNamespace)
		tr.Namespace = &ns
	}
	return &anv1alpha1.IAMAuthPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: "tenant-a", Name: "p", Annotations: annotations},
		Spec:       anv1alpha1.IAMAuthPolicySpec{Policy: `{"Version":"2012-10-17","Statement":[]}`, TargetRef: tr},
	}
}

func recordedAnnotations(svcId string) map[string]string {
	return map[string]string{IAMAuthPolicyAnnotationResId: svcId, IAMAuthPolicyAnnotationType: model.ServiceType}
}

// No mutating Lattice call is expected in any of these tests; gomock fails on an unexpected call.

func Test_IAMAuthPolicy_CrossNamespaceTargetRef_Invalid(t *testing.T) {
	payments := "payments"
	h := newCrossNsHarness(t, crossNsRoute("payments", "api", nil), crossNsRoute("tenant-a", "api", nil),
		crossNsPolicy("api", &payments, nil))

	cond := h.reconcile(t)

	assert.Equal(t, string(gwv1.PolicyReasonInvalid), cond.Reason)
	assert.Contains(t, cond.Message, "targetRef namespace")
}

func Test_IAMAuthPolicy_SameNamespaceTargetRef_Accepted(t *testing.T) {
	tenant := "tenant-a"
	h := newCrossNsHarness(t, crossNsRoute("tenant-a", "api", nil), crossNsPolicy("api", &tenant, nil))
	h.lattice.EXPECT().FindService(gomock.Any(), "api-tenant-a").Return(
		&latticetypes.ServiceSummary{Id: aws.String(ownSvcId), Arn: aws.String(ownSvcArn)}, nil)
	h.lattice.EXPECT().ListTagsForResource(gomock.Any(), gomock.Any()).Return(
		&vpclattice.ListTagsForResourceOutput{Tags: crossNsSvcTags("tenant-a")}, nil)
	h.lattice.EXPECT().GetAuthPolicy(gomock.Any(), gomock.Any()).Return(
		&vpclattice.GetAuthPolicyOutput{State: latticetypes.AuthPolicyStateInactive}, nil)
	h.lattice.EXPECT().PutAuthPolicy(gomock.Any(), gomock.Any()).Return(&vpclattice.PutAuthPolicyOutput{}, nil)
	h.lattice.EXPECT().UpdateService(gomock.Any(), gomock.Any()).Return(&vpclattice.UpdateServiceOutput{}, nil)

	cond := h.reconcile(t)

	assert.Equal(t, string(gwv1.PolicyReasonAccepted), cond.Reason)
}

func Test_IAMAuthPolicy_ServiceNameOverrideToOtherNamespace_Conflicted(t *testing.T) {
	h := newCrossNsHarness(t,
		crossNsRoute("tenant-a", "decoy", map[string]string{k8s.ServiceNameOverrideAnnotation: victimSvcName}),
		crossNsPolicy("decoy", nil, nil))
	h.lattice.EXPECT().FindService(gomock.Any(), victimSvcName).Return(
		&latticetypes.ServiceSummary{Id: aws.String(victimSvcId), Arn: aws.String(victimSvcArn)}, nil)
	h.lattice.EXPECT().ListTagsForResource(gomock.Any(), gomock.Any()).Return(
		&vpclattice.ListTagsForResourceOutput{Tags: crossNsSvcTags("payments")}, nil)

	cond := h.reconcile(t)

	assert.Equal(t, string(gwv1.PolicyReasonConflicted), cond.Reason)
	assert.Contains(t, cond.Message, "another namespace")
}

func Test_IAMAuthPolicy_ForgedResourceIdOnUpsert_SkipsCleanup(t *testing.T) {
	h := newCrossNsHarness(t, crossNsRoute("tenant-a", "decoy", nil), crossNsPolicy("decoy", nil, recordedAnnotations(victimSvcId)))
	h.lattice.EXPECT().FindService(gomock.Any(), "decoy-tenant-a").Return(
		&latticetypes.ServiceSummary{Id: aws.String(ownSvcId), Arn: aws.String(ownSvcArn)}, nil)
	h.lattice.EXPECT().ListTagsForResource(gomock.Any(), &vpclattice.ListTagsForResourceInput{ResourceArn: aws.String(ownSvcArn)}).Return(
		&vpclattice.ListTagsForResourceOutput{Tags: crossNsSvcTags("tenant-a")}, nil)
	h.lattice.EXPECT().GetAuthPolicy(gomock.Any(), gomock.Any()).Return(
		&vpclattice.GetAuthPolicyOutput{State: latticetypes.AuthPolicyStateInactive}, nil)
	h.lattice.EXPECT().PutAuthPolicy(gomock.Any(), gomock.Any()).Return(&vpclattice.PutAuthPolicyOutput{}, nil)
	h.lattice.EXPECT().UpdateService(gomock.Any(), &vpclattice.UpdateServiceInput{
		ServiceIdentifier: aws.String(ownSvcId), AuthType: latticetypes.AuthTypeAwsIam}).Return(&vpclattice.UpdateServiceOutput{}, nil)
	h.lattice.EXPECT().GetService(gomock.Any(), gomock.Any()).Return(
		&vpclattice.GetServiceOutput{Id: aws.String(victimSvcId), Arn: aws.String(victimSvcArn)}, nil)
	h.lattice.EXPECT().ListTagsForResource(gomock.Any(), &vpclattice.ListTagsForResourceInput{ResourceArn: aws.String(victimSvcArn)}).Return(
		&vpclattice.ListTagsForResourceOutput{Tags: crossNsSvcTags("payments")}, nil)

	cond := h.reconcile(t)

	assert.Equal(t, string(gwv1.PolicyReasonAccepted), cond.Reason)
	h.expectSkippedCleanupEvent(t)
}

func Test_IAMAuthPolicy_ForgedResourceIdOnDelete_SkipsCleanup(t *testing.T) {
	p := crossNsPolicy("decoy", nil, recordedAnnotations(victimSvcId))
	p.Finalizers = []string{IAMAuthPolicyFinalizer}
	now := metav1.Now()
	p.DeletionTimestamp = &now
	h := newCrossNsHarness(t, crossNsRoute("tenant-a", "decoy", nil), p)
	h.lattice.EXPECT().GetService(gomock.Any(), gomock.Any()).Return(
		&vpclattice.GetServiceOutput{Id: aws.String(victimSvcId), Arn: aws.String(victimSvcArn)}, nil)
	h.lattice.EXPECT().ListTagsForResource(gomock.Any(), gomock.Any()).Return(
		&vpclattice.ListTagsForResourceOutput{Tags: crossNsSvcTags("payments")}, nil)

	_, err := h.r.Reconcile(context.TODO(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "tenant-a", Name: "p"}})
	assert.NoError(t, err)

	h.expectSkippedCleanupEvent(t)
	// The finalizer is removed, so the fake client deletes the policy.
	err = h.client.Get(context.TODO(), types.NamespacedName{Namespace: "tenant-a", Name: "p"}, &anv1alpha1.IAMAuthPolicy{})
	assert.True(t, apierrors.IsNotFound(err), "err: %v", err)
}

func Test_IAMAuthPolicy_RetargetWithinNamespace_CleansUpOldService(t *testing.T) {
	h := newCrossNsHarness(t, crossNsRoute("tenant-a", "b", nil), crossNsPolicy("b", nil, recordedAnnotations(ownSvcId)))
	newSvcId, newSvcArn := "svc-0000000000000000n", "arn:aws:vpc-lattice:us-west-2:123456789012:service/svc-0000000000000000n"
	h.lattice.EXPECT().FindService(gomock.Any(), "b-tenant-a").Return(
		&latticetypes.ServiceSummary{Id: aws.String(newSvcId), Arn: aws.String(newSvcArn)}, nil)
	h.lattice.EXPECT().ListTagsForResource(gomock.Any(), gomock.Any()).Return(
		&vpclattice.ListTagsForResourceOutput{Tags: crossNsSvcTags("tenant-a")}, nil).Times(2)
	h.lattice.EXPECT().GetAuthPolicy(gomock.Any(), gomock.Any()).Return(
		&vpclattice.GetAuthPolicyOutput{State: latticetypes.AuthPolicyStateInactive}, nil)
	h.lattice.EXPECT().PutAuthPolicy(gomock.Any(), gomock.Any()).Return(&vpclattice.PutAuthPolicyOutput{}, nil)
	h.lattice.EXPECT().UpdateService(gomock.Any(), &vpclattice.UpdateServiceInput{
		ServiceIdentifier: aws.String(newSvcId), AuthType: latticetypes.AuthTypeAwsIam}).Return(&vpclattice.UpdateServiceOutput{}, nil)
	h.lattice.EXPECT().GetService(gomock.Any(), gomock.Any()).Return(
		&vpclattice.GetServiceOutput{Id: aws.String(ownSvcId), Arn: aws.String(ownSvcArn)}, nil)
	h.lattice.EXPECT().UpdateService(gomock.Any(), &vpclattice.UpdateServiceInput{
		ServiceIdentifier: aws.String(ownSvcId), AuthType: latticetypes.AuthTypeNone}).Return(&vpclattice.UpdateServiceOutput{}, nil)
	h.lattice.EXPECT().DeleteAuthPolicy(gomock.Any(), &vpclattice.DeleteAuthPolicyInput{ResourceIdentifier: aws.String(ownSvcId)}).
		Return(&vpclattice.DeleteAuthPolicyOutput{}, nil)

	cond := h.reconcile(t)

	assert.Equal(t, string(gwv1.PolicyReasonAccepted), cond.Reason)
}

func Test_IAMAuthPolicy_ServiceWithoutRouteTags_Retries(t *testing.T) {
	h := newCrossNsHarness(t, crossNsRoute("tenant-a", "api", nil), crossNsPolicy("api", nil, nil))
	h.lattice.EXPECT().FindService(gomock.Any(), "api-tenant-a").Return(
		&latticetypes.ServiceSummary{Id: aws.String(ownSvcId), Arn: aws.String(ownSvcArn)}, nil)
	h.lattice.EXPECT().ListTagsForResource(gomock.Any(), gomock.Any()).Return(
		&vpclattice.ListTagsForResourceOutput{Tags: map[string]string{pkg_aws.TagManagedBy: "123456789012/cluster/vpc-1"}}, nil)

	_, err := h.r.Reconcile(context.TODO(), reconcile.Request{NamespacedName: types.NamespacedName{Namespace: "tenant-a", Name: "p"}})

	assert.Error(t, err)
}
