package lattice

import (
	"context"
	"errors"
	"testing"

	pkg_aws "github.com/aws/aws-application-networking-k8s/pkg/aws"
	mocks "github.com/aws/aws-application-networking-k8s/pkg/aws/services"
	model "github.com/aws/aws-application-networking-k8s/pkg/model/lattice"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/vpclattice"
	"github.com/aws/aws-sdk-go-v2/service/vpclattice/types"
	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
)

const testPolicyDoc = `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"vpc-lattice-svcs:Invoke","Resource":"*"}]}`

// Test_policyDocsEqual covers the JSON-aware policy comparator. The comparator
// is the load-bearing piece of the diff-before-write optimization: a false
// positive (returning true when docs really differ) would make the controller
// silently skip a Put that the user wanted to happen, leaving the policy not
// applied. So the test explicitly covers identity, harmless variations
// (whitespace, key order), genuine differences, and malformed inputs.
func Test_policyDocsEqual(t *testing.T) {
	tests := []struct {
		name string
		a, b string
		want bool
	}{
		{
			name: "identical strings",
			a:    testPolicyDoc,
			b:    testPolicyDoc,
			want: true,
		},
		{
			name: "same content with different whitespace and indentation",
			a:    testPolicyDoc,
			b: `{
				"Version": "2012-10-17",
				"Statement": [
					{
						"Effect": "Allow",
						"Principal": "*",
						"Action": "vpc-lattice-svcs:Invoke",
						"Resource": "*"
					}
				]
			}`,
			want: true,
		},
		{
			name: "same content with different top-level key order",
			a:    `{"Version":"2012-10-17","Statement":[]}`,
			b:    `{"Statement":[],"Version":"2012-10-17"}`,
			want: true,
		},
		{
			name: "same content with different statement key order",
			a:    `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Action":"vpc-lattice-svcs:Invoke","Resource":"*","Principal":"*"}]}`,
			b:    testPolicyDoc,
			want: true,
		},
		{
			name: "different effect",
			a:    `{"Version":"2012-10-17","Statement":[{"Effect":"Allow","Principal":"*","Action":"vpc-lattice-svcs:Invoke","Resource":"*"}]}`,
			b:    `{"Version":"2012-10-17","Statement":[{"Effect":"Deny","Principal":"*","Action":"vpc-lattice-svcs:Invoke","Resource":"*"}]}`,
			want: false,
		},
		{
			name: "different number of statements",
			a:    testPolicyDoc,
			b:    `{"Version":"2012-10-17","Statement":[]}`,
			want: false,
		},
		{
			// Lists are intentionally compared as ordered. If Lattice ever
			// returns Action lists in a different order than the user wrote,
			// we'll do one extra rewrite — that's harmless and preferable to
			// the false-positive risk of unconditional list normalization.
			name: "list ordering treated as significant",
			a:    `{"Action":["a","b"]}`,
			b:    `{"Action":["b","a"]}`,
			want: false,
		},
		{
			name: "first arg empty",
			a:    "",
			b:    testPolicyDoc,
			want: false,
		},
		{
			name: "second arg empty",
			a:    testPolicyDoc,
			b:    "",
			want: false,
		},
		{
			name: "first arg malformed JSON",
			a:    "{not json",
			b:    testPolicyDoc,
			want: false,
		},
		{
			name: "second arg malformed JSON",
			a:    testPolicyDoc,
			b:    "{not json",
			want: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, policyDocsEqual(tt.a, tt.b))
		})
	}
}

