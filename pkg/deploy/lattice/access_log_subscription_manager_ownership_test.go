package lattice

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/vpclattice"
	"github.com/aws/aws-sdk-go-v2/service/vpclattice/types"
	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"

	pkg_aws "github.com/aws/aws-application-networking-k8s/pkg/aws"
	"github.com/aws/aws-application-networking-k8s/pkg/aws/services"
	"github.com/aws/aws-application-networking-k8s/pkg/model/core"
	model "github.com/aws/aws-application-networking-k8s/pkg/model/lattice"
	"github.com/aws/aws-application-networking-k8s/pkg/utils/gwlog"
)

// The Access Log Policy is in test-namespace; "victim" resources belong to another namespace.
// No mutating Lattice call is expected unless stated; gomock fails on an unexpected call.

func newOwnershipTestManager(t *testing.T) (*defaultAccessLogSubscriptionManager, *services.MockLattice, pkg_aws.Cloud) {
	c := gomock.NewController(t)
	mockLattice := services.NewMockLattice(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, services.NewMockTagging(c), TestCloudConfig)
	return NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud), mockLattice, cloud
}

func expectTags(mockLattice *services.MockLattice, arn string, tags services.Tags) {
	mockLattice.EXPECT().ListTagsForResource(gomock.Any(), &vpclattice.ListTagsForResourceInput{ResourceArn: aws.String(arn)}).
		Return(&vpclattice.ListTagsForResourceOutput{Tags: tags}, nil)
}

func Test_AccessLogSubscriptionManager_Create_ServiceOwnership(t *testing.T) {
	tests := []struct {
		name           string
		routeNamespace string
		wantConflict   bool
	}{
		{name: "service of a route in another namespace", routeNamespace: "victim", wantConflict: true},
		{name: "service without route tags is retried", routeNamespace: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			mgr, mockLattice, cloud := newOwnershipTestManager(t)
			als := simpleAccessLogSubscription(core.CreateEvent)
			als.Spec.SourceType = model.ServiceSourceType
			mockLattice.EXPECT().FindService(gomock.Any(), sourceName).Return(&types.ServiceSummary{Arn: aws.String(serviceArn)}, nil)
			tags := cloud.DefaultTags()
			if tt.routeNamespace != "" {
				tags[model.K8SRouteNamespaceKey] = tt.routeNamespace
			}
			expectTags(mockLattice, serviceArn, tags)

			_, err := mgr.Create(context.TODO(), als)

			assert.Error(t, err)
			assert.Equal(t, tt.wantConflict, IsServiceOwnerConflict(err), "err: %v", err)
		})
	}
}

func Test_AccessLogSubscriptionManager_Delete_SkipsSubscriptionOfAnotherPolicy(t *testing.T) {
	mgr, mockLattice, cloud := newOwnershipTestManager(t)
	expectTags(mockLattice, accessLogSubscriptionArn, cloud.DefaultTagsMergedWith(services.Tags{
		model.AccessLogPolicyTagKey: "victim/policy",
	}))

	err := mgr.Delete(context.TODO(), deletedAccessLogSubscription())

	assert.NoError(t, err)
}

func Test_AccessLogSubscriptionManager_Delete_SkipsSubscriptionOfAnotherCluster(t *testing.T) {
	mgr, mockLattice, _ := newOwnershipTestManager(t)
	expectTags(mockLattice, accessLogSubscriptionArn, services.Tags{
		pkg_aws.TagManagedBy:        "999999999999/other-cluster/vpc-other",
		model.AccessLogPolicyTagKey: accessLogPolicyNamespacedName.String(),
	})

	err := mgr.Delete(context.TODO(), deletedAccessLogSubscription())

	assert.NoError(t, err)
}

func Test_AccessLogSubscriptionManager_Update_RecordedSubscriptionOfAnotherPolicy_CreatesOwn(t *testing.T) {
	mgr, mockLattice, cloud := newOwnershipTestManager(t)
	als := simpleAccessLogSubscription(core.UpdateEvent)
	als.Status = &model.AccessLogSubscriptionStatus{Arn: accessLogSubscriptionArn}
	expectTags(mockLattice, accessLogSubscriptionArn, cloud.DefaultTagsMergedWith(services.Tags{
		model.AccessLogPolicyTagKey: "victim/policy",
	}))
	ownArn := "arn:aws:vpc-lattice:us-west-2:123456789012:accesslogsubscription/als-00000000000000own"
	mockLattice.EXPECT().FindServiceNetwork(gomock.Any(), sourceName).Return(&services.ServiceNetworkInfo{
		SvcNetwork: types.ServiceNetworkSummary{Arn: aws.String(serviceNetworkArn)}}, nil)
	mockLattice.EXPECT().CreateAccessLogSubscription(gomock.Any(), gomock.Any()).Return(
		&vpclattice.CreateAccessLogSubscriptionOutput{Arn: aws.String(ownArn)}, nil)
	// GetAccessLogSubscription, UpdateAccessLogSubscription and DeleteAccessLogSubscription
	// on the recorded subscription must not be called.

	status, err := mgr.Update(context.TODO(), als)

	assert.NoError(t, err)
	assert.Equal(t, ownArn, status.Arn)
}

