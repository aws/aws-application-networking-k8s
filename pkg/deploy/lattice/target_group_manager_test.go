package lattice

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/vpclattice"
	"github.com/aws/aws-sdk-go-v2/service/vpclattice/types"
	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1alpha2 "sigs.k8s.io/gateway-api/apis/v1alpha2"

	anv1alpha1 "github.com/aws/aws-application-networking-k8s/pkg/apis/applicationnetworking/v1alpha1"
	pkg_aws "github.com/aws/aws-application-networking-k8s/pkg/aws"
	mocks "github.com/aws/aws-application-networking-k8s/pkg/aws/services"
	"github.com/aws/aws-application-networking-k8s/pkg/config"
	"github.com/aws/aws-application-networking-k8s/pkg/model/core"
	model "github.com/aws/aws-application-networking-k8s/pkg/model/lattice"
	lattice_runtime "github.com/aws/aws-application-networking-k8s/pkg/runtime"
	"github.com/aws/aws-application-networking-k8s/pkg/utils/gwlog"
)

// target group does not exist, and is active after creation
func Test_CreateTargetGroup_TGNotExist_Active(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()

	config.VpcID = "vpc-id"
	config.ClusterName = "cluster-name"
	mockLattice := mocks.NewMockLattice(c)
	mockTagging := mocks.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	tgTypes := [2]string{"by-backendref", "by-serviceexport"}

	for _, tgType := range tgTypes {
		var tgSpec model.TargetGroupSpec

		if tgType == "by-serviceexport" {
			// testing targetgroup for serviceexport
			tgSpec = model.TargetGroupSpec{
				Port:            int32(8080),
				Protocol:        "HTTP",
				ProtocolVersion: string(types.TargetGroupProtocolVersionHttp1),
			}
			tgSpec.VpcId = config.VpcID
			tgSpec.K8SClusterName = config.ClusterName
			tgSpec.K8SSourceType = model.SourceTypeSvcExport
			tgSpec.K8SServiceName = "exportsvc1"
			tgSpec.K8SServiceNamespace = "default"
			tgSpec.Type = model.TargetGroupTypeIP
		} else if tgType == "by-backendref" {
			// testing targetgroup for backendref
			tgSpec = model.TargetGroupSpec{
				Port:            int32(8080),
				Protocol:        "HTTP",
				ProtocolVersion: string(types.TargetGroupProtocolVersionHttp1),
			}
			tgSpec.VpcId = config.VpcID
			tgSpec.K8SClusterName = config.ClusterName
			tgSpec.K8SSourceType = model.SourceTypeHTTPRoute
			tgSpec.K8SServiceName = "backend-svc1"
			tgSpec.K8SServiceNamespace = "default"
			tgSpec.K8SRouteName = "httproute1"
			tgSpec.K8SRouteNamespace = "default"
			tgSpec.Type = model.TargetGroupTypeIP
		}

		tgSpec.AdditionalTags = map[string]string{
			"Environment": "Test",
			"Project":     "TGManager",
		}

		tgCreateInput := model.TargetGroup{
			ResourceMeta: core.ResourceMeta{},
			Spec:         tgSpec,
		}

		expectedTags := cloud.DefaultTags()
		expectedTags[model.K8SServiceNameKey] = tgSpec.K8SServiceName
		expectedTags[model.K8SServiceNamespaceKey] = tgSpec.K8SServiceNamespace
		expectedTags[model.K8SClusterNameKey] = tgSpec.K8SClusterName
		expectedTags[model.K8SProtocolVersionKey] = tgSpec.ProtocolVersion

		if tgType == "by-serviceexport" {
			value := string(model.SourceTypeSvcExport)
			expectedTags[model.K8SSourceTypeKey] = value
		} else if tgType == "by-backendref" {
			value := string(model.SourceTypeHTTPRoute)
			expectedTags[model.K8SSourceTypeKey] = value
			expectedTags[model.K8SRouteNameKey] = tgSpec.K8SRouteName
			expectedTags[model.K8SRouteNamespaceKey] = tgSpec.K8SRouteNamespace
		}

		expectedTags["Environment"] = "Test"
		expectedTags["Project"] = "TGManager"

		mockTagging.EXPECT().FindResourcesByTags(ctx, gomock.Any(), gomock.Any()).Return(nil, nil)
		mockLattice.EXPECT().ListTargetGroupsAsList(ctx, gomock.Any()).Return(nil, nil) // tag index miss is confirmed in VPC Lattice
		mockLattice.EXPECT().CreateTargetGroup(ctx, gomock.Any()).DoAndReturn(
			func(ctx context.Context, input *vpclattice.CreateTargetGroupInput, arg3 ...interface{}) (*vpclattice.CreateTargetGroupOutput, error) {
				assert.Equal(t, aws.Int32(tgSpec.Port), input.Config.Port)
				assert.Equal(t, tgSpec.Protocol, string(input.Config.Protocol))
				assert.Equal(t, tgSpec.ProtocolVersion, string(input.Config.ProtocolVersion))
				assert.Equal(t, expectedTags, input.Tags)
				assert.Equal(t, tgSpec.VpcId, *input.Config.VpcIdentifier)

				return &vpclattice.CreateTargetGroupOutput{
					Arn:    aws.String("tg-arn-1"),
					Id:     aws.String("tg-id-1"),
					Name:   aws.String("tg-name-1"),
					Status: types.TargetGroupStatusActive,
				}, nil
			},
		)

		tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)
		resp, err := tgManager.Upsert(ctx, &tgCreateInput)

		assert.Nil(t, err)
		assert.Equal(t, "tg-arn-1", resp.Arn)
		assert.Equal(t, "tg-id-1", resp.Id)
		assert.Equal(t, "tg-name-1", resp.Name)
	}
}

// target group status is failed, and is active after creation
func Test_CreateTargetGroup_TGFailed_Active(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()

	mockLattice := mocks.NewMockLattice(c)
	mockTagging := mocks.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	tgSpec := model.TargetGroupSpec{}
	tgSpec.K8SRouteName = "route1"
	tgSpec.K8SRouteNamespace = "ns1"
	tgCreateInput := model.TargetGroup{
		ResourceMeta: core.ResourceMeta{},
		Spec:         tgSpec,
	}

	arn := "12345678912345678912"
	id := "12345678912345678912"
	name := "test"
	tgStatus := types.TargetGroupStatusActive
	tgCreateOutput := &vpclattice.CreateTargetGroupOutput{
		Arn:    &arn,
		Id:     &id,
		Name:   &name,
		Status: tgStatus,
	}

	beforeCreateStatus := types.TargetGroupStatusCreateFailed
	tgOutput := vpclattice.GetTargetGroupOutput{
		Arn:    &arn,
		Id:     &id,
		Name:   &name,
		Status: beforeCreateStatus,
		Config: &types.TargetGroupConfig{},
	}

	mockTagging.EXPECT().FindResourcesByTags(ctx, gomock.Any(), gomock.Any()).Return([]string{arn}, nil)
	mockLattice.EXPECT().GetTargetGroup(ctx, gomock.Any()).Return(&tgOutput, nil)
	// the only indexed target group failed to create, so the miss is confirmed in VPC Lattice
	mockLattice.EXPECT().ListTargetGroupsAsList(ctx, gomock.Any()).Return(nil, nil)

	mockLattice.EXPECT().CreateTargetGroup(ctx, gomock.Any()).Return(tgCreateOutput, nil)
	tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)
	resp, err := tgManager.Upsert(ctx, &tgCreateInput)

	assert.Nil(t, err)
	assert.Equal(t, arn, resp.Arn)
	assert.Equal(t, id, resp.Id)
}

// target group status is active before creation, no need to recreate
func Test_CreateTargetGroup_TGActive_UpdateHealthCheck(t *testing.T) {
	tests := []struct {
		name              string
		healthCheckConfig *types.HealthCheckConfig
		wantErr           bool
	}{
		{
			name: "includes health check",
			healthCheckConfig: &types.HealthCheckConfig{
				Enabled: aws.Bool(false),
			},
			wantErr: false,
		},
		{
			name:              "health check nil",
			healthCheckConfig: nil,
			wantErr:           false,
		},
		{
			name:    "health check missing",
			wantErr: true,
		},
	}

	ctx := context.TODO()

	arn := "12345678912345678912"
	id := "12345678912345678912"

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := gomock.NewController(t)
			defer c.Finish()

			mockLattice := mocks.NewMockLattice(c)
			mockTagging := mocks.NewMockTagging(c)
			cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

			tgSpec := model.TargetGroupSpec{
				Port:              80,
				Protocol:          string(types.TargetGroupProtocolHttps),
				ProtocolVersion:   string(types.TargetGroupProtocolVersionHttp1),
				HealthCheckConfig: tt.healthCheckConfig,
				AdditionalTags: map[string]string{
					"Environment": "Test",
					"Project":     "UpdateTest",
				},
			}

			tgCreateInput := model.TargetGroup{
				ResourceMeta: core.ResourceMeta{},
				Spec:         tgSpec,
			}

			tgOutput := vpclattice.GetTargetGroupOutput{
				Arn:    &arn,
				Id:     &id,
				Name:   aws.String("test-https-http1"),
				Status: types.TargetGroupStatusActive,
				Config: &types.TargetGroupConfig{
					Port:            aws.Int32(80),
					Protocol:        types.TargetGroupProtocolHttps,
					ProtocolVersion: types.TargetGroupProtocolVersionHttp1,
				},
			}

			mockTagging.EXPECT().FindResourcesByTags(ctx, gomock.Any(), gomock.Any()).Return([]string{arn}, nil)
			mockLattice.EXPECT().GetTargetGroup(ctx, gomock.Any()).Return(&tgOutput, nil)

			mockTagging.EXPECT().UpdateTags(ctx, arn, tgSpec.AdditionalTags, nil).Return(nil)

			if tt.wantErr {
				mockLattice.EXPECT().UpdateTargetGroup(ctx, gomock.Any()).Return(nil, errors.New("error"))
			} else {
				mockLattice.EXPECT().UpdateTargetGroup(ctx, gomock.Any()).Return(nil, nil)
			}

			tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)
			resp, err := tgManager.Upsert(ctx, &tgCreateInput)

			if tt.wantErr {
				assert.NotNil(t, err)
			} else {
				assert.Nil(t, err)
				assert.Equal(t, arn, resp.Arn)
				assert.Equal(t, id, resp.Id)
			}
		})
	}
}

