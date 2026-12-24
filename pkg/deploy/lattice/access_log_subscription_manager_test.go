package lattice

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/vpclattice"
	"github.com/aws/aws-sdk-go-v2/service/vpclattice/types"
	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
	apitypes "k8s.io/apimachinery/pkg/types"

	pkg_aws "github.com/aws/aws-application-networking-k8s/pkg/aws"
	"github.com/aws/aws-application-networking-k8s/pkg/aws/services"
	"github.com/aws/aws-application-networking-k8s/pkg/model/core"
	model "github.com/aws/aws-application-networking-k8s/pkg/model/lattice"
	"github.com/aws/aws-application-networking-k8s/pkg/utils/gwlog"
)

const (
	sourceName               = "test"
	serviceNetworkArn        = "arn:aws:vpc-lattice:us-west-2:123456789012:servicenetwork/sn-12345678901234567"
	serviceArn               = "arn:aws:vpc-lattice:us-west-2:123456789012:service/svc-12345678901234567"
	s3DestinationArn         = "arn:aws:s3:::test"
	cloudWatchDestinationArn = "arn:aws:logs:us-west-2:123456789012:log-group:test:*"
	firehoseDestinationArn   = "arn:aws:firehose:us-west-2:123456789012:deliverystream/test"
	accessLogSubscriptionArn = "arn:aws:vpc-lattice:us-west-2:123456789012:accesslogsubscription/als-12345678901234567"
)

var accessLogPolicyNamespacedName = apitypes.NamespacedName{
	Namespace: "test-namespace",
	Name:      "test-name",
}

func simpleAccessLogSubscription(eventType core.EventType) *model.AccessLogSubscription {
	return &model.AccessLogSubscription{
		Spec: model.AccessLogSubscriptionSpec{
			SourceType:        model.ServiceNetworkSourceType,
			SourceName:        sourceName,
			DestinationArn:    s3DestinationArn,
			ALPNamespacedName: accessLogPolicyNamespacedName,
			EventType:         eventType,
		},
	}
}