// Test_IAMAuthPolicyManager_Put_ServiceNetwork_InSync verifies the
// diff-before-write optimization for a Gateway-targeted (ServiceNetwork)
// policy: when Lattice already reports State=Active and the same policy doc,
// neither PutAuthPolicy nor UpdateServiceNetwork is called.
//
// The test uses gomock's strict expectations to prove the calls are absent —
// any unexpected call to a write API would fail the test.
func Test_IAMAuthPolicyManager_Put_ServiceNetwork_InSync(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()

	mockCloud := pkg_aws.NewMockCloud(c)
	mockLattice := mocks.NewMockLattice(c)
	mockCloud.EXPECT().Lattice().Return(mockLattice).AnyTimes()

	mockLattice.EXPECT().FindServiceNetwork(ctx, "test-gateway").Return(
		&mocks.ServiceNetworkInfo{
			SvcNetwork: types.ServiceNetworkSummary{Id: aws.String("sn-1234")},
		}, nil)
	mockLattice.EXPECT().GetAuthPolicy(ctx, gomock.Any()).Return(
		&vpclattice.GetAuthPolicyOutput{
			Policy: aws.String(testPolicyDoc),
			State:  types.AuthPolicyStateActive,
		}, nil)
	// PutAuthPolicy and UpdateServiceNetwork must not be called.

	mgr := NewIAMAuthPolicyManager(mockCloud)
	status, err := mgr.Put(ctx, model.IAMAuthPolicy{
		Type:   model.ServiceNetworkType,
		Name:   "test-gateway",
		Policy: testPolicyDoc,
	})
	assert.NoError(t, err)
	assert.Equal(t, "sn-1234", status.ResourceId)
}

// Test_IAMAuthPolicyManager_Put_Service_InSync uses the real defaultCloud over
// a mocked Lattice client so putSvc's ownership check runs its real logic.
func Test_IAMAuthPolicyManager_Put_Service_InSync(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()

	mockLattice := mocks.NewMockLattice(c)
	cloud := pkg_aws.NewDefaultCloud(mockLattice, TestCloudConfig)

	svcArn := "arn:aws:vpc-lattice:region:account-id:service/svc-5678"
	mockLattice.EXPECT().FindService(ctx, "test-service").Return(
		&types.ServiceSummary{Arn: aws.String(svcArn), Id: aws.String("svc-5678")}, nil)
	mockLattice.EXPECT().ListTagsForResource(ctx, gomock.Any()).Return(
		&vpclattice.ListTagsForResourceOutput{
			Tags: map[string]string{
				"application-networking.k8s.aws/ManagedBy":      "account-id/cluster/vpc-id",
				"application-networking.k8s.aws/RouteNamespace": "ns-1",
			},
		}, nil)
	mockLattice.EXPECT().GetAuthPolicy(ctx, gomock.Any()).Return(
		&vpclattice.GetAuthPolicyOutput{
			Policy: aws.String(testPolicyDoc),
			State:  types.AuthPolicyStateActive,
		}, nil)
	// PutAuthPolicy and UpdateService must not be called.

	mgr := NewIAMAuthPolicyManager(cloud)
	status, err := mgr.Put(ctx, model.IAMAuthPolicy{
		Type:      model.ServiceType,
		Name:      "test-service",
		Policy:    testPolicyDoc,
		Namespace: "ns-1",
	})
	assert.NoError(t, err)
	assert.Equal(t, "svc-5678", status.ResourceId)
}

func Test_IAMAuthPolicyManager_PutSvc_ForeignOwned_Rejected(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()

	mockLattice := mocks.NewMockLattice(c)
	cloud := pkg_aws.NewDefaultCloud(mockLattice, TestCloudConfig)

	svcArn := "arn:aws:vpc-lattice:region:999999999999:service/svc-other"
	mockLattice.EXPECT().FindService(ctx, "foreign-service").Return(
		&types.ServiceSummary{Arn: aws.String(svcArn), Id: aws.String("svc-other")}, nil)
	mockLattice.EXPECT().ListTagsForResource(ctx, gomock.Any()).Return(
		&vpclattice.ListTagsForResourceOutput{
			Tags: map[string]string{
				"application-networking.k8s.aws/ManagedBy": "other-account/other-cluster/other-vpc",
			},
		}, nil)
	// GetAuthPolicy, PutAuthPolicy, and UpdateService must not be called.

	mgr := NewIAMAuthPolicyManager(cloud)
	_, err := mgr.Put(ctx, model.IAMAuthPolicy{
		Type:   model.ServiceType,
		Name:   "foreign-service",
		Policy: testPolicyDoc,
	})
	assert.Error(t, err)
	assert.True(t, mocks.IsConflictError(err), "expected ConflictError, got: %v", err)
}