func Test_CreateTargetGroup_TGActive_HealthCheckSame(t *testing.T) {
	ctx := context.TODO()
	c := gomock.NewController(t)
	defer c.Finish()

	mockLattice := mocks.NewMockLattice(c)
	mockTagging := mocks.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	hcConfig := &types.HealthCheckConfig{
		Enabled:                    aws.Bool(true),
		HealthCheckIntervalSeconds: aws.Int32(3),
		HealthCheckTimeoutSeconds:  aws.Int32(3),
		HealthyThresholdCount:      aws.Int32(3),
		Matcher:                    &types.MatcherMemberHttpCode{Value: "200"},
		Path:                       aws.String("/"),
		Port:                       nil,
		Protocol:                   types.TargetGroupProtocolHttps,
		ProtocolVersion:            types.HealthCheckProtocolVersionHttp1,
		UnhealthyThresholdCount:    aws.Int32(3),
	}
	tgSpec := model.TargetGroupSpec{
		Port:              80,
		Protocol:          string(types.TargetGroupProtocolHttps),
		ProtocolVersion:   string(types.TargetGroupProtocolVersionHttp1),
		HealthCheckConfig: hcConfig,
	}

	tgCreateInput := model.TargetGroup{
		ResourceMeta: core.ResourceMeta{},
		Spec:         tgSpec,
	}

	tgOutput := vpclattice.GetTargetGroupOutput{
		Arn:    aws.String("arn"),
		Id:     aws.String("id"),
		Name:   aws.String("test-https-http1"),
		Status: types.TargetGroupStatusActive,
		Config: &types.TargetGroupConfig{
			Port:            aws.Int32(80),
			HealthCheck:     hcConfig,
			Protocol:        types.TargetGroupProtocolHttps,
			ProtocolVersion: types.TargetGroupProtocolVersionHttp1,
		},
	}

	mockTagging.EXPECT().FindResourcesByTags(ctx, gomock.Any(), gomock.Any()).Return([]string{"arn"}, nil)
	mockLattice.EXPECT().GetTargetGroup(ctx, gomock.Any()).Return(&tgOutput, nil)

	mockTagging.EXPECT().UpdateTags(ctx, "arn", gomock.Any(), nil).Return(nil)

	mockLattice.EXPECT().UpdateTargetGroup(ctx, gomock.Any()).Times(0)

	tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)
	resp, err := tgManager.Upsert(ctx, &tgCreateInput)

	assert.Nil(t, err)
	assert.Equal(t, "arn", resp.Arn)
	assert.Equal(t, "id", resp.Id)
}

// target group status is create-in-progress before creation, return Retry
func Test_CreateTargetGroup_ExistingTG_Status_Retry(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := mocks.NewMockLattice(c)
	mockTagging := mocks.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	tgSpec := model.TargetGroupSpec{
		Port:            80,
		Protocol:        "HTTP",
		ProtocolVersion: "HTTP1",
	}
	tgCreateInput := model.TargetGroup{
		Spec: tgSpec,
	}
	arn := "12345678912345678912"
	id := "12345678912345678912"
	name := "test"

	retryStatuses := []types.TargetGroupStatus{
		types.TargetGroupStatusCreateInProgress,
		types.TargetGroupStatusDeleteInProgress,
	}

	for _, retryStatus := range retryStatuses {
		t.Run(fmt.Sprintf("retry on status %s", retryStatus), func(t *testing.T) {
			beforeCreateStatus := retryStatus
			tgOutput := vpclattice.GetTargetGroupOutput{
				Arn:    &arn,
				Id:     &id,
				Name:   &name,
				Status: beforeCreateStatus,
				Config: &types.TargetGroupConfig{
					Port:            aws.Int32(80),
					Protocol:        types.TargetGroupProtocol("HTTP"),
					ProtocolVersion: types.TargetGroupProtocolVersion("HTTP1"),
				},
			}

			mockTagging.EXPECT().FindResourcesByTags(ctx, gomock.Any(), gomock.Any()).Return([]string{arn}, nil)
			mockLattice.EXPECT().GetTargetGroup(ctx, gomock.Any()).Return(&tgOutput, nil)

			tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)
			_, err := tgManager.Upsert(ctx, &tgCreateInput)

			var requeueNeededAfter *lattice_runtime.RequeueNeededAfter
			assert.True(t, errors.As(err, &requeueNeededAfter))
		})
	}
}

// target group is not in-progress before, get create-in-progress, should return retry
func Test_CreateTargetGroup_NewTG_RetryStatus(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := mocks.NewMockLattice(c)
	mockTagging := mocks.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	tgSpec := model.TargetGroupSpec{
		Port:     80,
		Protocol: "HTTP",
	}
	tgCreateInput := model.TargetGroup{
		ResourceMeta: core.ResourceMeta{},
		Spec:         tgSpec,
	}
	arn := "12345678912345678912"
	id := "12345678912345678912"
	name := "test"

	retryStatuses := []types.TargetGroupStatus{
		types.TargetGroupStatusDeleteInProgress,
		types.TargetGroupStatusCreateFailed,
		types.TargetGroupStatusDeleteFailed,
		types.TargetGroupStatusDeleteInProgress,
	}
	for _, retryStatus := range retryStatuses {
		t.Run(fmt.Sprintf("retry on status %s", retryStatus), func(t *testing.T) {

			tgStatus := retryStatus
			tgCreateOutput := &vpclattice.CreateTargetGroupOutput{
				Arn:    &arn,
				Id:     &id,
				Name:   &name,
				Status: tgStatus,
			}

			mockTagging.EXPECT().FindResourcesByTags(ctx, gomock.Any(), gomock.Any()).Return(nil, nil)
			mockLattice.EXPECT().ListTargetGroupsAsList(ctx, gomock.Any()).Return(nil, nil) // tag index miss is confirmed in VPC Lattice
			mockLattice.EXPECT().CreateTargetGroup(ctx, gomock.Any()).Return(tgCreateOutput, nil)

			tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)
			_, err := tgManager.Upsert(ctx, &tgCreateInput)

			var requeueNeededAfter *lattice_runtime.RequeueNeededAfter
			assert.True(t, errors.As(err, &requeueNeededAfter))
		})
	}
}

func Test_Lattice_API_Errors(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := mocks.NewMockLattice(c)
	mockTagging := mocks.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	tgSpec := model.TargetGroupSpec{
		Port:     80,
		Protocol: "HTTP",
	}
	tgCreateInput := model.TargetGroup{
		ResourceMeta: core.ResourceMeta{},
		Spec:         tgSpec,
	}

	// search error
	mockTagging.EXPECT().FindResourcesByTags(ctx, gomock.Any(), gomock.Any()).Return(nil, errors.New("test"))

	tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)
	_, err := tgManager.Upsert(ctx, &tgCreateInput)

	assert.Equal(t, errors.New("test"), err)

	// create error
	mockTagging.EXPECT().FindResourcesByTags(ctx, gomock.Any(), gomock.Any()).Return(nil, nil)
	mockLattice.EXPECT().ListTargetGroupsAsList(ctx, gomock.Any()).Return(nil, nil) // tag index miss is confirmed in VPC Lattice
	mockLattice.EXPECT().CreateTargetGroup(ctx, gomock.Any()).Return(nil, errors.New("test"))

	tgManager = NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)
	_, err = tgManager.Upsert(ctx, &tgCreateInput)
	assert.NotNil(t, err)
}