func TestAccessLogSubscriptionManager(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := services.NewMockLattice(c)
	mockTagging := services.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)
	expectedTags := cloud.DefaultTagsMergedWith(services.Tags{
		model.AccessLogPolicyTagKey: accessLogPolicyNamespacedName.String(),
	})
	serviceNetworkInfo := &services.ServiceNetworkInfo{
		SvcNetwork: types.ServiceNetworkSummary{
			Arn:  aws.String(serviceNetworkArn),
			Name: aws.String(sourceName),
		},
	}
	createALSForSNInput := &vpclattice.CreateAccessLogSubscriptionInput{
		ResourceIdentifier: aws.String(serviceNetworkArn),
		DestinationArn:     aws.String(s3DestinationArn),
		Tags:               expectedTags,
	}
	createALSForSvcInput := &vpclattice.CreateAccessLogSubscriptionInput{
		ResourceIdentifier: aws.String(serviceArn),
		DestinationArn:     aws.String(s3DestinationArn),
		Tags:               expectedTags,
	}
	createALSOutput := &vpclattice.CreateAccessLogSubscriptionOutput{
		Arn: aws.String(accessLogSubscriptionArn),
	}
	getALSInput := &vpclattice.GetAccessLogSubscriptionInput{
		AccessLogSubscriptionIdentifier: aws.String(accessLogSubscriptionArn),
	}
	getALSOutput := &vpclattice.GetAccessLogSubscriptionOutput{
		Arn:            aws.String(accessLogSubscriptionArn),
		ResourceArn:    aws.String(serviceNetworkArn),
		DestinationArn: aws.String(s3DestinationArn),
	}
	updateALSInput := &vpclattice.UpdateAccessLogSubscriptionInput{
		AccessLogSubscriptionIdentifier: aws.String(accessLogSubscriptionArn),
		DestinationArn:                  aws.String(s3DestinationArn),
	}
	updateALSOutput := &vpclattice.UpdateAccessLogSubscriptionOutput{
		Arn: aws.String(accessLogSubscriptionArn),
	}
	deleteALSInput := &vpclattice.DeleteAccessLogSubscriptionInput{
		AccessLogSubscriptionIdentifier: aws.String(accessLogSubscriptionArn),
	}
	deleteALSOutput := &vpclattice.DeleteAccessLogSubscriptionOutput{}
	expectOwnedALS := func(times int) {
		mockLattice.EXPECT().ListTagsForResource(ctx, &vpclattice.ListTagsForResourceInput{
			ResourceArn: aws.String(accessLogSubscriptionArn),
		}).Return(&vpclattice.ListTagsForResourceOutput{Tags: ownedALSTags(cloud)}, nil).Times(times)
	}
	expectOwnedService := func() {
		mockLattice.EXPECT().ListTagsForResource(ctx, &vpclattice.ListTagsForResourceInput{
			ResourceArn: aws.String(serviceArn),
		}).Return(&vpclattice.ListTagsForResourceOutput{Tags: ownedServiceTags(cloud)}, nil)
	}

	t.Run("Create_NewALSForServiceNetwork_ReturnsNewALSStatus", func(t *testing.T) {
		accessLogSubscription := simpleAccessLogSubscription(core.CreateEvent)

		mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
		mockLattice.EXPECT().CreateAccessLogSubscription(ctx, createALSForSNInput).Return(createALSOutput, nil)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Create(ctx, accessLogSubscription)
		assert.Nil(t, err)
		assert.Equal(t, accessLogSubscriptionArn, resp.Arn)
	})

	t.Run("Create_NewALSForService_ReturnsNewALSStatus", func(t *testing.T) {
		accessLogSubscription := simpleAccessLogSubscription(core.CreateEvent)
		accessLogSubscription.Spec.SourceType = model.ServiceSourceType
		findServiceOutput := &types.ServiceSummary{
			Arn:  aws.String(serviceArn),
			Name: aws.String(sourceName),
		}

		mockLattice.EXPECT().FindService(ctx, sourceName).Return(findServiceOutput, nil)
		expectOwnedService()
		mockLattice.EXPECT().CreateAccessLogSubscription(ctx, createALSForSvcInput).Return(createALSOutput, nil)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Create(ctx, accessLogSubscription)
		assert.Nil(t, err)
		assert.Equal(t, accessLogSubscriptionArn, resp.Arn)
	})

	t.Run("Create_NewALSForDeletedServiceNetwork_ReturnsNotFoundError", func(t *testing.T) {
		accessLogSubscription := simpleAccessLogSubscription(core.CreateEvent)
		createALSErr := &types.ResourceNotFoundException{
			ResourceType: aws.String("SERVICE_NETWORK"),
			ResourceId:   aws.String(serviceNetworkArn),
		}

		mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
		mockLattice.EXPECT().CreateAccessLogSubscription(ctx, createALSForSNInput).Return(nil, createALSErr)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Create(ctx, accessLogSubscription)
		assert.Nil(t, resp)
		assert.True(t, services.IsNotFoundError(err))
	})

	t.Run("Create_NewALSForDeletedService_ReturnsNotFoundError", func(t *testing.T) {
		accessLogSubscription := simpleAccessLogSubscription(core.CreateEvent)
		accessLogSubscription.Spec.SourceType = model.ServiceSourceType
		findServiceOutput := &types.ServiceSummary{
			Arn:  aws.String(serviceArn),
			Name: aws.String(sourceName),
		}
		createALSErr := &types.ResourceNotFoundException{
			ResourceType: aws.String("SERVICE"),
			ResourceId:   aws.String(serviceArn),
		}

		mockLattice.EXPECT().FindService(ctx, sourceName).Return(findServiceOutput, nil)
		expectOwnedService()
		mockLattice.EXPECT().CreateAccessLogSubscription(ctx, createALSForSvcInput).Return(nil, createALSErr)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Create(ctx, accessLogSubscription)
		assert.Nil(t, resp)
		assert.True(t, services.IsNotFoundError(err))
	})

	t.Run("Create_NewALSForMissingS3Destination_ReturnsInvalidError", func(t *testing.T) {
		accessLogSubscription := simpleAccessLogSubscription(core.CreateEvent)
		createALSErr := &types.ResourceNotFoundException{
			ResourceType: aws.String("BUCKET"),
			ResourceId:   aws.String(s3DestinationArn),
		}

		mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
		mockLattice.EXPECT().CreateAccessLogSubscription(ctx, createALSForSNInput).Return(nil, createALSErr)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Create(ctx, accessLogSubscription)
		assert.Nil(t, resp)
		assert.True(t, services.IsInvalidError(err))
	})

	t.Run("Create_NewALSForMissingCloudWatchDestination_ReturnsInvalidError", func(t *testing.T) {
		accessLogSubscription := simpleAccessLogSubscription(core.CreateEvent)
		accessLogSubscription.Spec.DestinationArn = cloudWatchDestinationArn
		createALSInput := &vpclattice.CreateAccessLogSubscriptionInput{
			ResourceIdentifier: aws.String(serviceNetworkArn),
			DestinationArn:     aws.String(cloudWatchDestinationArn),
			Tags:               expectedTags,
		}
		createALSErr := &types.ResourceNotFoundException{
			ResourceType: aws.String("LOG_GROUP"),
			ResourceId:   aws.String(cloudWatchDestinationArn),
		}

		mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
		mockLattice.EXPECT().CreateAccessLogSubscription(ctx, createALSInput).Return(nil, createALSErr)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Create(ctx, accessLogSubscription)
		assert.Nil(t, resp)
		assert.True(t, services.IsInvalidError(err))
	})

	t.Run("Create_NewALSForMissingFirehoseDestination_ReturnsInvalidError", func(t *testing.T) {
		accessLogSubscription := simpleAccessLogSubscription(core.CreateEvent)
		accessLogSubscription.Spec.DestinationArn = firehoseDestinationArn
		createALSInput := &vpclattice.CreateAccessLogSubscriptionInput{
			ResourceIdentifier: aws.String(serviceNetworkArn),
			DestinationArn:     aws.String(firehoseDestinationArn),
			Tags:               expectedTags,
		}
		createALSErr := &types.ResourceNotFoundException{
			ResourceType: aws.String("DELIVERY_STREAM"),
			ResourceId:   aws.String(firehoseDestinationArn),
		}

		mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
		mockLattice.EXPECT().CreateAccessLogSubscription(ctx, createALSInput).Return(nil, createALSErr)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Create(ctx, accessLogSubscription)
		assert.Nil(t, resp)
		assert.True(t, services.IsInvalidError(err))
	})

	t.Run("Create_ConflictingALSForSameResourceFromDifferentPolicy_ReturnsConflictError", func(t *testing.T) {
		accessLogSubscription := simpleAccessLogSubscription(core.CreateEvent)
		createALSErr := &types.ConflictException{
			ResourceType: aws.String("ACCESS_LOG_SUBSCRIPTION"),
		}
		listALSInput := &vpclattice.ListAccessLogSubscriptionsInput{
			ResourceIdentifier: aws.String(serviceNetworkArn),
		}
		listALSOutput := &vpclattice.ListAccessLogSubscriptionsOutput{
			Items: []types.AccessLogSubscriptionSummary{
				{
					Arn:            aws.String(accessLogSubscriptionArn),
					DestinationArn: aws.String(s3DestinationArn),
				},
			},
		}
		listTagsInput := &vpclattice.ListTagsForResourceInput{
			ResourceArn: aws.String(accessLogSubscriptionArn),
		}
		listTagsOutput := &vpclattice.ListTagsForResourceOutput{
			Tags: services.Tags{
				model.AccessLogPolicyTagKey: "other/policy",
			},
		}

		mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
		mockLattice.EXPECT().CreateAccessLogSubscription(ctx, createALSForSNInput).Return(nil, createALSErr)
		mockLattice.EXPECT().ListAccessLogSubscriptions(ctx, listALSInput).Return(listALSOutput, nil)
		mockLattice.EXPECT().ListTagsForResource(ctx, listTagsInput).Return(listTagsOutput, nil)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Create(ctx, accessLogSubscription)
		assert.Nil(t, resp)
		assert.True(t, services.IsConflictError(err))
	})

	t.Run("Create_ConflictingALSForSameResourceFromSamePolicy_ReturnsNewALSStatus", func(t *testing.T) {
		accessLogSubscription := simpleAccessLogSubscription(core.CreateEvent)
		createALSErr := &types.ConflictException{
			ResourceType: aws.String("ACCESS_LOG_SUBSCRIPTION"),
		}
		listALSInput := &vpclattice.ListAccessLogSubscriptionsInput{
			ResourceIdentifier: aws.String(serviceNetworkArn),
		}
		listALSOutput := &vpclattice.ListAccessLogSubscriptionsOutput{
			Items: []types.AccessLogSubscriptionSummary{
				{
					Arn:            aws.String(accessLogSubscriptionArn),
					DestinationArn: aws.String(s3DestinationArn),
				},
			},
		}
		listTagsInput := &vpclattice.ListTagsForResourceInput{
			ResourceArn: aws.String(accessLogSubscriptionArn),
		}
		listTagsOutput := &vpclattice.ListTagsForResourceOutput{
			Tags: cloud.DefaultTagsMergedWith(services.Tags{
				model.AccessLogPolicyTagKey: accessLogPolicyNamespacedName.String(),
			}),
		}

		mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
		mockLattice.EXPECT().CreateAccessLogSubscription(ctx, createALSForSNInput).Return(nil, createALSErr)
		mockLattice.EXPECT().ListAccessLogSubscriptions(ctx, listALSInput).Return(listALSOutput, nil)
		mockLattice.EXPECT().ListTagsForResource(ctx, listTagsInput).Return(listTagsOutput, nil)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Create(ctx, accessLogSubscription)
		assert.Nil(t, err)
		assert.Equal(t, accessLogSubscriptionArn, resp.Arn)
	})

	t.Run("Create_NewAccessLogSubscriptionForMissingServiceNetwork_ReturnsNotFoundError", func(t *testing.T) {
		accessLogSubscription := simpleAccessLogSubscription(core.CreateEvent)
		notFoundErr := services.NewNotFoundError("", "")

		mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(nil, notFoundErr)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Create(ctx, accessLogSubscription)
		assert.Nil(t, resp)
		assert.True(t, services.IsNotFoundError(err))
	})

	t.Run("Create_NewAccessLogSubscriptionForMissingService_ReturnsNotFoundError", func(t *testing.T) {
		accessLogSubscription := simpleAccessLogSubscription(core.CreateEvent)
		accessLogSubscription.Spec.SourceType = model.ServiceSourceType
		notFoundErr := services.NewNotFoundError("", "")

		mockLattice.EXPECT().FindService(ctx, sourceName).Return(nil, notFoundErr)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Create(ctx, accessLogSubscription)
		assert.Nil(t, resp)
		assert.True(t, services.IsNotFoundError(err))
	})

	t.Run("Update_ALSAlreadyInSync_SkipsUpdateAndReturnsSuccess", func(t *testing.T) {
		expectOwnedALS(1)
		// When the live destination ARN matches the desired one, the manager
		// should skip UpdateAccessLogSubscription entirely and only reconcile
		// tags. This avoids a redundant mutation call on every reconcile when
		// nothing has drifted.
		accessLogSubscription := simpleAccessLogSubscription(core.UpdateEvent)
		accessLogSubscription.Status = &model.AccessLogSubscriptionStatus{
			Arn: accessLogSubscriptionArn,
		}

		mockLattice.EXPECT().GetAccessLogSubscription(ctx, getALSInput).Return(getALSOutput, nil)
		mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
		// UpdateAccessLogSubscription must not be called.

		mockTagging.EXPECT().UpdateTags(ctx, accessLogSubscriptionArn, gomock.Any(), nil).Return(nil)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Update(ctx, accessLogSubscription)
		assert.Nil(t, err)
		assert.Equal(t, accessLogSubscriptionArn, resp.Arn)
	})

	t.Run("Update_ALSWithDifferentDestination_UpdatesALSAndReturnsSuccess", func(t *testing.T) {
		expectOwnedALS(1)
		// Live destination differs from desired: UpdateAccessLogSubscription
		// must be called.
		accessLogSubscription := simpleAccessLogSubscription(core.UpdateEvent)
		accessLogSubscription.Status = &model.AccessLogSubscriptionStatus{
			Arn: accessLogSubscriptionArn,
		}
		driftedGetALSOutput := &vpclattice.GetAccessLogSubscriptionOutput{
			Arn:            aws.String(accessLogSubscriptionArn),
			ResourceArn:    aws.String(serviceNetworkArn),
			DestinationArn: aws.String(cloudWatchDestinationArn),
		}

		mockLattice.EXPECT().GetAccessLogSubscription(ctx, getALSInput).Return(driftedGetALSOutput, nil)
		mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
		mockLattice.EXPECT().UpdateAccessLogSubscription(ctx, updateALSInput).Return(updateALSOutput, nil)

		mockTagging.EXPECT().UpdateTags(ctx, accessLogSubscriptionArn, gomock.Any(), nil).Return(nil)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Update(ctx, accessLogSubscription)
		assert.Nil(t, err)
		assert.Equal(t, accessLogSubscriptionArn, resp.Arn)
	})

	t.Run("Update_ALSWithDifferentDestinationType_CreatesNewALSThenDeletesOldALSAndReturnsNewALSStatus", func(t *testing.T) {
		expectOwnedALS(2)
		newAccessLogSubscriptionArn := accessLogSubscriptionArn + "new"
		accessLogSubscription := simpleAccessLogSubscription(core.UpdateEvent)
		accessLogSubscription.Status = &model.AccessLogSubscriptionStatus{
			Arn: accessLogSubscriptionArn,
		}
		// Live destination differs from desired so the diff check passes
		// and we reach the UpdateAccessLogSubscription call that returns
		// ConflictException, triggering the create-then-delete flow.
		driftedGetALSOutput := &vpclattice.GetAccessLogSubscriptionOutput{
			Arn:            aws.String(accessLogSubscriptionArn),
			ResourceArn:    aws.String(serviceNetworkArn),
			DestinationArn: aws.String(cloudWatchDestinationArn),
		}
		updateALSErr := &types.ConflictException{
			ResourceType: aws.String("ACCESS_LOG_SUBSCRIPTION"),
		}
		createALSOutput := &vpclattice.CreateAccessLogSubscriptionOutput{
			Arn: aws.String(newAccessLogSubscriptionArn),
		}

		mockLattice.EXPECT().GetAccessLogSubscription(ctx, getALSInput).Return(driftedGetALSOutput, nil)
		mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
		mockLattice.EXPECT().UpdateAccessLogSubscription(ctx, updateALSInput).Return(nil, updateALSErr)
		mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
		mockLattice.EXPECT().CreateAccessLogSubscription(ctx, createALSForSNInput).Return(createALSOutput, nil)
		mockLattice.EXPECT().DeleteAccessLogSubscription(ctx, deleteALSInput).Return(deleteALSOutput, nil)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Update(ctx, accessLogSubscription)
		assert.Nil(t, err)
		assert.Equal(t, newAccessLogSubscriptionArn, resp.Arn)
	})

	t.Run("Update_ALSWithDifferentSource_CreatesNewALSThenDeletesOldALSAndReturnsNewALSStatus", func(t *testing.T) {
		expectOwnedALS(2)
		newAccessLogSubscriptionArn := accessLogSubscriptionArn + "new"
		newSourceArn := serviceNetworkArn + "new"
		newSourceName := sourceName + "new"
		accessLogSubscription := simpleAccessLogSubscription(core.UpdateEvent)
		accessLogSubscription.Spec.SourceName = newSourceName
		accessLogSubscription.Status = &model.AccessLogSubscriptionStatus{
			Arn: accessLogSubscriptionArn,
		}
		serviceNetworkInfo := &services.ServiceNetworkInfo{
			SvcNetwork: types.ServiceNetworkSummary{
				Arn:  aws.String(newSourceArn),
				Name: aws.String(newSourceName),
			},
		}
		createALSInput := &vpclattice.CreateAccessLogSubscriptionInput{
			ResourceIdentifier: aws.String(newSourceArn),
			DestinationArn:     aws.String(s3DestinationArn),
			Tags:               expectedTags,
		}
		createALSOutput := &vpclattice.CreateAccessLogSubscriptionOutput{
			Arn: aws.String(newAccessLogSubscriptionArn),
		}

		mockLattice.EXPECT().GetAccessLogSubscription(ctx, getALSInput).Return(getALSOutput, nil)
		mockLattice.EXPECT().FindServiceNetwork(ctx, newSourceName).Return(serviceNetworkInfo, nil)
		mockLattice.EXPECT().FindServiceNetwork(ctx, newSourceName).Return(serviceNetworkInfo, nil)
		mockLattice.EXPECT().CreateAccessLogSubscription(ctx, createALSInput).Return(createALSOutput, nil)
		mockLattice.EXPECT().DeleteAccessLogSubscription(ctx, deleteALSInput).Return(deleteALSOutput, nil)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Update(ctx, accessLogSubscription)
		assert.Nil(t, err)
		assert.Equal(t, newAccessLogSubscriptionArn, resp.Arn)
	})

	t.Run("Update_ALSDoesNotExistOnGet_CreatesNewALS", func(t *testing.T) {
		expectOwnedALS(1)
		newAccessLogSubscriptionArn := accessLogSubscriptionArn + "new"
		accessLogSubscription := simpleAccessLogSubscription(core.UpdateEvent)
		accessLogSubscription.Status = &model.AccessLogSubscriptionStatus{
			Arn: accessLogSubscriptionArn,
		}
		getALSError := &types.ResourceNotFoundException{
			ResourceType: aws.String("ACCESS_LOG_SUBSCRIPTION"),
		}
		createALSOutput.Arn = aws.String(newAccessLogSubscriptionArn)

		mockLattice.EXPECT().GetAccessLogSubscription(ctx, getALSInput).Return(nil, getALSError)
		mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
		mockLattice.EXPECT().CreateAccessLogSubscription(ctx, createALSForSNInput).Return(createALSOutput, nil)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Update(ctx, accessLogSubscription)
		assert.Nil(t, err)
		assert.Equal(t, newAccessLogSubscriptionArn, resp.Arn)
	})

	t.Run("Update_ALSDoesNotExistOnUpdate_CreatesNewALS", func(t *testing.T) {
		expectOwnedALS(1)
		newAccessLogSubscriptionArn := accessLogSubscriptionArn + "new"
		accessLogSubscription := simpleAccessLogSubscription(core.UpdateEvent)
		accessLogSubscription.Status = &model.AccessLogSubscriptionStatus{
			Arn: accessLogSubscriptionArn,
		}
		// Drifted live destination so the diff check passes and we reach
		// the UpdateAccessLogSubscription call that returns NotFound.
		driftedGetALSOutput := &vpclattice.GetAccessLogSubscriptionOutput{
			Arn:            aws.String(accessLogSubscriptionArn),
			ResourceArn:    aws.String(serviceNetworkArn),
			DestinationArn: aws.String(cloudWatchDestinationArn),
		}
		updateALSError := &types.ResourceNotFoundException{
			ResourceType: aws.String("ACCESS_LOG_SUBSCRIPTION"),
		}
		createALSOutput.Arn = aws.String(newAccessLogSubscriptionArn)

		mockLattice.EXPECT().GetAccessLogSubscription(ctx, getALSInput).Return(driftedGetALSOutput, nil)
		mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
		mockLattice.EXPECT().UpdateAccessLogSubscription(ctx, updateALSInput).Return(nil, updateALSError)
		mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
		mockLattice.EXPECT().CreateAccessLogSubscription(ctx, createALSForSNInput).Return(createALSOutput, nil)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Update(ctx, accessLogSubscription)
		assert.Nil(t, err)
		assert.Equal(t, newAccessLogSubscriptionArn, resp.Arn)
	})

	t.Run("Update_AccessDeniedExceptionReceivedOnGet_ReturnsInvalidError", func(t *testing.T) {
		expectOwnedALS(1)
		accessLogSubscription := simpleAccessLogSubscription(core.UpdateEvent)
		accessLogSubscription.Status = &model.AccessLogSubscriptionStatus{
			Arn: accessLogSubscriptionArn,
		}
		getALSError := &types.AccessDeniedException{}

		mockLattice.EXPECT().GetAccessLogSubscription(ctx, getALSInput).Return(nil, getALSError)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Update(ctx, accessLogSubscription)
		assert.Nil(t, resp)
		assert.True(t, services.IsInvalidError(err))
	})

	t.Run("Update_AccessDeniedExceptionReceivedOnUpdate_ReturnsInvalidError", func(t *testing.T) {
		expectOwnedALS(1)
		accessLogSubscription := simpleAccessLogSubscription(core.UpdateEvent)
		accessLogSubscription.Status = &model.AccessLogSubscriptionStatus{
			Arn: accessLogSubscriptionArn,
		}
		// Drifted live destination so the diff check passes and we reach
		// the UpdateAccessLogSubscription call that returns AccessDenied.
		driftedGetALSOutput := &vpclattice.GetAccessLogSubscriptionOutput{
			Arn:            aws.String(accessLogSubscriptionArn),
			ResourceArn:    aws.String(serviceNetworkArn),
			DestinationArn: aws.String(cloudWatchDestinationArn),
		}
		updateALSError := &types.AccessDeniedException{}

		mockLattice.EXPECT().GetAccessLogSubscription(ctx, getALSInput).Return(driftedGetALSOutput, nil)
		mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
		mockLattice.EXPECT().UpdateAccessLogSubscription(ctx, updateALSInput).Return(nil, updateALSError)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Update(ctx, accessLogSubscription)
		assert.Nil(t, resp)
		assert.True(t, services.IsInvalidError(err))
	})

	t.Run("Update_ServiceNetworkDoesNotExist_ReturnsNotFoundError", func(t *testing.T) {
		expectOwnedALS(1)
		accessLogSubscription := simpleAccessLogSubscription(core.UpdateEvent)
		accessLogSubscription.Status = &model.AccessLogSubscriptionStatus{
			Arn: accessLogSubscriptionArn,
		}
		// Drifted live destination so the diff check passes and we reach
		// the UpdateAccessLogSubscription call that returns NotFound.
		driftedGetALSOutput := &vpclattice.GetAccessLogSubscriptionOutput{
			Arn:            aws.String(accessLogSubscriptionArn),
			ResourceArn:    aws.String(serviceNetworkArn),
			DestinationArn: aws.String(cloudWatchDestinationArn),
		}
		updateALSError := &types.ResourceNotFoundException{
			ResourceType: aws.String("SERVICE_NETWORK"),
		}

		mockLattice.EXPECT().GetAccessLogSubscription(ctx, getALSInput).Return(driftedGetALSOutput, nil)
		mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
		mockLattice.EXPECT().UpdateAccessLogSubscription(ctx, updateALSInput).Return(nil, updateALSError)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Update(ctx, accessLogSubscription)
		assert.Nil(t, resp)
		assert.True(t, services.IsNotFoundError(err))
	})

	t.Run("Update_ServiceDoesNotExist_ReturnsNotFoundError", func(t *testing.T) {
		expectOwnedALS(1)
		accessLogSubscription := simpleAccessLogSubscription(core.UpdateEvent)
		accessLogSubscription.Status = &model.AccessLogSubscriptionStatus{
			Arn: accessLogSubscriptionArn,
		}
		// Drifted live destination so the diff check passes and we reach
		// the UpdateAccessLogSubscription call that returns NotFound.
		driftedGetALSOutput := &vpclattice.GetAccessLogSubscriptionOutput{
			Arn:            aws.String(accessLogSubscriptionArn),
			ResourceArn:    aws.String(serviceNetworkArn),
			DestinationArn: aws.String(cloudWatchDestinationArn),
		}
		updateALSError := &types.ResourceNotFoundException{
			ResourceType: aws.String("SERVICE"),
		}

		mockLattice.EXPECT().GetAccessLogSubscription(ctx, getALSInput).Return(driftedGetALSOutput, nil)
		mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
		mockLattice.EXPECT().UpdateAccessLogSubscription(ctx, updateALSInput).Return(nil, updateALSError)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		resp, err := mgr.Update(ctx, accessLogSubscription)
		assert.Nil(t, resp)
		assert.True(t, services.IsNotFoundError(err))
	})

	t.Run("Test_Delete_AccessLogSubscriptionExists_ReturnsSuccess", func(t *testing.T) {
		expectOwnedALS(1)
		mockLattice.EXPECT().DeleteAccessLogSubscription(ctx, deleteALSInput).Return(deleteALSOutput, nil)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		err := mgr.Delete(ctx, deletedAccessLogSubscription())
		assert.Nil(t, err)
	})

	t.Run("Delete_ALSDoesNotExist_ReturnsSuccess", func(t *testing.T) {
		expectOwnedALS(1)
		deleteALSErr := &types.ResourceNotFoundException{
			ResourceType: aws.String("ACCESS_LOG_SUBSCRIPTION"),
		}

		mockLattice.EXPECT().DeleteAccessLogSubscription(ctx, deleteALSInput).Return(nil, deleteALSErr)

		mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
		err := mgr.Delete(ctx, deletedAccessLogSubscription())
		assert.Nil(t, err)
	})
}