func Test_AccessLogSubscriptionManager_Delete_RecordedSubscriptionGone(t *testing.T) {
	mgr, mockLattice, _ := newOwnershipTestManager(t)
	mockLattice.EXPECT().ListTagsForResource(gomock.Any(), gomock.Any()).Return(nil, &types.ResourceNotFoundException{})

	err := mgr.Delete(context.TODO(), deletedAccessLogSubscription())

	assert.NoError(t, err)
}

// IsServiceOwnerConflict must recognize the errors checkSvcOwner returns, so the Access Log Policy
// controller maps them to Conflicted rather than the generic conflict message.
func Test_IsServiceOwnerConflict(t *testing.T) {
	c := gomock.NewController(t)
	l := services.NewMockLattice(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(l, services.NewMockTagging(c), TestCloudConfig)

	otherNamespace := func() error {
		l.EXPECT().ListTagsForResource(gomock.Any(), gomock.Any()).Return(&vpclattice.ListTagsForResourceOutput{
			Tags: cloud.DefaultTagsMergedWith(services.Tags{model.K8SRouteNamespaceKey: "victim"}),
		}, nil)
		return checkSvcOwner(context.TODO(), cloud, serviceArn, "svc", "tenant")
	}
	notManaged := func() error {
		l.EXPECT().ListTagsForResource(gomock.Any(), gomock.Any()).Return(&vpclattice.ListTagsForResourceOutput{
			Tags: services.Tags{pkg_aws.TagManagedBy: "999999999999/other/vpc"},
		}, nil)
		return checkSvcOwner(context.TODO(), cloud, serviceArn, "svc", "tenant")
	}
	assert.True(t, IsServiceOwnerConflict(otherNamespace()))
	assert.True(t, IsServiceOwnerConflict(notManaged()))
	assert.False(t, IsServiceOwnerConflict(errSvcMissingRouteTags), "missing route tags must stay retryable")
	assert.False(t, IsServiceOwnerConflict(services.NewConflictError("service", "svc", "some other conflict")))
	assert.False(t, IsServiceOwnerConflict(nil))
}

// An owned subscription whose source is a service in another namespace (created through the
// cross-namespace vulnerability before upgrade) is deleted on Update so the log export stops.
func Test_AccessLogSubscriptionManager_Update_OwnedSubscriptionOnForeignService_DeletesIt(t *testing.T) {
	mgr, mockLattice, cloud := newOwnershipTestManager(t)
	als := simpleAccessLogSubscription(core.UpdateEvent)
	als.Spec.SourceType = model.ServiceSourceType
	als.Status = &model.AccessLogSubscriptionStatus{Arn: accessLogSubscriptionArn}

	// Recorded subscription is ours (checked once by Update, then again by the nested Delete;
	// the real cloud serves the second read from its tag cache).
	expectTags(mockLattice, accessLogSubscriptionArn, cloud.DefaultTagsMergedWith(services.Tags{
		model.AccessLogPolicyTagKey: accessLogPolicyNamespacedName.String(),
	}))
	mockLattice.EXPECT().ListTagsForResource(gomock.Any(), &vpclattice.ListTagsForResourceInput{ResourceArn: aws.String(accessLogSubscriptionArn)}).
		Return(&vpclattice.ListTagsForResourceOutput{Tags: cloud.DefaultTagsMergedWith(services.Tags{
			model.AccessLogPolicyTagKey: accessLogPolicyNamespacedName.String(),
		})}, nil)
	mockLattice.EXPECT().GetAccessLogSubscription(gomock.Any(), gomock.Any()).Return(
		&vpclattice.GetAccessLogSubscriptionOutput{Arn: aws.String(accessLogSubscriptionArn), ResourceArn: aws.String(serviceArn)}, nil)
	// ...but its source service belongs to another namespace.
	mockLattice.EXPECT().FindService(gomock.Any(), sourceName).Return(&types.ServiceSummary{Arn: aws.String(serviceArn)}, nil)
	expectTags(mockLattice, serviceArn, cloud.DefaultTagsMergedWith(services.Tags{model.K8SRouteNamespaceKey: "victim"}))
	// The subscription is deleted (ownership re-checked, which is cached), and the conflict surfaced.
	mockLattice.EXPECT().DeleteAccessLogSubscription(gomock.Any(), &vpclattice.DeleteAccessLogSubscriptionInput{
		AccessLogSubscriptionIdentifier: aws.String(accessLogSubscriptionArn)}).Return(nil, nil)

	_, err := mgr.Update(context.TODO(), als)

	assert.True(t, IsServiceOwnerConflict(err), "err: %v", err)
}