// Deregister unused status targets and delete target group work perfectly fine
func Test_DeleteTG_DeRegisterTargets_DeleteTargetGroup(t *testing.T) {
	sId := "123.456.7.890"
	sPort := int32(80)
	targetStatus := types.TargetStatusUnused
	targetsList := types.TargetSummary{
		Id:     &sId,
		Port:   &sPort,
		Status: targetStatus,
	}
	targetsSuccessful := types.Target{
		Id:   &sId,
		Port: &sPort,
	}

	listTargetsOutput := []types.TargetSummary{targetsList}
	successful := []types.Target{targetsSuccessful}
	deRegisterTargetsOutput := &vpclattice.DeregisterTargetsOutput{
		Successful: successful,
	}
	deleteTargetGroupOutput := &vpclattice.DeleteTargetGroupOutput{}

	tgSpec := model.TargetGroupSpec{
		Type: "IP",
	}
	tgDeleteInput := model.TargetGroup{
		Spec: tgSpec,
		Status: &model.TargetGroupStatus{
			Name: "name",
			Arn:  "arn",
			Id:   "id",
		},
	}
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := mocks.NewMockLattice(c)
	mockLattice.EXPECT().ListTargetsAsList(ctx, gomock.Any()).Return(listTargetsOutput, nil)
	mockLattice.EXPECT().DeregisterTargets(ctx, gomock.Any()).Return(deRegisterTargetsOutput, nil)
	mockLattice.EXPECT().DeleteTargetGroup(ctx, gomock.Any()).Return(deleteTargetGroupOutput, nil)
	mockTagging := mocks.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)

	err := tgManager.Delete(ctx, &tgDeleteInput)

	assert.Nil(t, err)
}

// Delete target group that no targets register on it
func Test_DeleteTG_NoRegisteredTargets_DeleteTargetGroup(t *testing.T) {
	sId := "123.456.7.890"
	sPort := int32(80)
	targets := types.TargetSummary{
		Id:   &sId,
		Port: &sPort,
	}
	listTargetsOutput := []types.TargetSummary{targets}
	deRegisterTargetsOutput := &vpclattice.DeregisterTargetsOutput{}
	deleteTargetGroupOutput := &vpclattice.DeleteTargetGroupOutput{}

	tgSpec := model.TargetGroupSpec{
		Type: "IP",
	}
	tgDeleteInput := model.TargetGroup{
		Spec: tgSpec,
		Status: &model.TargetGroupStatus{
			Name: "name",
			Arn:  "arn",
			Id:   "id",
		},
	}
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := mocks.NewMockLattice(c)
	mockLattice.EXPECT().ListTargetsAsList(ctx, gomock.Any()).Return(listTargetsOutput, nil)
	mockLattice.EXPECT().DeregisterTargets(ctx, gomock.Any()).Return(deRegisterTargetsOutput, nil)
	mockLattice.EXPECT().DeleteTargetGroup(ctx, gomock.Any()).Return(deleteTargetGroupOutput, nil)
	mockTagging := mocks.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)

	err := tgManager.Delete(ctx, &tgDeleteInput)

	assert.Nil(t, err)
}

func Test_DeleteTG_WithExistingTG(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := mocks.NewMockLattice(c)
	mockTagging := mocks.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	tgOutput := vpclattice.GetTargetGroupOutput{
		Arn:    aws.String("existing-tg-arn"),
		Id:     aws.String("existing-tg-id"),
		Name:   aws.String("name"),
		Status: types.TargetGroupStatusActive,
		Config: &types.TargetGroupConfig{
			Port:            aws.Int32(80),
			Protocol:        types.TargetGroupProtocolHttps,
			ProtocolVersion: types.TargetGroupProtocolVersionHttp1,
		},
	}

	tgSpec := model.TargetGroupSpec{
		Port:            80,
		Protocol:        "HTTPS",
		ProtocolVersion: string(types.TargetGroupProtocolVersionHttp1),
	}
	tgDeleteInput := model.TargetGroup{
		Spec:   tgSpec,
		Status: nil,
	}
	var listTargetsOutput []types.TargetSummary

	mockTagging.EXPECT().FindResourcesByTags(ctx, gomock.Any(), gomock.Any()).Return([]string{*tgOutput.Arn}, nil)
	mockLattice.EXPECT().GetTargetGroup(ctx, gomock.Any()).Return(&tgOutput, nil)

	mockLattice.EXPECT().ListTargetsAsList(ctx, gomock.Any()).Return(listTargetsOutput, nil)

	dtgInput := &vpclattice.DeleteTargetGroupInput{TargetGroupIdentifier: tgOutput.Id}
	dtgOutput := &vpclattice.DeleteTargetGroupOutput{}
	mockLattice.EXPECT().DeleteTargetGroup(ctx, dtgInput).Return(dtgOutput, nil)

	tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)
	err := tgManager.Delete(ctx, &tgDeleteInput)

	assert.Nil(t, err)
}

func Test_DeleteTG_NothingToDelete(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := mocks.NewMockLattice(c)
	mockTagging := mocks.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	tgSpec := model.TargetGroupSpec{
		Port:            80,
		Protocol:        "HTTPS",
		ProtocolVersion: string(types.TargetGroupProtocolVersionHttp1),
	}
	tgDeleteInput := model.TargetGroup{
		Spec:   tgSpec,
		Status: nil,
	}

	mockTagging.EXPECT().FindResourcesByTags(ctx, gomock.Any(), gomock.Any()).Return(nil, nil)
	mockLattice.EXPECT().ListTargetGroupsAsList(ctx, gomock.Any()).Return(nil, nil) // tag index miss is confirmed in VPC Lattice

	tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)
	err := tgManager.Delete(ctx, &tgDeleteInput)

	assert.Nil(t, err)
}

// While deleting target group, deregister targets fails
func Test_DeleteTG_DeRegisteredTargetsFailed(t *testing.T) {
	sId := "123.456.7.890"
	sPort := int32(80)
	targets := types.TargetSummary{
		Id:   &sId,
		Port: &sPort,
	}
	listTargetsOutput := []types.TargetSummary{targets}
	deRegisterTargetsOutput := &vpclattice.DeregisterTargetsOutput{}

	tgSpec := model.TargetGroupSpec{
		Type: "IP",
	}
	tgDeleteInput := model.TargetGroup{
		Spec: tgSpec,
		Status: &model.TargetGroupStatus{
			Name: "name",
			Arn:  "arn",
			Id:   "id",
		},
	}
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := mocks.NewMockLattice(c)
	mockLattice.EXPECT().ListTargetsAsList(ctx, gomock.Any()).Return(listTargetsOutput, nil)
	mockLattice.EXPECT().DeregisterTargets(ctx, gomock.Any()).Return(deRegisterTargetsOutput, errors.New("Deregister_failed"))
	mockTagging := mocks.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)

	err := tgManager.Delete(ctx, &tgDeleteInput)
	assert.NotNil(t, err)
}

// While deleting target group, list targets fails
func Test_DeleteTG_ListTargetsFailed(t *testing.T) {
	sId := "123.456.7.890"
	sPort := int32(80)
	targets := types.TargetSummary{
		Id:   &sId,
		Port: &sPort,
	}
	listTargetsOutput := []types.TargetSummary{targets}

	tgSpec := model.TargetGroupSpec{
		Type: "IP",
	}
	tgDeleteInput := model.TargetGroup{
		Spec: tgSpec,
		Status: &model.TargetGroupStatus{
			Name: "name",
			Arn:  "arn",
			Id:   "id",
		},
	}
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := mocks.NewMockLattice(c)
	mockLattice.EXPECT().ListTargetsAsList(ctx, gomock.Any()).Return(listTargetsOutput, errors.New("Listregister_failed"))
	mockTagging := mocks.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)

	err := tgManager.Delete(ctx, &tgDeleteInput)
	assert.NotNil(t, err)
}

// While deleting target group, deregister targets unsuccessfully
func Test_DeleteTG_DeRegisterTargetsUnsuccessfully(t *testing.T) {
	sId := "123.456.7.890"
	sPort := int32(80)
	targets := types.TargetSummary{
		Id:   &sId,
		Port: &sPort,
	}
	listTargetsOutput := []types.TargetSummary{targets}
	targetsFailure := types.TargetFailure{
		FailureCode:    nil,
		FailureMessage: nil,
		Id:             &sId,
		Port:           &sPort,
	}
	unsuccessful := []types.TargetFailure{targetsFailure}
	deRegisterTargetsOutput := &vpclattice.DeregisterTargetsOutput{
		Unsuccessful: unsuccessful,
	}

	tgSpec := model.TargetGroupSpec{
		Type: "IP",
	}
	tgDeleteInput := model.TargetGroup{
		Spec: tgSpec,
		Status: &model.TargetGroupStatus{
			Name: "name",
			Arn:  "arn",
			Id:   "id",
		},
	}
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := mocks.NewMockLattice(c)
	mockLattice.EXPECT().ListTargetsAsList(ctx, gomock.Any()).Return(listTargetsOutput, nil)
	mockLattice.EXPECT().DeregisterTargets(ctx, gomock.Any()).Return(deRegisterTargetsOutput, nil)
	mockTagging := mocks.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)

	err := tgManager.Delete(ctx, &tgDeleteInput)

	assert.NotNil(t, err)
}