func Test_AccessLogSubscriptionManager_WithAdditionalTags_Create(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := services.NewMockLattice(c)
	mockTagging := services.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	accessLogSubscription := &model.AccessLogSubscription{
		Spec: model.AccessLogSubscriptionSpec{
			SourceType:        model.ServiceNetworkSourceType,
			SourceName:        sourceName,
			DestinationArn:    s3DestinationArn,
			ALPNamespacedName: accessLogPolicyNamespacedName,
			EventType:         core.CreateEvent,
			AdditionalTags: services.Tags{
				"Environment": "Test",
				"Project":     "ALSManager",
			},
		},
	}

	serviceNetworkInfo := &services.ServiceNetworkInfo{
		SvcNetwork: types.ServiceNetworkSummary{
			Arn:  aws.String(serviceNetworkArn),
			Name: aws.String(sourceName),
		},
	}

	baseTags := cloud.DefaultTagsMergedWith(services.Tags{
		model.AccessLogPolicyTagKey: accessLogPolicyNamespacedName.String(),
	})
	expectedTags := cloud.MergeTags(baseTags, accessLogSubscription.Spec.AdditionalTags)

	mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
	mockLattice.EXPECT().CreateAccessLogSubscription(ctx, gomock.Any()).DoAndReturn(
		func(ctx context.Context, input *vpclattice.CreateAccessLogSubscriptionInput, opts ...interface{}) (*vpclattice.CreateAccessLogSubscriptionOutput, error) {
			assert.Equal(t, expectedTags, input.Tags, "ALS tags should include additional tags")
			assert.Equal(t, serviceNetworkArn, *input.ResourceIdentifier)
			assert.Equal(t, s3DestinationArn, *input.DestinationArn)

			return &vpclattice.CreateAccessLogSubscriptionOutput{
				Arn: aws.String(accessLogSubscriptionArn),
			}, nil
		})

	mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
	resp, err := mgr.Create(ctx, accessLogSubscription)
	assert.Nil(t, err)
	assert.Equal(t, accessLogSubscriptionArn, resp.Arn)
}