func Test_IAMAuthPolicyManager_PutSvc_Owned_Writes(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()

	mockLattice := mocks.NewMockLattice(c)
	cloud := pkg_aws.NewDefaultCloud(mockLattice, TestCloudConfig)

	svcArn := "arn:aws:vpc-lattice:region:account-id:service/svc-5678"
	mockLattice.EXPECT().FindService(ctx, "test-service").Return(
		&types.ServiceSummary{Arn: aws.String(svcArn), Id: aws.String("svc-5678")}, nil)
	mockLattice.EXPECT().ListTagsForResource(ctx, gomock.Any()).Return(
		&vpclattice.ListTagsForResourceOutput{
			Tags: map[string]string{
				"application-networking.k8s.aws/ManagedBy":      "account-id/cluster/vpc-id",
				"application-networking.k8s.aws/RouteNamespace": "ns-1",
			},
		}, nil)
	mockLattice.EXPECT().GetAuthPolicy(ctx, gomock.Any()).Return(
		&vpclattice.GetAuthPolicyOutput{
			Policy: aws.String(`{"Version":"2012-10-17","Statement":[]}`), // different from desired
			State:  types.AuthPolicyStateActive,
		}, nil)
	mockLattice.EXPECT().PutAuthPolicy(ctx, gomock.Any()).Return(
		&vpclattice.PutAuthPolicyOutput{}, nil)
	mockLattice.EXPECT().UpdateService(ctx, gomock.Any()).Return(
		&vpclattice.UpdateServiceOutput{}, nil)

	mgr := NewIAMAuthPolicyManager(cloud)
	status, err := mgr.Put(ctx, model.IAMAuthPolicy{
		Type:      model.ServiceType,
		Name:      "test-service",
		Policy:    testPolicyDoc,
		Namespace: "ns-1",
	})
	assert.NoError(t, err)
	assert.Equal(t, "svc-5678", status.ResourceId)
}

// Test_IAMAuthPolicyManager_DeleteSvc_ForeignOwned_Skipped covers a tenant
// forging the IAMAuthPolicy resource-id annotation to point delete at a
// foreign-owned Service. deleteSvc must verify ownership and skip without
// disabling IAM auth or deleting the auth policy on that Service.
func Test_IAMAuthPolicyManager_DeleteSvc_ForeignOwned_Skipped(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()

	mockLattice := mocks.NewMockLattice(c)
	cloud := pkg_aws.NewDefaultCloud(mockLattice, TestCloudConfig)

	svcArn := "arn:aws:vpc-lattice:region:999999999999:service/svc-foreign"
	mockLattice.EXPECT().GetService(ctx, gomock.Any()).Return(
		&vpclattice.GetServiceOutput{Arn: aws.String(svcArn), Id: aws.String("svc-foreign")}, nil)
	mockLattice.EXPECT().ListTagsForResource(ctx, gomock.Any()).Return(
		&vpclattice.ListTagsForResourceOutput{
			Tags: map[string]string{
				"application-networking.k8s.aws/ManagedBy": "other-account/other-cluster/other-vpc",
			},
		}, nil)
	// UpdateService and DeleteAuthPolicy must not be called for a foreign Service.

	mgr := NewIAMAuthPolicyManager(cloud)
	status, err := mgr.Delete(ctx, model.IAMAuthPolicy{
		Type:       model.ServiceType,
		ResourceId: "svc-foreign", // forged annotation value
		Namespace:  "ns-1",
	})
	assert.True(t, mocks.IsConflictError(err), "expected ConflictError, got: %v", err)
	assert.Equal(t, "svc-foreign", status.ResourceId)
}