// Delete target group fails
func Test_DeleteTG_DeRegisterTargets_DeleteTargetGroupFailed(t *testing.T) {
	sId := "123.456.7.890"
	sPort := int32(80)
	targetsList := types.TargetSummary{
		Id:   &sId,
		Port: &sPort,
	}
	targetsSuccessful := types.Target{
		Id:   &sId,
		Port: &sPort,
	}

	listTargetsOutput := []types.TargetSummary{targetsList}
	successful := []types.Target{targetsSuccessful}
	deRegisterTargetsOutput := &vpclattice.DeregisterTargetsOutput{
		Successful: successful,
	}
	deleteTargetGroupOutput := &vpclattice.DeleteTargetGroupOutput{}

	tgSpec := model.TargetGroupSpec{
		Type: "IP",
	}
	tgDeleteInput := model.TargetGroup{
		Spec: tgSpec,
		Status: &model.TargetGroupStatus{
			Name: "name",
			Arn:  "arn",
			Id:   "id",
		},
	}
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := mocks.NewMockLattice(c)
	mockLattice.EXPECT().ListTargetsAsList(ctx, gomock.Any()).Return(listTargetsOutput, nil)
	mockLattice.EXPECT().DeregisterTargets(ctx, gomock.Any()).Return(deRegisterTargetsOutput, nil)
	mockLattice.EXPECT().DeleteTargetGroup(ctx, gomock.Any()).Return(deleteTargetGroupOutput, errors.New("DeleteTG_failed"))
	mockTagging := mocks.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)

	err := tgManager.Delete(ctx, &tgDeleteInput)

	assert.NotNil(t, err)
}

func Test_ListTG_TGsExist(t *testing.T) {
	arn := "123456789"
	id := "123456789"
	name1 := "test1"
	config.VpcID = "vpc-id"
	externalVpc := "external-vpc-id"

	config.ClusterName = "cluster-name"
	tgType := types.TargetGroupTypeIp
	tg1 := types.TargetGroupSummary{
		Arn:           &arn,
		Id:            &id,
		Name:          &name1,
		VpcIdentifier: &config.VpcID,
		Type:          tgType,
	}
	name2 := "test2"
	tg2 := types.TargetGroupSummary{
		Arn:           &arn,
		Id:            &id,
		Name:          &name2,
		VpcIdentifier: &externalVpc,
		Type:          tgType,
	}
	listTGOutput := []types.TargetGroupSummary{tg1, tg2}

	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := mocks.NewMockLattice(c)
	mockLattice.EXPECT().ListTargetGroupsAsList(ctx, gomock.Any()).Return(listTGOutput, nil)

	// assume no tags
	mockTagging := mocks.NewMockTagging(c)
	mockTagging.EXPECT().GetTagsForArns(ctx, gomock.Any()).Return(nil, nil)

	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)
	tgList, err := tgManager.List(ctx)
	expect := []tgListOutput{
		{
			tgSummary: tg1,
			tags:      nil,
		},
		{
			tgSummary: tg2,
			tags:      nil,
		},
	}

	assert.Nil(t, err)
	assert.ElementsMatch(t, tgList, expect)
}

func Test_ListTG_NoTG(t *testing.T) {
	listTGOutput := []types.TargetGroupSummary{}

	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := mocks.NewMockLattice(c)
	mockLattice.EXPECT().ListTargetGroupsAsList(ctx, gomock.Any()).Return(listTGOutput, nil)
	mockTagging := mocks.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)
	tgList, err := tgManager.List(ctx)
	expectTgList := []tgListOutput(nil)

	assert.Nil(t, err)
	assert.Equal(t, tgList, expectTgList)
}

func Test_ListTGInVpc(t *testing.T) {
	tg := types.TargetGroupSummary{
		Arn:           aws.String("arn:tg-1"),
		Id:            aws.String("tg-1"),
		Name:          aws.String("tg-1"),
		VpcIdentifier: aws.String("vpc-a"),
		Type:          types.TargetGroupTypeIp,
	}
	tags := mocks.Tags{"k": "v"}

	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := mocks.NewMockLattice(c)
	mockTagging := mocks.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)
	tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)

	// ListInVpc asks VPC Lattice for the VPC's TGs only
	mockLattice.EXPECT().ListTargetGroupsAsList(ctx, &vpclattice.ListTargetGroupsInput{
		VpcIdentifier: aws.String("vpc-a"),
	}).Return([]types.TargetGroupSummary{tg}, nil)
	mockTagging.EXPECT().GetTagsForArns(ctx, []string{"arn:tg-1"}).
		Return(map[string]mocks.Tags{"arn:tg-1": tags}, nil)

	tgList, err := tgManager.ListInVpc(ctx, "vpc-a")
	assert.Nil(t, err)
	assert.Equal(t, []tgListOutput{{tgSummary: tg, tags: tags}}, tgList)

	// List is still account-wide
	mockLattice.EXPECT().ListTargetGroupsAsList(ctx, &vpclattice.ListTargetGroupsInput{}).
		Return([]types.TargetGroupSummary{tg}, nil)
	mockTagging.EXPECT().GetTagsForArns(ctx, []string{"arn:tg-1"}).
		Return(map[string]mocks.Tags{"arn:tg-1": tags}, nil)

	tgList, err = tgManager.List(ctx)
	assert.Nil(t, err)
	assert.Equal(t, []tgListOutput{{tgSummary: tg, tags: tags}}, tgList)
}

func Test_defaultTargetGroupManager_getDefaultHealthCheckConfig(t *testing.T) {
	var (
		defaultMatcher                    types.Matcher = &types.MatcherMemberHttpCode{Value: "200"}
		defaultPath                                     = aws.String("/")
		defaultProtocol                                 = types.TargetGroupProtocolHttp
		defaultHealthCheckIntervalSeconds               = aws.Int32(30)
		defaultHealthCheckTimeoutSeconds                = aws.Int32(5)
		defaultHealthyThresholdCount                    = aws.Int32(5)
		defaultUnhealthyThresholdCount                  = aws.Int32(2)
	)

	type args struct {
		targetGroupProtocol        string
		targetGroupProtocolVersion string
	}

	tests := []struct {
		name string
		args args
		want *types.HealthCheckConfig
	}{
		{
			name: "HTTP1 default health check config",
			args: args{
				targetGroupProtocol:        string(types.TargetGroupProtocolHttp),
				targetGroupProtocolVersion: string(types.TargetGroupProtocolVersionHttp1),
			},
			want: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(true),
				HealthCheckIntervalSeconds: defaultHealthCheckIntervalSeconds,
				HealthCheckTimeoutSeconds:  defaultHealthCheckTimeoutSeconds,
				HealthyThresholdCount:      defaultHealthyThresholdCount,
				UnhealthyThresholdCount:    defaultUnhealthyThresholdCount,
				Matcher:                    defaultMatcher,
				Path:                       defaultPath,
				Port:                       nil,
				Protocol:                   defaultProtocol,
				ProtocolVersion:            types.HealthCheckProtocolVersionHttp1,
			},
		},
		{
			name: "HTTPS TargetGroup default health check config",
			args: args{
				targetGroupProtocol:        string(types.TargetGroupProtocolHttps),
				targetGroupProtocolVersion: "",
			},
			want: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(true),
				HealthCheckIntervalSeconds: defaultHealthCheckIntervalSeconds,
				HealthCheckTimeoutSeconds:  defaultHealthCheckTimeoutSeconds,
				HealthyThresholdCount:      defaultHealthyThresholdCount,
				UnhealthyThresholdCount:    defaultUnhealthyThresholdCount,
				Matcher:                    defaultMatcher,
				Path:                       defaultPath,
				Port:                       nil,
				Protocol:                   defaultProtocol,
				ProtocolVersion:            types.HealthCheckProtocolVersionHttp1,
			},
		},
		{
			name: "empty target group protocol version default health check config",
			args: args{
				targetGroupProtocol:        string(types.TargetGroupProtocolHttp),
				targetGroupProtocolVersion: "",
			},
			want: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(true),
				HealthCheckIntervalSeconds: defaultHealthCheckIntervalSeconds,
				HealthCheckTimeoutSeconds:  defaultHealthCheckTimeoutSeconds,
				HealthyThresholdCount:      defaultHealthyThresholdCount,
				UnhealthyThresholdCount:    defaultUnhealthyThresholdCount,
				Matcher:                    defaultMatcher,
				Path:                       defaultPath,
				Port:                       nil,
				Protocol:                   defaultProtocol,
				ProtocolVersion:            types.HealthCheckProtocolVersionHttp1,
			},
		},
		{
			name: "HTTP2 default health check config",
			args: args{
				targetGroupProtocol:        string(types.TargetGroupProtocolHttp),
				targetGroupProtocolVersion: string(types.TargetGroupProtocolVersionHttp2),
			},
			want: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(false),
				HealthCheckIntervalSeconds: defaultHealthCheckIntervalSeconds,
				HealthCheckTimeoutSeconds:  defaultHealthCheckTimeoutSeconds,
				HealthyThresholdCount:      defaultHealthyThresholdCount,
				UnhealthyThresholdCount:    defaultUnhealthyThresholdCount,
				Matcher:                    defaultMatcher,
				Path:                       defaultPath,
				Port:                       nil,
				Protocol:                   defaultProtocol,
				ProtocolVersion:            types.HealthCheckProtocolVersionHttp2,
			},
		},
		{
			name: "GRPC default health check config",
			args: args{
				targetGroupProtocol:        string(types.TargetGroupProtocolHttp),
				targetGroupProtocolVersion: string(types.TargetGroupProtocolVersionGrpc),
			},
			want: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(false),
				HealthCheckIntervalSeconds: defaultHealthCheckIntervalSeconds,
				HealthCheckTimeoutSeconds:  defaultHealthCheckTimeoutSeconds,
				HealthyThresholdCount:      defaultHealthyThresholdCount,
				UnhealthyThresholdCount:    defaultUnhealthyThresholdCount,
				Matcher:                    defaultMatcher,
				Path:                       defaultPath,
				Port:                       nil,
				Protocol:                   defaultProtocol,
				ProtocolVersion:            types.HealthCheckProtocolVersionHttp1,
			},
		},
		{
			name: "TCP TargetGroup default health check config",
			args: args{
				targetGroupProtocol:        string(types.TargetGroupProtocolTcp),
				targetGroupProtocolVersion: "",
			},
			want: &types.HealthCheckConfig{
				Enabled: aws.Bool(false),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := gomock.NewController(t)
			defer c.Finish()

			cloud := pkg_aws.NewDefaultCloud(nil, TestCloudConfig)

			s := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)

			if got := s.getDefaultHealthCheckConfig(tt.args.targetGroupProtocol, tt.args.targetGroupProtocolVersion); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("defaultTargetGroupManager.getDefaultHealthCheckConfig() = %v, want %v", got, tt.want)
			}
		})
	}
}