func Test_AccessLogSubscriptionManager_WithAdditionalTags_Update(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := services.NewMockLattice(c)
	mockTagging := services.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	accessLogSubscription := &model.AccessLogSubscription{
		Spec: model.AccessLogSubscriptionSpec{
			SourceType:        model.ServiceNetworkSourceType,
			SourceName:        sourceName,
			DestinationArn:    s3DestinationArn,
			ALPNamespacedName: accessLogPolicyNamespacedName,
			EventType:         core.UpdateEvent,
			AdditionalTags: services.Tags{
				"Environment": "Prod",
				"Project":     "ALSUpdate",
			},
		},
		Status: &model.AccessLogSubscriptionStatus{
			Arn: accessLogSubscriptionArn,
		},
	}

	serviceNetworkInfo := &services.ServiceNetworkInfo{
		SvcNetwork: types.ServiceNetworkSummary{
			Arn:  aws.String(serviceNetworkArn),
			Name: aws.String(sourceName),
		},
	}

	getALSInput := &vpclattice.GetAccessLogSubscriptionInput{
		AccessLogSubscriptionIdentifier: aws.String(accessLogSubscriptionArn),
	}
	// Drifted live destination so the diff check passes and the test
	// continues to exercise the UpdateAccessLogSubscription path.
	getALSOutput := &vpclattice.GetAccessLogSubscriptionOutput{
		Arn:            aws.String(accessLogSubscriptionArn),
		ResourceArn:    aws.String(serviceNetworkArn),
		DestinationArn: aws.String(cloudWatchDestinationArn),
	}
	updateALSInput := &vpclattice.UpdateAccessLogSubscriptionInput{
		AccessLogSubscriptionIdentifier: aws.String(accessLogSubscriptionArn),
		DestinationArn:                  aws.String(s3DestinationArn),
	}
	updateALSOutput := &vpclattice.UpdateAccessLogSubscriptionOutput{
		Arn: aws.String(accessLogSubscriptionArn),
	}

	mockLattice.EXPECT().ListTagsForResource(ctx, gomock.Any()).Return(
		&vpclattice.ListTagsForResourceOutput{Tags: ownedALSTags(cloud)}, nil)
	mockLattice.EXPECT().GetAccessLogSubscription(ctx, getALSInput).Return(getALSOutput, nil)
	mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
	mockLattice.EXPECT().UpdateAccessLogSubscription(ctx, updateALSInput).Return(updateALSOutput, nil)

	mockTagging.EXPECT().UpdateTags(ctx, accessLogSubscriptionArn, accessLogSubscription.Spec.AdditionalTags, nil).Return(nil)

	mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
	resp, err := mgr.Update(ctx, accessLogSubscription)
	assert.Nil(t, err)
	assert.Equal(t, accessLogSubscriptionArn, resp.Arn)
}