// Test_IAMAuthPolicyManager_DeleteSvc_Owned covers deleting an owned Service's
// auth policy: ownership verified, then IAM auth disabled and policy deleted.
func Test_IAMAuthPolicyManager_DeleteSvc_Owned(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()

	mockLattice := mocks.NewMockLattice(c)
	cloud := pkg_aws.NewDefaultCloud(mockLattice, TestCloudConfig)

	svcArn := "arn:aws:vpc-lattice:region:account-id:service/svc-5678"
	mockLattice.EXPECT().GetService(ctx, gomock.Any()).Return(
		&vpclattice.GetServiceOutput{Arn: aws.String(svcArn), Id: aws.String("svc-5678")}, nil)
	mockLattice.EXPECT().ListTagsForResource(ctx, gomock.Any()).Return(
		&vpclattice.ListTagsForResourceOutput{
			Tags: map[string]string{
				"application-networking.k8s.aws/ManagedBy":      "account-id/cluster/vpc-id",
				"application-networking.k8s.aws/RouteNamespace": "ns-1",
			},
		}, nil)
	mockLattice.EXPECT().UpdateService(ctx, gomock.Any()).Return(
		&vpclattice.UpdateServiceOutput{}, nil)
	mockLattice.EXPECT().DeleteAuthPolicy(ctx, gomock.Any()).Return(
		&vpclattice.DeleteAuthPolicyOutput{}, nil)

	mgr := NewIAMAuthPolicyManager(cloud)
	status, err := mgr.Delete(ctx, model.IAMAuthPolicy{
		Type:       model.ServiceType,
		ResourceId: "svc-5678",
		Namespace:  "ns-1",
	})
	assert.NoError(t, err)
	assert.Equal(t, "svc-5678", status.ResourceId)
}

// Test_IAMAuthPolicyManager_Put_Drifted_PolicyDoc covers the case where the
// resource has AuthType=AWS_IAM (State=Active) but the attached policy
// document differs from the desired one. The rewrite path must still fire.
func Test_IAMAuthPolicyManager_Put_Drifted_PolicyDoc(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()

	mockCloud := pkg_aws.NewMockCloud(c)
	mockLattice := mocks.NewMockLattice(c)
	mockCloud.EXPECT().Lattice().Return(mockLattice).AnyTimes()

	mockLattice.EXPECT().FindServiceNetwork(ctx, "test-gateway").Return(
		&mocks.ServiceNetworkInfo{
			SvcNetwork: types.ServiceNetworkSummary{Id: aws.String("sn-1234")},
		}, nil)
	mockLattice.EXPECT().GetAuthPolicy(ctx, gomock.Any()).Return(
		&vpclattice.GetAuthPolicyOutput{
			Policy: aws.String(`{"Version":"2012-10-17","Statement":[]}`), // different from desired
			State:  types.AuthPolicyStateActive,
		}, nil)
	mockLattice.EXPECT().PutAuthPolicy(ctx, gomock.Any()).Return(
		&vpclattice.PutAuthPolicyOutput{}, nil)
	mockLattice.EXPECT().UpdateServiceNetwork(ctx, gomock.Any()).Return(
		&vpclattice.UpdateServiceNetworkOutput{}, nil)

	mgr := NewIAMAuthPolicyManager(mockCloud)
	status, err := mgr.Put(ctx, model.IAMAuthPolicy{
		Type:   model.ServiceNetworkType,
		Name:   "test-gateway",
		Policy: testPolicyDoc,
	})
	assert.NoError(t, err)
	assert.Equal(t, "sn-1234", status.ResourceId)
}