func Test_IsTargetGroupMatch(t *testing.T) {
	tests := []struct {
		name           string
		expectedResult bool
		wantErr        bool
		modelTg        *model.TargetGroup
		latticeTg      *types.TargetGroupSummary
		tags           *model.TargetGroupTagFields
	}{
		{
			name:           "port not equal",
			expectedResult: false,
			wantErr:        false,
			modelTg: &model.TargetGroup{
				Spec: model.TargetGroupSpec{
					Port: 8080,
				},
			},
			latticeTg: &types.TargetGroupSummary{Port: aws.Int32(443)},
			tags:      &model.TargetGroupTagFields{},
		},
		{
			name:           "tags not equal",
			expectedResult: false,
			wantErr:        false,
			modelTg: &model.TargetGroup{
				Spec: model.TargetGroupSpec{
					Port: 443,
				},
			},
			latticeTg: &types.TargetGroupSummary{Port: aws.Int32(443)},
			tags:      &model.TargetGroupTagFields{K8SClusterName: "foo"},
		},
		{
			name:           "tags equal",
			expectedResult: true,
			wantErr:        false,
			modelTg: &model.TargetGroup{
				Spec: model.TargetGroupSpec{
					Port:            443,
					ProtocolVersion: "HTTP1",
					TargetGroupTagFields: model.TargetGroupTagFields{
						K8SClusterName: "cluster",
					},
				},
			},
			latticeTg: &types.TargetGroupSummary{Port: aws.Int32(443)},
			tags: &model.TargetGroupTagFields{
				K8SClusterName: "cluster",
			},
		},
		{
			name:           "tags not provided",
			expectedResult: true,
			wantErr:        false,
			modelTg: &model.TargetGroup{
				Spec: model.TargetGroupSpec{
					Port:            443,
					ProtocolVersion: "HTTP1",
					TargetGroupTagFields: model.TargetGroupTagFields{
						K8SClusterName: "cluster",
					},
				},
			},
			latticeTg: &types.TargetGroupSummary{Port: aws.Int32(443)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := gomock.NewController(t)
			defer c.Finish()
			ctx := context.TODO()

			mockLattice := mocks.NewMockLattice(c)
			mockTagging := mocks.NewMockTagging(c)
			cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

			s := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)
			result, err := s.IsTargetGroupMatch(ctx, tt.modelTg, tt.latticeTg, tt.tags)
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
			assert.Equal(t, tt.expectedResult, result)
		})
	}
}

func Test_ResolveRuleTgIds(t *testing.T) {
	config.VpcID = "vpc-id"
	config.ClusterName = "cluster-name"

	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := mocks.NewMockLattice(c)
	mockTagging := mocks.NewMockTagging(c)
	mockCloud := pkg_aws.NewMockCloud(c)
	mockCloud.EXPECT().Lattice().Return(mockLattice).AnyTimes()
	mockCloud.EXPECT().Tagging().Return(mockTagging).AnyTimes()
	mockTagging.EXPECT().GetTagsForArns(ctx, gomock.Any()).Return(
		map[string]map[string]string{
			"svc-export-tg-arn": {
				model.K8SServiceNameKey:      "svc-name",
				model.K8SServiceNamespaceKey: "ns",
				model.K8SClusterNameKey:      "cluster-name",
				model.K8SSourceTypeKey:       string(model.SourceTypeSvcExport),
			},
		}, nil)
	mockLattice.EXPECT().ListTargetGroupsAsList(ctx, gomock.Any()).Return(
		[]types.TargetGroupSummary{
			{
				Arn:           aws.String("svc-export-tg-arn"),
				VpcIdentifier: aws.String("vpc-id"),
				Id:            aws.String("svc-export-tg-id"),
				Name:          aws.String("svc-export-tg-name"),
			},
		}, nil)

	stack := core.NewDefaultStack(core.StackID{Name: "foo", Namespace: "bar"})

	stackTg := &model.TargetGroup{
		ResourceMeta: core.NewResourceMeta(stack, "AWS:VPCServiceNetwork::TargetGroup", "stack-tg-id"),
		Status:       &model.TargetGroupStatus{Id: "tg-id"},
	}
	assert.NoError(t, stack.AddResource(stackTg))
	stackRule := &model.Rule{
		ResourceMeta: core.NewResourceMeta(stack, "AWS:VPCServiceNetwork::Rule", "rule-id"),
		Spec: model.RuleSpec{
			Action: model.RuleAction{
				TargetGroups: []*model.RuleTargetGroup{
					{
						SvcImportTG: &model.SvcImportTargetGroup{
							K8SClusterName:      "cluster-name",
							K8SServiceName:      "svc-name",
							K8SServiceNamespace: "ns",
							VpcId:               "vpc-id",
						},
					},
					{
						StackTargetGroupId: "stack-tg-id",
					},
					{
						StackTargetGroupId: model.InvalidBackendRefTgId,
					},
				},
			},
		},
	}
	assert.NoError(t, stack.AddResource(stackRule))

	s := NewTargetGroupManager(gwlog.FallbackLogger, mockCloud, nil)
	assert.NoError(t, s.ResolveRuleTgIds(ctx, &stackRule.Spec.Action, stack))

	assert.Equal(t, "svc-export-tg-id", stackRule.Spec.Action.TargetGroups[0].LatticeTgId)
	assert.Equal(t, "tg-id", stackRule.Spec.Action.TargetGroups[1].LatticeTgId)
	assert.Equal(t, model.InvalidBackendRefTgId, stackRule.Spec.Action.TargetGroups[2].LatticeTgId)
}

func Test_update_ServiceExportWithPolicy_Integration(t *testing.T) {
	// This test verifies that the update method correctly resolves health check configuration
	// from TargetGroupPolicy for ServiceExport target groups
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()

	config.VpcID = "vpc-id"
	config.ClusterName = "cluster-name"

	// Create a target group spec for ServiceExport
	tgSpec := model.TargetGroupSpec{
		Port:            int32(8080),
		Protocol:        "HTTP",
		ProtocolVersion: string(types.TargetGroupProtocolVersionHttp1),
		TargetGroupTagFields: model.TargetGroupTagFields{
			K8SSourceType:       model.SourceTypeSvcExport,
			K8SServiceName:      "test-service",
			K8SServiceNamespace: "test-namespace",
			K8SClusterName:      config.ClusterName,
		},
	}
	tgSpec.VpcId = config.VpcID

	targetGroup := &model.TargetGroup{
		Spec: tgSpec,
	}

	// Mock the existing target group in VPC Lattice
	existingTg := &vpclattice.GetTargetGroupOutput{
		Id:   aws.String("tg-12345"),
		Name: aws.String("test-tg"),
		Arn:  aws.String("arn:aws:vpc-lattice:us-west-2:123456789012:targetgroup/tg-12345"),
		Config: &types.TargetGroupConfig{
			HealthCheck: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(true),
				Protocol:                   types.TargetGroupProtocol("HTTP"),
				ProtocolVersion:            types.HealthCheckProtocolVersion("HTTP1"),
				Path:                       aws.String("/"),
				HealthCheckIntervalSeconds: aws.Int32(30),
				HealthCheckTimeoutSeconds:  aws.Int32(5),
				HealthyThresholdCount:      aws.Int32(5),
				UnhealthyThresholdCount:    aws.Int32(2),
				Matcher:                    &types.MatcherMemberHttpCode{Value: "200"},
			},
		},
	}

	mockLattice := mocks.NewMockLattice(c)
	mockTagging := mocks.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	mockTagging.EXPECT().UpdateTags(ctx, "arn:aws:vpc-lattice:us-west-2:123456789012:targetgroup/tg-12345", gomock.Any(), nil).Return(nil)

	// Since we don't have a real k8s k8sClient in this test, we'll test the case where
	// no k8sClient is available (which should fall back to default behavior)
	tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)

	// The update should not call UpdateTargetGroup since the health check config
	// should match the existing one (both will use defaults)
	mockLattice.EXPECT().UpdateTargetGroup(ctx, gomock.Any()).Times(0)

	status, err := tgManager.update(ctx, targetGroup, existingTg)

	assert.NoError(t, err)
	assert.Equal(t, "test-tg", status.Name)
	assert.Equal(t, "arn:aws:vpc-lattice:us-west-2:123456789012:targetgroup/tg-12345", status.Arn)
	assert.Equal(t, "tg-12345", status.Id)
}