// Test_AccessLogSubscriptionManager_AlreadyInSync_TagsStillReconciled covers
// the in-sync skip path: when the live destination matches the desired one,
// UpdateAccessLogSubscription is skipped but tag drift is still reconciled
// via Tagging.UpdateTags. This protects the contract that operator-managed
// tags continue to converge even when the access log subscription itself is
// already in sync.
func Test_AccessLogSubscriptionManager_AlreadyInSync_TagsStillReconciled(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := services.NewMockLattice(c)
	mockTagging := services.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	accessLogSubscription := &model.AccessLogSubscription{
		Spec: model.AccessLogSubscriptionSpec{
			SourceType:        model.ServiceNetworkSourceType,
			SourceName:        sourceName,
			DestinationArn:    s3DestinationArn,
			ALPNamespacedName: accessLogPolicyNamespacedName,
			EventType:         core.UpdateEvent,
			AdditionalTags: services.Tags{
				"Environment": "Prod",
			},
		},
		Status: &model.AccessLogSubscriptionStatus{
			Arn: accessLogSubscriptionArn,
		},
	}

	serviceNetworkInfo := &services.ServiceNetworkInfo{
		SvcNetwork: types.ServiceNetworkSummary{
			Arn:  aws.String(serviceNetworkArn),
			Name: aws.String(sourceName),
		},
	}

	getALSInput := &vpclattice.GetAccessLogSubscriptionInput{
		AccessLogSubscriptionIdentifier: aws.String(accessLogSubscriptionArn),
	}
	// Live destination matches desired: no UpdateAccessLogSubscription should
	// be called.
	getALSOutput := &vpclattice.GetAccessLogSubscriptionOutput{
		Arn:            aws.String(accessLogSubscriptionArn),
		ResourceArn:    aws.String(serviceNetworkArn),
		DestinationArn: aws.String(s3DestinationArn),
	}

	mockLattice.EXPECT().ListTagsForResource(ctx, gomock.Any()).Return(
		&vpclattice.ListTagsForResourceOutput{Tags: ownedALSTags(cloud)}, nil)
	mockLattice.EXPECT().GetAccessLogSubscription(ctx, getALSInput).Return(getALSOutput, nil)
	mockLattice.EXPECT().FindServiceNetwork(ctx, sourceName).Return(serviceNetworkInfo, nil)
	// UpdateAccessLogSubscription must not be called.
	mockTagging.EXPECT().UpdateTags(ctx, accessLogSubscriptionArn, accessLogSubscription.Spec.AdditionalTags, nil).Return(nil)

	mgr := NewAccessLogSubscriptionManager(gwlog.FallbackLogger, cloud)
	resp, err := mgr.Update(ctx, accessLogSubscription)
	assert.Nil(t, err)
	assert.Equal(t, accessLogSubscriptionArn, resp.Arn)
}

func ownedALSTags(cloud pkg_aws.Cloud) services.Tags {
	return cloud.DefaultTagsMergedWith(services.Tags{model.AccessLogPolicyTagKey: accessLogPolicyNamespacedName.String()})
}

func ownedServiceTags(cloud pkg_aws.Cloud) services.Tags {
	return cloud.DefaultTagsMergedWith(services.Tags{model.K8SRouteNamespaceKey: accessLogPolicyNamespacedName.Namespace})
}

func deletedAccessLogSubscription() *model.AccessLogSubscription {
	als := simpleAccessLogSubscription(core.DeleteEvent)
	als.Status = &model.AccessLogSubscriptionStatus{Arn: accessLogSubscriptionArn}
	return als
}