// Test_IAMAuthPolicyManager_Put_Drifted_AuthType covers the case where the
// policy document matches but the resource's AuthType is not AWS_IAM
// (State=Inactive). Both calls must still fire — we don't bother
// distinguishing partial drift, see putSn comment.
func Test_IAMAuthPolicyManager_Put_Drifted_AuthType(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()

	mockCloud := pkg_aws.NewMockCloud(c)
	mockLattice := mocks.NewMockLattice(c)
	mockCloud.EXPECT().Lattice().Return(mockLattice).AnyTimes()

	mockLattice.EXPECT().FindServiceNetwork(ctx, "test-gateway").Return(
		&mocks.ServiceNetworkInfo{
			SvcNetwork: types.ServiceNetworkSummary{Id: aws.String("sn-1234")},
		}, nil)
	mockLattice.EXPECT().GetAuthPolicy(ctx, gomock.Any()).Return(
		&vpclattice.GetAuthPolicyOutput{
			Policy: aws.String(testPolicyDoc),
			State:  types.AuthPolicyStateInactive,
		}, nil)
	mockLattice.EXPECT().PutAuthPolicy(ctx, gomock.Any()).Return(
		&vpclattice.PutAuthPolicyOutput{}, nil)
	mockLattice.EXPECT().UpdateServiceNetwork(ctx, gomock.Any()).Return(
		&vpclattice.UpdateServiceNetworkOutput{}, nil)

	mgr := NewIAMAuthPolicyManager(mockCloud)
	status, err := mgr.Put(ctx, model.IAMAuthPolicy{
		Type:   model.ServiceNetworkType,
		Name:   "test-gateway",
		Policy: testPolicyDoc,
	})
	assert.NoError(t, err)
	assert.Equal(t, "sn-1234", status.ResourceId)
}

// Test_IAMAuthPolicyManager_Put_GetAuthPolicy_NotFound covers the case where
// GetAuthPolicy returns ResourceNotFoundException (no policy ever attached).
// The manager treats this as "needs rewrite" rather than an error.
func Test_IAMAuthPolicyManager_Put_GetAuthPolicy_NotFound(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()

	mockCloud := pkg_aws.NewMockCloud(c)
	mockLattice := mocks.NewMockLattice(c)
	mockCloud.EXPECT().Lattice().Return(mockLattice).AnyTimes()

	mockLattice.EXPECT().FindServiceNetwork(ctx, "test-gateway").Return(
		&mocks.ServiceNetworkInfo{
			SvcNetwork: types.ServiceNetworkSummary{Id: aws.String("sn-1234")},
		}, nil)
	mockLattice.EXPECT().GetAuthPolicy(ctx, gomock.Any()).Return(
		nil, mocks.NewNotFoundError("auth policy", "sn-1234"))
	mockLattice.EXPECT().PutAuthPolicy(ctx, gomock.Any()).Return(
		&vpclattice.PutAuthPolicyOutput{}, nil)
	mockLattice.EXPECT().UpdateServiceNetwork(ctx, gomock.Any()).Return(
		&vpclattice.UpdateServiceNetworkOutput{}, nil)

	mgr := NewIAMAuthPolicyManager(mockCloud)
	status, err := mgr.Put(ctx, model.IAMAuthPolicy{
		Type:   model.ServiceNetworkType,
		Name:   "test-gateway",
		Policy: testPolicyDoc,
	})
	assert.NoError(t, err)
	assert.Equal(t, "sn-1234", status.ResourceId)
}

// Test_IAMAuthPolicyManager_Put_GetAuthPolicy_OtherError verifies that an
// unexpected error from GetAuthPolicy is bubbled up rather than swallowed.
// We must not skip the rewrite based on an inconclusive read.
func Test_IAMAuthPolicyManager_Put_GetAuthPolicy_OtherError(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()

	mockCloud := pkg_aws.NewMockCloud(c)
	mockLattice := mocks.NewMockLattice(c)
	mockCloud.EXPECT().Lattice().Return(mockLattice).AnyTimes()

	mockLattice.EXPECT().FindServiceNetwork(ctx, "test-gateway").Return(
		&mocks.ServiceNetworkInfo{
			SvcNetwork: types.ServiceNetworkSummary{Id: aws.String("sn-1234")},
		}, nil)
	getErr := errors.New("throttled")
	mockLattice.EXPECT().GetAuthPolicy(ctx, gomock.Any()).Return(nil, getErr)
	// PutAuthPolicy and UpdateServiceNetwork must not be called.

	mgr := NewIAMAuthPolicyManager(mockCloud)
	_, err := mgr.Put(ctx, model.IAMAuthPolicy{
		Type:   model.ServiceNetworkType,
		Name:   "test-gateway",
		Policy: testPolicyDoc,
	})
	assert.ErrorIs(t, err, getErr)
}