// Test_update_ServiceExportWithPolicyResolution tests the enhanced target group manager
// policy resolution functionality for ServiceExport target groups
func Test_update_ServiceExportWithPolicyResolution(t *testing.T) {
	tests := []struct {
		name                   string
		targetGroup            *model.TargetGroup
		existingHealthCheck    *types.HealthCheckConfig
		policy                 *anv1alpha1.TargetGroupPolicy
		expectedHealthCheck    *types.HealthCheckConfig
		expectUpdate           bool
		expectPolicyResolution bool
		policyResolutionError  error
	}{
		{
			name: "ServiceExport target group with applicable policy",
			targetGroup: &model.TargetGroup{
				Spec: model.TargetGroupSpec{
					TargetGroupTagFields: model.TargetGroupTagFields{
						K8SSourceType:       model.SourceTypeSvcExport,
						K8SServiceName:      "test-service",
						K8SServiceNamespace: "test-namespace",
					},
					Protocol:        "HTTP",
					ProtocolVersion: "HTTP1",
				},
			},
			existingHealthCheck: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(true),
				Path:                       aws.String("/"),
				Protocol:                   types.TargetGroupProtocol("HTTP"),
				ProtocolVersion:            types.HealthCheckProtocolVersion("HTTP1"),
				HealthCheckIntervalSeconds: aws.Int32(30),
				HealthCheckTimeoutSeconds:  aws.Int32(5),
				HealthyThresholdCount:      aws.Int32(5),
				UnhealthyThresholdCount:    aws.Int32(2),
				Matcher:                    &types.MatcherMemberHttpCode{Value: "200"},
			},
			policy: &anv1alpha1.TargetGroupPolicy{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-policy",
					Namespace: "test-namespace",
				},
				Spec: anv1alpha1.TargetGroupPolicySpec{
					TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
						Group: corev1.GroupName,
						Kind:  "Service",
						Name:  "test-service",
					},
					HealthCheck: &anv1alpha1.HealthCheckConfig{
						Enabled:                 aws.Bool(true),
						Path:                    aws.String("/api/health"),
						IntervalSeconds:         aws.Int64(15),
						TimeoutSeconds:          aws.Int64(10),
						HealthyThresholdCount:   aws.Int64(3),
						UnhealthyThresholdCount: aws.Int64(2),
						StatusMatch:             aws.String("200-299"),
						Protocol:                (*anv1alpha1.HealthCheckProtocol)(aws.String("HTTP")),
						ProtocolVersion:         (*anv1alpha1.HealthCheckProtocolVersion)(aws.String("HTTP1")),
					},
				},
				Status: anv1alpha1.TargetGroupPolicyStatus{
					Conditions: []metav1.Condition{
						{
							Type:   string(gwv1.PolicyConditionAccepted),
							Status: metav1.ConditionTrue,
							Reason: string(gwv1.PolicyReasonAccepted),
						},
					},
				},
			},
			expectedHealthCheck: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(true),
				Path:                       aws.String("/api/health"),
				Protocol:                   types.TargetGroupProtocol("HTTP"),
				ProtocolVersion:            types.HealthCheckProtocolVersion("HTTP1"),
				HealthCheckIntervalSeconds: aws.Int32(15),
				HealthCheckTimeoutSeconds:  aws.Int32(10),
				HealthyThresholdCount:      aws.Int32(3),
				UnhealthyThresholdCount:    aws.Int32(2),
				Matcher:                    &types.MatcherMemberHttpCode{Value: "200-299"},
			},
			expectUpdate:           true,
			expectPolicyResolution: true,
		},
		{
			name: "ServiceExport target group with no applicable policy - fallback to defaults",
			targetGroup: &model.TargetGroup{
				Spec: model.TargetGroupSpec{
					TargetGroupTagFields: model.TargetGroupTagFields{
						K8SSourceType:       model.SourceTypeSvcExport,
						K8SServiceName:      "test-service",
						K8SServiceNamespace: "test-namespace",
					},
					Protocol:        "HTTP",
					ProtocolVersion: "HTTP1",
				},
			},
			existingHealthCheck: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(true),
				Path:                       aws.String("/custom"),
				Protocol:                   types.TargetGroupProtocol("HTTP"),
				ProtocolVersion:            types.HealthCheckProtocolVersion("HTTP1"),
				HealthCheckIntervalSeconds: aws.Int32(60),
				HealthCheckTimeoutSeconds:  aws.Int32(10),
				HealthyThresholdCount:      aws.Int32(3),
				UnhealthyThresholdCount:    aws.Int32(2),
				Matcher:                    &types.MatcherMemberHttpCode{Value: "200"},
			},
			policy: nil, // No policy found
			expectedHealthCheck: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(true),
				Path:                       aws.String("/"),
				Protocol:                   types.TargetGroupProtocol("HTTP"),
				ProtocolVersion:            types.HealthCheckProtocolVersion("HTTP1"),
				HealthCheckIntervalSeconds: aws.Int32(30),
				HealthCheckTimeoutSeconds:  aws.Int32(5),
				HealthyThresholdCount:      aws.Int32(5),
				UnhealthyThresholdCount:    aws.Int32(2),
				Matcher:                    &types.MatcherMemberHttpCode{Value: "200"},
			},
			expectUpdate:           true,
			expectPolicyResolution: true,
		},
		{
			name: "HTTPRoute target group should skip policy resolution",
			targetGroup: &model.TargetGroup{
				Spec: model.TargetGroupSpec{
					TargetGroupTagFields: model.TargetGroupTagFields{
						K8SSourceType:       model.SourceTypeHTTPRoute,
						K8SServiceName:      "test-service",
						K8SServiceNamespace: "test-namespace",
					},
					Protocol:        "HTTP",
					ProtocolVersion: "HTTP1",
				},
			},
			existingHealthCheck: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(true),
				Path:                       aws.String("/"),
				Protocol:                   types.TargetGroupProtocol("HTTP"),
				ProtocolVersion:            types.HealthCheckProtocolVersion("HTTP1"),
				HealthCheckIntervalSeconds: aws.Int32(30),
				HealthCheckTimeoutSeconds:  aws.Int32(5),
				HealthyThresholdCount:      aws.Int32(5),
				UnhealthyThresholdCount:    aws.Int32(2),
				Matcher:                    &types.MatcherMemberHttpCode{Value: "200"},
			},
			policy: nil, // Policy resolution should be skipped
			expectedHealthCheck: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(true),
				Path:                       aws.String("/"),
				Protocol:                   types.TargetGroupProtocol("HTTP"),
				ProtocolVersion:            types.HealthCheckProtocolVersion("HTTP1"),
				HealthCheckIntervalSeconds: aws.Int32(30),
				HealthCheckTimeoutSeconds:  aws.Int32(5),
				HealthyThresholdCount:      aws.Int32(5),
				UnhealthyThresholdCount:    aws.Int32(2),
				Matcher:                    &types.MatcherMemberHttpCode{Value: "200"},
			},
			expectUpdate:           false, // Same config, no update needed
			expectPolicyResolution: false, // Should skip policy resolution
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := gomock.NewController(t)
			defer c.Finish()
			ctx := context.Background()

			mockLattice := mocks.NewMockLattice(c)
			mockTagging := mocks.NewMockTagging(c)
			cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

			// Create scheme and add required types
			scheme := runtime.NewScheme()
			_ = anv1alpha1.Install(scheme)
			_ = corev1.AddToScheme(scheme)
			_ = gwv1alpha2.Install(scheme)

			// Create fake k8sClient with policy if provided
			clientBuilder := fake.NewClientBuilder().WithScheme(scheme)
			if tt.policy != nil {
				clientBuilder = clientBuilder.WithObjects(tt.policy)
			}
			k8sClient := clientBuilder.Build()

			// Create existing target group
			existingTg := &vpclattice.GetTargetGroupOutput{
				Arn:    aws.String("arn:aws:vpc-lattice:us-west-2:123456789012:targetgroup/tg-12345"),
				Id:     aws.String("tg-12345"),
				Name:   aws.String("test-tg"),
				Status: types.TargetGroupStatusActive,
				Config: &types.TargetGroupConfig{
					Port:            aws.Int32(80),
					Protocol:        types.TargetGroupProtocol("HTTP"),
					ProtocolVersion: types.TargetGroupProtocolVersion("HTTP1"),
					HealthCheck:     tt.existingHealthCheck,
				},
			}

			mockTagging.EXPECT().UpdateTags(ctx, "arn:aws:vpc-lattice:us-west-2:123456789012:targetgroup/tg-12345", gomock.Any(), nil).Return(nil)

			tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, k8sClient)

			if tt.expectUpdate {
				mockLattice.EXPECT().UpdateTargetGroup(ctx, gomock.Any()).Return(&vpclattice.UpdateTargetGroupOutput{}, nil)
			} else {
				mockLattice.EXPECT().UpdateTargetGroup(ctx, gomock.Any()).Times(0)
			}

			status, err := tgManager.update(ctx, tt.targetGroup, existingTg)

			assert.NoError(t, err)
			assert.Equal(t, "test-tg", status.Name)
			assert.Equal(t, "arn:aws:vpc-lattice:us-west-2:123456789012:targetgroup/tg-12345", status.Arn)
			assert.Equal(t, "tg-12345", status.Id)
		})
	}
}

// Test_update_BackwardsCompatibility tests that existing behavior is preserved
// when no policies are present or when the k8sClient is nil
func Test_update_BackwardsCompatibility(t *testing.T) {
	tests := []struct {
		name                string
		client              bool // whether to provide a k8s k8sClient
		targetGroup         *model.TargetGroup
		existingHealthCheck *types.HealthCheckConfig
		expectedHealthCheck *types.HealthCheckConfig
		expectUpdate        bool
	}{
		{
			name:   "No k8sClient provided - should use default behavior",
			client: false,
			targetGroup: &model.TargetGroup{
				Spec: model.TargetGroupSpec{
					TargetGroupTagFields: model.TargetGroupTagFields{
						K8SSourceType:       model.SourceTypeSvcExport,
						K8SServiceName:      "test-service",
						K8SServiceNamespace: "test-namespace",
					},
					Protocol:        "HTTP",
					ProtocolVersion: "HTTP1",
				},
			},
			existingHealthCheck: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(true),
				Path:                       aws.String("/custom"),
				Protocol:                   types.TargetGroupProtocol("HTTP"),
				ProtocolVersion:            types.HealthCheckProtocolVersion("HTTP1"),
				HealthCheckIntervalSeconds: aws.Int32(60),
				HealthCheckTimeoutSeconds:  aws.Int32(10),
				HealthyThresholdCount:      aws.Int32(3),
				UnhealthyThresholdCount:    aws.Int32(2),
				Matcher:                    &types.MatcherMemberHttpCode{Value: "200"},
			},
			expectedHealthCheck: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(true),
				Path:                       aws.String("/"),
				Protocol:                   types.TargetGroupProtocol("HTTP"),
				ProtocolVersion:            types.HealthCheckProtocolVersion("HTTP1"),
				HealthCheckIntervalSeconds: aws.Int32(30),
				HealthCheckTimeoutSeconds:  aws.Int32(5),
				HealthyThresholdCount:      aws.Int32(5),
				UnhealthyThresholdCount:    aws.Int32(2),
				Matcher:                    &types.MatcherMemberHttpCode{Value: "200"},
			},
			expectUpdate: true,
		},
		{
			name:   "Client provided but no policies exist - should use default behavior",
			client: true,
			targetGroup: &model.TargetGroup{
				Spec: model.TargetGroupSpec{
					TargetGroupTagFields: model.TargetGroupTagFields{
						K8SSourceType:       model.SourceTypeSvcExport,
						K8SServiceName:      "test-service",
						K8SServiceNamespace: "test-namespace",
					},
					Protocol:        "HTTP",
					ProtocolVersion: "HTTP1",
				},
			},
			existingHealthCheck: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(true),
				Path:                       aws.String("/"),
				Protocol:                   types.TargetGroupProtocol("HTTP"),
				ProtocolVersion:            types.HealthCheckProtocolVersion("HTTP1"),
				HealthCheckIntervalSeconds: aws.Int32(30),
				HealthCheckTimeoutSeconds:  aws.Int32(5),
				HealthyThresholdCount:      aws.Int32(5),
				UnhealthyThresholdCount:    aws.Int32(2),
				Matcher:                    &types.MatcherMemberHttpCode{Value: "200"},
			},
			expectedHealthCheck: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(true),
				Path:                       aws.String("/"),
				Protocol:                   types.TargetGroupProtocol("HTTP"),
				ProtocolVersion:            types.HealthCheckProtocolVersion("HTTP1"),
				HealthCheckIntervalSeconds: aws.Int32(30),
				HealthCheckTimeoutSeconds:  aws.Int32(5),
				HealthyThresholdCount:      aws.Int32(5),
				UnhealthyThresholdCount:    aws.Int32(2),
				Matcher:                    &types.MatcherMemberHttpCode{Value: "200"},
			},
			expectUpdate: false, // Same config, no update needed
		},
		{
			name:   "HTTPRoute target group with k8sClient - should skip policy resolution",
			client: true,
			targetGroup: &model.TargetGroup{
				Spec: model.TargetGroupSpec{
					TargetGroupTagFields: model.TargetGroupTagFields{
						K8SSourceType:       model.SourceTypeHTTPRoute,
						K8SServiceName:      "test-service",
						K8SServiceNamespace: "test-namespace",
					},
					Protocol:        "HTTP",
					ProtocolVersion: "HTTP1",
					HealthCheckConfig: &types.HealthCheckConfig{
						Enabled: aws.Bool(false),
						Path:    aws.String("/custom-route-health"),
					},
				},
			},
			existingHealthCheck: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(true),
				Path:                       aws.String("/"),
				Protocol:                   types.TargetGroupProtocol("HTTP"),
				ProtocolVersion:            types.HealthCheckProtocolVersion("HTTP1"),
				HealthCheckIntervalSeconds: aws.Int32(30),
				HealthCheckTimeoutSeconds:  aws.Int32(5),
				HealthyThresholdCount:      aws.Int32(5),
				UnhealthyThresholdCount:    aws.Int32(2),
				Matcher:                    &types.MatcherMemberHttpCode{Value: "200"},
			},
			expectedHealthCheck: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(false),
				Path:                       aws.String("/custom-route-health"),
				Protocol:                   types.TargetGroupProtocol("HTTP"),
				ProtocolVersion:            types.HealthCheckProtocolVersion("HTTP1"),
				HealthCheckIntervalSeconds: aws.Int32(30),
				HealthCheckTimeoutSeconds:  aws.Int32(5),
				HealthyThresholdCount:      aws.Int32(5),
				UnhealthyThresholdCount:    aws.Int32(2),
				Matcher:                    &types.MatcherMemberHttpCode{Value: "200"},
			},
			expectUpdate: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := gomock.NewController(t)
			defer c.Finish()
			ctx := context.Background()

			mockLattice := mocks.NewMockLattice(c)
			mockTagging := mocks.NewMockTagging(c)
			cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

			var k8sClient client.Client
			if tt.client {
				// Create scheme and add required types
				scheme := runtime.NewScheme()
				_ = anv1alpha1.Install(scheme)
				_ = corev1.AddToScheme(scheme)
				k8sClient = fake.NewClientBuilder().WithScheme(scheme).Build()
			}

			// Create existing target group
			existingTg := &vpclattice.GetTargetGroupOutput{
				Arn:    aws.String("arn:aws:vpc-lattice:us-west-2:123456789012:targetgroup/tg-12345"),
				Id:     aws.String("tg-12345"),
				Name:   aws.String("test-tg"),
				Status: types.TargetGroupStatusActive,
				Config: &types.TargetGroupConfig{
					Port:            aws.Int32(80),
					Protocol:        types.TargetGroupProtocol("HTTP"),
					ProtocolVersion: types.TargetGroupProtocolVersion("HTTP1"),
					HealthCheck:     tt.existingHealthCheck,
				},
			}

			mockTagging.EXPECT().UpdateTags(ctx, "arn:aws:vpc-lattice:us-west-2:123456789012:targetgroup/tg-12345", gomock.Any(), nil).Return(nil)

			tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, k8sClient)

			if tt.expectUpdate {
				mockLattice.EXPECT().UpdateTargetGroup(ctx, gomock.Any()).Return(&vpclattice.UpdateTargetGroupOutput{}, nil)
			} else {
				mockLattice.EXPECT().UpdateTargetGroup(ctx, gomock.Any()).Times(0)
			}

			status, err := tgManager.update(ctx, tt.targetGroup, existingTg)

			assert.NoError(t, err)
			assert.Equal(t, "test-tg", status.Name)
			assert.Equal(t, "arn:aws:vpc-lattice:us-west-2:123456789012:targetgroup/tg-12345", status.Arn)
			assert.Equal(t, "tg-12345", status.Id)
		})
	}
}