// Test_IAMAuthPolicyManager_Delete_UnknownType verifies that an unknown
// resource type returns an error rather than panicking.
func Test_IAMAuthPolicyManager_Delete_UnknownType(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()

	mockCloud := pkg_aws.NewMockCloud(c)
	mgr := NewIAMAuthPolicyManager(mockCloud)

	_, err := mgr.Delete(ctx, model.IAMAuthPolicy{Type: "bogus"})
	assert.Error(t, err)
}

func Test_IAMAuthPolicyManager_Svc_RouteNamespace(t *testing.T) {
	const svcArn = "arn:aws:vpc-lattice:region:account-id:service/svc-5678"
	ownedTags := func(routeNamespace string) map[string]string {
		tags := map[string]string{"application-networking.k8s.aws/ManagedBy": "account-id/cluster/vpc-id"}
		if routeNamespace != "" {
			tags["application-networking.k8s.aws/RouteNamespace"] = routeNamespace
		}
		return tags
	}
	tests := []struct {
		name           string
		routeNamespace string
		wantConflict   bool
	}{
		{name: "route in another namespace", routeNamespace: "victim", wantConflict: true},
		{name: "no route tags", routeNamespace: ""},
	}
	for _, tt := range tests {
		t.Run("put "+tt.name, func(t *testing.T) {
			c := gomock.NewController(t)
			ctx := context.TODO()
			mockLattice := mocks.NewMockLattice(c)
			mgr := NewIAMAuthPolicyManager(pkg_aws.NewDefaultCloud(mockLattice, TestCloudConfig))
			mockLattice.EXPECT().FindService(ctx, "svc-name").Return(
				&types.ServiceSummary{Arn: aws.String(svcArn), Id: aws.String("svc-5678")}, nil)
			mockLattice.EXPECT().ListTagsForResource(ctx, gomock.Any()).Return(
				&vpclattice.ListTagsForResourceOutput{Tags: ownedTags(tt.routeNamespace)}, nil)
			// GetAuthPolicy, PutAuthPolicy and UpdateService must not be called.

			_, err := mgr.Put(ctx, model.IAMAuthPolicy{
				Type: model.ServiceType, Name: "svc-name", Policy: testPolicyDoc, Namespace: "tenant"})
			assert.Error(t, err)
			// A missing route tag is retried until the route controller adds it.
			assert.Equal(t, tt.wantConflict, mocks.IsConflictError(err), "err: %v", err)
			assert.NotContains(t, err.Error(), "victim")
		})
		t.Run("delete "+tt.name, func(t *testing.T) {
			c := gomock.NewController(t)
			ctx := context.TODO()
			mockLattice := mocks.NewMockLattice(c)
			mgr := NewIAMAuthPolicyManager(pkg_aws.NewDefaultCloud(mockLattice, TestCloudConfig))
			mockLattice.EXPECT().GetService(ctx, gomock.Any()).Return(
				&vpclattice.GetServiceOutput{Arn: aws.String(svcArn), Id: aws.String("svc-5678")}, nil)
			mockLattice.EXPECT().ListTagsForResource(ctx, gomock.Any()).Return(
				&vpclattice.ListTagsForResourceOutput{Tags: ownedTags(tt.routeNamespace)}, nil)
			// UpdateService and DeleteAuthPolicy must not be called.

			_, err := mgr.Delete(ctx, model.IAMAuthPolicy{
				Type: model.ServiceType, ResourceId: "svc-5678", Namespace: "tenant"})
			// Skipped, not retried, so a finalizer cannot get stuck.
			assert.True(t, mocks.IsConflictError(err), "err: %v", err)
		})
	}
}