// Test_fillDefaultHealthCheckConfig_PolicyIntegration tests that the fillDefaultHealthCheckConfig
// method works correctly with policy-derived health check configurations
func Test_fillDefaultHealthCheckConfig_PolicyIntegration(t *testing.T) {
	tests := []struct {
		name                string
		inputConfig         *types.HealthCheckConfig
		targetGroupProtocol string
		protocolVersion     string
		expectedConfig      *types.HealthCheckConfig
	}{
		{
			name: "Policy config with some fields missing - should fill defaults",
			inputConfig: &types.HealthCheckConfig{
				Enabled: aws.Bool(true),
				Path:    aws.String("/api/health"),
				// Missing other fields - should be filled with defaults
			},
			targetGroupProtocol: "HTTP",
			protocolVersion:     "HTTP1",
			expectedConfig: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(true),
				Path:                       aws.String("/api/health"),
				Protocol:                   types.TargetGroupProtocol("HTTP"),
				ProtocolVersion:            types.HealthCheckProtocolVersion("HTTP1"),
				HealthCheckIntervalSeconds: aws.Int32(30),
				HealthCheckTimeoutSeconds:  aws.Int32(5),
				HealthyThresholdCount:      aws.Int32(5),
				UnhealthyThresholdCount:    aws.Int32(2),
				Matcher:                    &types.MatcherMemberHttpCode{Value: "200"},
			},
		},
		{
			name: "Policy config with all fields - should preserve policy values",
			inputConfig: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(false),
				Path:                       aws.String("/custom/health"),
				Protocol:                   types.TargetGroupProtocol("HTTPS"),
				ProtocolVersion:            types.HealthCheckProtocolVersion("HTTP2"),
				HealthCheckIntervalSeconds: aws.Int32(15),
				HealthCheckTimeoutSeconds:  aws.Int32(10),
				HealthyThresholdCount:      aws.Int32(3),
				UnhealthyThresholdCount:    aws.Int32(4),
				Matcher:                    &types.MatcherMemberHttpCode{Value: "200-299"},
			},
			targetGroupProtocol: "HTTP",
			protocolVersion:     "HTTP1",
			expectedConfig: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(false),
				Path:                       aws.String("/custom/health"),
				Protocol:                   types.TargetGroupProtocol("HTTPS"),
				ProtocolVersion:            types.HealthCheckProtocolVersion("HTTP2"),
				HealthCheckIntervalSeconds: aws.Int32(15),
				HealthCheckTimeoutSeconds:  aws.Int32(10),
				HealthyThresholdCount:      aws.Int32(3),
				UnhealthyThresholdCount:    aws.Int32(4),
				Matcher:                    &types.MatcherMemberHttpCode{Value: "200-299"},
			},
		},
		{
			name:        "Empty config - should fill all defaults",
			inputConfig: &types.HealthCheckConfig{
				// All fields nil
			},
			targetGroupProtocol: "HTTPS",
			protocolVersion:     "HTTP2",
			expectedConfig: &types.HealthCheckConfig{
				Enabled:                    aws.Bool(false), // HTTP2 defaults to disabled
				Path:                       aws.String("/"),
				Protocol:                   types.TargetGroupProtocol("HTTP"),
				ProtocolVersion:            types.HealthCheckProtocolVersion("HTTP2"), // Preserves HTTP2
				HealthCheckIntervalSeconds: aws.Int32(30),
				HealthCheckTimeoutSeconds:  aws.Int32(5),
				HealthyThresholdCount:      aws.Int32(5),
				UnhealthyThresholdCount:    aws.Int32(2),
				Matcher:                    &types.MatcherMemberHttpCode{Value: "200"},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := gomock.NewController(t)
			defer c.Finish()

			mockLattice := mocks.NewMockLattice(c)
			mockTagging := mocks.NewMockTagging(c)
			cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

			tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)

			// Call the method under test
			tgManager.fillDefaultHealthCheckConfig(tt.inputConfig, tt.targetGroupProtocol, tt.protocolVersion)

			// Verify the result
			assert.Equal(t, tt.expectedConfig, tt.inputConfig)
		})
	}
}

func Test_ResolveRuleTgIds_KeepsResolvedExternalTargetGroupId(t *testing.T) {
	config.VpcID = "vpc-id"
	config.ClusterName = "cluster-name"

	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()

	mockLattice := mocks.NewMockLattice(c)
	mockTagging := mocks.NewMockTagging(c)
	mockCloud := pkg_aws.NewMockCloud(c)
	mockCloud.EXPECT().Lattice().Return(mockLattice).AnyTimes()
	mockCloud.EXPECT().Tagging().Return(mockTagging).AnyTimes()

	mockLattice.EXPECT().ListTargetGroupsAsList(gomock.Any(), gomock.Any()).Times(0)
	mockTagging.EXPECT().GetTagsForArns(gomock.Any(), gomock.Any()).Times(0)
	mockLattice.EXPECT().GetTargetGroup(gomock.Any(), gomock.Any()).Times(0)
	mockLattice.EXPECT().DeregisterTargets(gomock.Any(), gomock.Any()).Times(0)
	mockLattice.EXPECT().DeleteTargetGroup(gomock.Any(), gomock.Any()).Times(0)

	stack := core.NewDefaultStack(core.StackID{Name: "foo", Namespace: "bar"})
	stackRule := &model.Rule{
		ResourceMeta: core.NewResourceMeta(stack, "AWS:VPCServiceNetwork::Rule", "rule-id"),
		Spec: model.RuleSpec{
			Action: model.RuleAction{
				TargetGroups: []*model.RuleTargetGroup{
					{
						LatticeTgId: "tg-0df85aff983932f06",
						SvcImportTG: &model.SvcImportTargetGroup{
							K8SClusterName:      "cluster-name",
							K8SServiceName:      "svc-name",
							K8SServiceNamespace: "ns",
							VpcId:               "vpc-id",
						},
						Weight: 90,
					},
				},
			},
		},
	}
	assert.NoError(t, stack.AddResource(stackRule))

	s := NewTargetGroupManager(gwlog.FallbackLogger, mockCloud, nil)
	assert.NoError(t, s.ResolveRuleTgIds(ctx, &stackRule.Spec.Action, stack))

	assert.Equal(t, "tg-0df85aff983932f06", stackRule.Spec.Action.TargetGroups[0].LatticeTgId)
	assert.Empty(t, stackRule.Spec.Action.TargetGroups[0].StackTargetGroupId)
}

func Test_GetTG(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := mocks.NewMockLattice(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mocks.NewMockTagging(c), TestCloudConfig)
	tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)

	mockLattice.EXPECT().GetTargetGroup(ctx, &vpclattice.GetTargetGroupInput{TargetGroupIdentifier: aws.String("arn-1")}).
		Return(&vpclattice.GetTargetGroupOutput{
			Arn:         aws.String("arn-1"),
			Id:          aws.String("tg-1"),
			Name:        aws.String("tg-name"),
			Type:        types.TargetGroupTypeIp,
			Status:      types.TargetGroupStatusActive,
			ServiceArns: []string{"svc-arn"},
			Config: &types.TargetGroupConfig{
				Port:          aws.Int32(80),
				Protocol:      types.TargetGroupProtocolHttp,
				IpAddressType: types.IpAddressTypeIpv4,
				VpcIdentifier: aws.String("vpc-1"),
			},
		}, nil)
	got, err := tgManager.Get(ctx, "arn-1")
	assert.Nil(t, err)
	assert.Equal(t, &types.TargetGroupSummary{
		Arn:           aws.String("arn-1"),
		Id:            aws.String("tg-1"),
		Name:          aws.String("tg-name"),
		Type:          types.TargetGroupTypeIp,
		Status:        types.TargetGroupStatusActive,
		ServiceArns:   []string{"svc-arn"},
		Port:          aws.Int32(80),
		Protocol:      types.TargetGroupProtocolHttp,
		IpAddressType: types.IpAddressTypeIpv4,
		VpcIdentifier: aws.String("vpc-1"),
	}, got)

	// a target group that no longer exists is not an error
	mockLattice.EXPECT().GetTargetGroup(ctx, gomock.Any()).
		Return(nil, &types.ResourceNotFoundException{Message: aws.String("gone")})
	got, err = tgManager.Get(ctx, "arn-2")
	assert.Nil(t, err)
	assert.Nil(t, got)

	mockLattice.EXPECT().GetTargetGroup(ctx, gomock.Any()).Return(nil, errors.New("throttled"))
	_, err = tgManager.Get(ctx, "arn-3")
	assert.ErrorContains(t, err, "throttled")
}

// Deleting a target group drops its make-before-break holds.
func Test_DeleteTG_DropsMakeBeforeBreakHolds(t *testing.T) {
	sId := "10.0.0.1"
	sPort := int32(80)
	listTargetsOutput := []types.TargetSummary{{Id: &sId, Port: &sPort, Status: types.TargetStatusHealthy}}
	successful := []types.Target{{Id: &sId, Port: &sPort}}

	key := holdKey{tgId: "id", ip: sId, port: 80}
	defaultTargetHolds.start(key, defaultTargetHolds.now())

	tgDeleteInput := model.TargetGroup{
		Spec:   model.TargetGroupSpec{Type: "IP"},
		Status: &model.TargetGroupStatus{Name: "name", Arn: "arn", Id: "id"},
	}
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockLattice := mocks.NewMockLattice(c)
	mockLattice.EXPECT().ListTargetsAsList(ctx, gomock.Any()).Return(listTargetsOutput, nil)
	mockLattice.EXPECT().DeregisterTargets(ctx, gomock.Any()).Return(&vpclattice.DeregisterTargetsOutput{Successful: successful}, nil)
	mockLattice.EXPECT().DeleteTargetGroup(ctx, gomock.Any()).Return(&vpclattice.DeleteTargetGroupOutput{}, nil)
	mockTagging := mocks.NewMockTagging(c)
	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

	assert.NoError(t, NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil).Delete(ctx, &tgDeleteInput))

	defaultTargetHolds.mu.Lock()
	_, held := defaultTargetHolds.since[key]
	defaultTargetHolds.mu.Unlock()
	assert.False(t, held)
}
