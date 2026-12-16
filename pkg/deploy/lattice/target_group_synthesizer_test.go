package lattice

import (
	"context"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/vpclattice"
	"github.com/aws/aws-sdk-go-v2/service/vpclattice/types"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apitypes "k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	mock_client "github.com/aws/aws-application-networking-k8s/mocks/controller-runtime/client"
	pkg_aws "github.com/aws/aws-application-networking-k8s/pkg/aws"
	mocks "github.com/aws/aws-application-networking-k8s/pkg/aws/services"
	"github.com/aws/aws-application-networking-k8s/pkg/config"
	"github.com/aws/aws-application-networking-k8s/pkg/gateway"
	"github.com/aws/aws-application-networking-k8s/pkg/model/core"
	"github.com/aws/aws-application-networking-k8s/pkg/utils/gwlog"

	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"

	model "github.com/aws/aws-application-networking-k8s/pkg/model/lattice"
)

func Test_Synthesize(t *testing.T) {
	// all synthesize does is delegate to the manager
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockTGManager := NewMockTargetGroupManager(c)

	stack := core.NewDefaultStack(core.StackID{Name: "foo", Namespace: "bar"})
	tgToDelete := &model.TargetGroup{
		ResourceMeta: core.NewResourceMeta(stack, "AWS:VPCServiceNetwork::TargetGroup", "tg-delete"),
		IsDeleted:    true,
	}
	tgToCreate := &model.TargetGroup{
		ResourceMeta: core.NewResourceMeta(stack, "AWS:VPCServiceNetwork::TargetGroup", "tg-create"),
		IsDeleted:    false,
	}
	assert.NoError(t, stack.AddResource(tgToDelete))
	assert.NoError(t, stack.AddResource(tgToCreate))

	mockTGManager.EXPECT().Delete(ctx, tgToDelete).Return(nil)
	mockTGManager.EXPECT().Upsert(ctx, tgToCreate).Return(model.TargetGroupStatus{Name: "create-name"}, nil)

	synthesizer := NewTargetGroupSynthesizer(gwlog.FallbackLogger, nil, nil, mockTGManager, nil, nil, stack)

	err := synthesizer.Synthesize(ctx)
	assert.Nil(t, err)
	assert.Equal(t, "create-name", tgToCreate.Status.Name)
}

func copyTgOutput(src tgListOutput) tgListOutput {
	srcSummary := src.tgSummary
	cp := tgListOutput{
		tgSummary: types.TargetGroupSummary{
			Arn:           aws.String(aws.ToString(srcSummary.Arn)),
			Id:            aws.String(aws.ToString(srcSummary.Id)),
			Name:          aws.String(aws.ToString(srcSummary.Name)),
			Type:          srcSummary.Type,
			CreatedAt:     aws.Time(aws.ToTime(srcSummary.CreatedAt)),
			IpAddressType: srcSummary.IpAddressType,
			Port:          aws.Int32(aws.ToInt32(srcSummary.Port)),
			Protocol:      srcSummary.Protocol,
			VpcIdentifier: aws.String(aws.ToString(srcSummary.VpcIdentifier)),
		},
	}

	srctags := src.tags
	if srctags != nil {
		cp.tags = make(map[string]string)
		for k, v := range srctags {
			cp.tags[k] = v
		}
	}

	return cp
}

// we have a list of target groups with varying properties
// TGs that are not managed by the controller
//   - tag fetch was unsuccessful (tags nil)
//   - vpc id does not match
//   - cluster name does not match
//   - parent ref type is invalid
//   - K8SServiceName missing
//   - K8SServiceNamespace missing
//   - parent ref type is a route, but K8SRouteName missing
//   - parent ref type is a route, but K8SRouteNamespace missing
func Test_SynthesizeUnusedDeleteIgnoreNotManagedByController(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockTGManager := NewMockTargetGroupManager(c)

	config.VpcID = "vpc-id"
	config.ClusterName = "cluster-name"

	var nonManagedTgs []tgListOutput

	tgTagFetchUnsuccessful := tgListOutput{
		tgSummary: types.TargetGroupSummary{
			Arn:  aws.String("tg-arn"),
			Id:   aws.String("tg-id"),
			Name: aws.String("tg-name"),
			Type: types.TargetGroupTypeIp,
		},
		tags: nil,
	}
	nonManagedTgs = append(nonManagedTgs, tgTagFetchUnsuccessful)

	tgWrongVpc := copyTgOutput(tgTagFetchUnsuccessful)
	tgWrongVpc.tags = make(map[string]string)
	tgWrongVpc.tgSummary.VpcIdentifier = aws.String("another-vpc")
	nonManagedTgs = append(nonManagedTgs, tgWrongVpc)

	tgWrongCluster := copyTgOutput(tgWrongVpc)
	tgWrongCluster.tgSummary.VpcIdentifier = aws.String("vpc-id")
	tgWrongCluster.tags[model.K8SClusterNameKey] = "another-cluster"
	nonManagedTgs = append(nonManagedTgs, tgWrongCluster)

	tgInvalidParentRef := copyTgOutput(tgWrongCluster)
	tgInvalidParentRef.tags[model.K8SClusterNameKey] = "cluster-name"
	tgInvalidParentRef.tags[model.K8SSourceTypeKey] = string(model.SourceTypeInvalid)
	nonManagedTgs = append(nonManagedTgs, tgInvalidParentRef)

	tgMissingK8SServiceName := copyTgOutput(tgInvalidParentRef)
	tgMissingK8SServiceName.tags[model.K8SSourceTypeKey] = string(model.SourceTypeSvcExport)
	nonManagedTgs = append(nonManagedTgs, tgMissingK8SServiceName)

	tgMissingK8SServiceNamespace := copyTgOutput(tgMissingK8SServiceName)
	tgMissingK8SServiceNamespace.tags[model.K8SServiceNameKey] = "my-service"
	nonManagedTgs = append(nonManagedTgs, tgMissingK8SServiceNamespace)

	tgMissingRouteName := copyTgOutput(tgMissingK8SServiceNamespace)
	tgMissingRouteName.tags[model.K8SSourceTypeKey] = string(model.SourceTypeHTTPRoute)
	tgMissingRouteName.tags[model.K8SServiceNamespaceKey] = "ns-1"
	nonManagedTgs = append(nonManagedTgs, tgMissingRouteName)

	tgMissingRouteNamespace := copyTgOutput(tgMissingRouteName)
	tgMissingRouteNamespace.tags[model.K8SRouteNameKey] = "route-name"
	nonManagedTgs = append(nonManagedTgs, tgMissingRouteNamespace)

	mockTGManager.EXPECT().ListInVpc(ctx, config.VpcID).Return(nonManagedTgs, nil)
	synthesizer := NewTargetGroupSynthesizer(gwlog.FallbackLogger, nil, nil, mockTGManager, nil, nil, nil)
	_, err := synthesizer.SynthesizeUnusedDelete(ctx)
	assert.Nil(t, err)
}

func getBaseTg() tgListOutput {
	baseTg := tgListOutput{
		tgSummary: types.TargetGroupSummary{
			Arn:           aws.String("tg-arn"),
			Id:            aws.String("tg-id"),
			Name:          aws.String("tg-name"),
			CreatedAt:     aws.Time(time.Now()),
			VpcIdentifier: aws.String("vpc-id"),
			Port:          aws.Int32(80),
			Protocol:      types.TargetGroupProtocolHttp,
			IpAddressType: types.IpAddressTypeIpv4,
		},
		tags: make(map[string]string),
	}
	baseTg.tags[model.K8SClusterNameKey] = "cluster-name"
	baseTg.tags[model.K8SServiceNameKey] = "svc"
	baseTg.tags[model.K8SServiceNamespaceKey] = "ns"
	baseTg.tags[model.K8SProtocolVersionKey] = "HTTP"
	return baseTg
}

// Do not delete cases
// TG has service arns
// TG is service export
//   - port, protocol, protocolVersion, ipaddressType, all match
//
// TG is route
//   - TG matches a current TG for the route
func Test_DoNotDeleteCases(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockTGManager := NewMockTargetGroupManager(c)
	mockClient := mock_client.NewMockClient(c)
	mockSvcExportTgBuilder := gateway.NewMockSvcExportTargetGroupModelBuilder(c)
	mockSvcBuilder := gateway.NewMockLatticeServiceBuilder(c)

	config.VpcID = "vpc-id"
	config.ClusterName = "cluster-name"

	baseTg := getBaseTg()

	var noDeleteTgs []tgListOutput

	tgWithSvcArns := copyTgOutput(baseTg)
	tgWithSvcArns.tgSummary.Arn = aws.String("tg-with-svcs-arn") // useful for reading logs
	tgWithSvcArns.tgSummary.ServiceArns = []string{"svc-arn"}
	noDeleteTgs = append(noDeleteTgs, tgWithSvcArns)

	tgSvcExportUpToDate := copyTgOutput(baseTg)
	tgSvcExportUpToDate.tgSummary.Arn = aws.String("tg-svc-export-arn")
	tgSvcExportUpToDate.tags[model.K8SSourceTypeKey] = string(model.SourceTypeSvcExport)
	tgSvcExportUpToDate.tags[model.K8SProtocolVersionKey] = "HTTP1"
	noDeleteTgs = append(noDeleteTgs, tgSvcExportUpToDate)

	tgSvcUpToDate := copyTgOutput(baseTg)
	tgSvcUpToDate.tgSummary.Arn = aws.String("tg-svc-arn")
	tgSvcUpToDate.tags[model.K8SSourceTypeKey] = string(model.SourceTypeHTTPRoute)
	tgSvcUpToDate.tags[model.K8SRouteNameKey] = "route"
	tgSvcUpToDate.tags[model.K8SRouteNamespaceKey] = "route-ns"
	tgSvcUpToDate.tags[model.K8SProtocolVersionKey] = "HTTP1"
	noDeleteTgs = append(noDeleteTgs, tgSvcUpToDate)

	mockTGManager.EXPECT().ListInVpc(ctx, config.VpcID).Return(noDeleteTgs, nil)

	mockClient.EXPECT().Get(ctx, gomock.Any(), gomock.Any()).DoAndReturn(
		func(ctx context.Context, name apitypes.NamespacedName, routeOrSvcExport client.Object, _ ...interface{}) error {
			routeOrSvcExport.SetName("ignored-name")
			routeOrSvcExport.SetNamespace("ignored-ns")
			return nil
		},
	).AnyTimes()

	baseModelTg := model.TargetGroup{
		Spec: model.TargetGroupSpec{
			VpcId:           "vpc-id",
			Type:            "IP",
			Port:            80,
			Protocol:        "HTTP",
			ProtocolVersion: "HTTP1",
			IpAddressType:   "IPV4",
			TargetGroupTagFields: model.TargetGroupTagFields{
				K8SClusterName:      "cluster-name",
				K8SServiceName:      "svc",
				K8SServiceNamespace: "ns",
			},
		},
	}
	svcExportModelTg := baseModelTg
	svcExportModelTg.Spec.K8SSourceType = model.SourceTypeSvcExport

	mockSvcExportTgBuilder.EXPECT().BuildTargetGroup(ctx, gomock.Any()).Return(&svcExportModelTg, nil)

	stack := core.NewDefaultStack(core.StackID{Name: "foo", Namespace: "bar"})
	svcModelTg := baseModelTg
	svcModelTg.ResourceMeta = core.NewResourceMeta(stack, "AWS:VPCServiceNetwork::TargetGroup", "tg-id")
	svcModelTg.Spec.K8SSourceType = model.SourceTypeHTTPRoute
	svcModelTg.Spec.K8SRouteName = "route"
	svcModelTg.Spec.K8SRouteNamespace = "route-ns"
	stack.AddResource(&svcModelTg)

	mockTGManager.EXPECT().IsTargetGroupMatch(ctx, gomock.Any(), gomock.Any(), gomock.Any()).Return(true, nil)

	mockSvcBuilder.EXPECT().Build(ctx, gomock.Any()).Return(stack, nil)

	synthesizer := NewTargetGroupSynthesizer(
		gwlog.FallbackLogger, nil, mockClient, mockTGManager, mockSvcExportTgBuilder, mockSvcBuilder, stack)

	_, err := synthesizer.SynthesizeUnusedDelete(ctx)
	assert.Nil(t, err)
}

func Test_DeleteServiceExport_DeleteCases(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockTGManager := NewMockTargetGroupManager(c)
	mockClient := mock_client.NewMockClient(c)
	mockSvcExportTgBuilder := gateway.NewMockSvcExportTargetGroupModelBuilder(c)

	config.VpcID = "vpc-id"
	config.ClusterName = "cluster-name"

	baseTg := getBaseTg()

	var deleteTgs []tgListOutput
	tgSvcExport := copyTgOutput(baseTg)
	tgSvcExport.tgSummary.Arn = aws.String("tg-svc-export-arn")
	tgSvcExport.tags[model.K8SSourceTypeKey] = string(model.SourceTypeSvcExport)
	tgSvcExport.tags[model.K8SProtocolVersionKey] = "HTTP1"
	deleteTgs = append(deleteTgs, tgSvcExport)

	t.Run("Service Export does not exist", func(t *testing.T) {
		mockTGManager.EXPECT().ListInVpc(ctx, config.VpcID).Return(deleteTgs, nil)

		// the important bit below - svc export get returns does-not-exist
		mockClient.EXPECT().Get(ctx, gomock.Any(), gomock.Any()).Return(
			&apierrors.StatusError{
				ErrStatus: metav1.Status{
					Code:   http.StatusNotFound,
					Reason: metav1.StatusReasonNotFound,
				},
			}).Times(2) // scan, then re-check under the lock
		// GC re-reads the candidate under the lock and checks it again before deleting
		mockTGManager.EXPECT().Get(ctx, "tg-svc-export-arn").Return(&deleteTgs[0].tgSummary, nil)
		mockTGManager.EXPECT().Delete(ctx, gomock.Any()).Return(nil)

		synthesizer := NewTargetGroupSynthesizer(
			gwlog.FallbackLogger, nil, mockClient, mockTGManager, mockSvcExportTgBuilder, nil, nil)

		_, err := synthesizer.SynthesizeUnusedDelete(ctx)
		assert.Nil(t, err)
	})

	t.Run("Service Export deleted", func(t *testing.T) {
		mockTGManager.EXPECT().ListInVpc(ctx, config.VpcID).Return(deleteTgs, nil)

		// the important bit below - svc export get returns deleted
		mockClient.EXPECT().Get(ctx, gomock.Any(), gomock.Any()).DoAndReturn(
			func(ctx context.Context, name apitypes.NamespacedName, svcExport client.Object, _ ...interface{}) error {
				now := metav1.Now()
				svcExport.SetName("svc")
				svcExport.SetNamespace("ns")
				svcExport.SetDeletionTimestamp(&now)
				return nil
			},
		).Times(2) // scan, then re-check under the lock
		// GC re-reads the candidate under the lock and checks it again before deleting
		mockTGManager.EXPECT().Get(ctx, "tg-svc-export-arn").Return(&deleteTgs[0].tgSummary, nil)
		mockTGManager.EXPECT().Delete(ctx, gomock.Any()).Return(nil)

		synthesizer := NewTargetGroupSynthesizer(
			gwlog.FallbackLogger, nil, mockClient, mockTGManager, mockSvcExportTgBuilder, nil, nil)

		_, err := synthesizer.SynthesizeUnusedDelete(ctx)
		assert.Nil(t, err)
	})

	t.Run("Service Export model differs", func(t *testing.T) {
		modelTg := model.TargetGroup{
			Spec: model.TargetGroupSpec{
				VpcId:           "vpc-id",
				Type:            "IP",
				Port:            8080, // <-- important bit, port has changed
				Protocol:        "HTTP",
				ProtocolVersion: "HTTP1",
				IpAddressType:   "IPV4",
				TargetGroupTagFields: model.TargetGroupTagFields{
					K8SClusterName:      "cluster-name",
					K8SServiceName:      "svc",
					K8SServiceNamespace: "ns",
					K8SSourceType:       model.SourceTypeSvcExport,
				},
			},
		}

		mockClient.EXPECT().Get(ctx, gomock.Any(), gomock.Any()).DoAndReturn(
			func(ctx context.Context, name apitypes.NamespacedName, svcExport client.Object, _ ...interface{}) error {
				svcExport.SetName("svc")
				svcExport.SetNamespace("ns")
				return nil
			},
		).Times(2) // scan, then re-check under the lock

		mockSvcExportTgBuilder.EXPECT().BuildTargetGroup(ctx, gomock.Any()).Return(&modelTg, nil).Times(2)
		// GC re-reads the candidate under the lock and checks it again before deleting
		mockTGManager.EXPECT().Get(ctx, "tg-svc-export-arn").Return(&deleteTgs[0].tgSummary, nil)

		mockTGManager.EXPECT().ListInVpc(ctx, config.VpcID).Return(deleteTgs, nil)
		mockTGManager.EXPECT().Delete(ctx, gomock.Any()).Return(nil)

		synthesizer := NewTargetGroupSynthesizer(
			gwlog.FallbackLogger, nil, mockClient, mockTGManager, mockSvcExportTgBuilder, nil, nil)

		_, err := synthesizer.SynthesizeUnusedDelete(ctx)
		assert.Nil(t, err)
	})
}

func Test_DeleteRoute_DeleteCases(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()
	mockTGManager := NewMockTargetGroupManager(c)
	mockClient := mock_client.NewMockClient(c)
	mockSvcBuilder := gateway.NewMockLatticeServiceBuilder(c)

	config.VpcID = "vpc-id"
	config.ClusterName = "cluster-name"

	baseTg := getBaseTg()

	var deleteTgs []tgListOutput
	tgSvc := copyTgOutput(baseTg)
	tgSvc.tgSummary.Arn = aws.String("tg-svc-arn")
	tgSvc.tags[model.K8SSourceTypeKey] = string(model.SourceTypeHTTPRoute)
	tgSvc.tags[model.K8SRouteNameKey] = "route"
	tgSvc.tags[model.K8SRouteNamespaceKey] = "route-ns"
	tgSvc.tags[model.K8SProtocolVersionKey] = "HTTP1"
	deleteTgs = append(deleteTgs, tgSvc)

	t.Run("Route does not exist", func(t *testing.T) {
		mockTGManager.EXPECT().ListInVpc(ctx, config.VpcID).Return(deleteTgs, nil)

		// the important bit below - svc export get returns does-not-exist
		mockClient.EXPECT().Get(ctx, gomock.Any(), gomock.Any()).Return(
			&apierrors.StatusError{
				ErrStatus: metav1.Status{
					Code:   http.StatusNotFound,
					Reason: metav1.StatusReasonNotFound,
				},
			}).Times(2) // scan, then re-check under the lock
		// GC re-reads the candidate under the lock and checks it again before deleting
		mockTGManager.EXPECT().Get(ctx, "tg-svc-arn").Return(&deleteTgs[0].tgSummary, nil)
		mockTGManager.EXPECT().Delete(ctx, gomock.Any()).Return(nil)

		synthesizer := NewTargetGroupSynthesizer(
			gwlog.FallbackLogger, nil, mockClient, mockTGManager, nil, mockSvcBuilder, nil)

		_, err := synthesizer.SynthesizeUnusedDelete(ctx)
		assert.Nil(t, err)
	})

	t.Run("Route deleted", func(t *testing.T) {
		mockTGManager.EXPECT().ListInVpc(ctx, config.VpcID).Return(deleteTgs, nil)

		// the important bit below - svc export get returns deleted
		mockClient.EXPECT().Get(ctx, gomock.Any(), gomock.Any()).DoAndReturn(
			func(ctx context.Context, name apitypes.NamespacedName, route client.Object, _ ...interface{}) error {
				now := metav1.Now()
				route.SetName("route-name")
				route.SetNamespace("route-ns")
				route.SetDeletionTimestamp(&now)
				return nil
			},
		).Times(2) // scan, then re-check under the lock
		// GC re-reads the candidate under the lock and checks it again before deleting
		mockTGManager.EXPECT().Get(ctx, "tg-svc-arn").Return(&deleteTgs[0].tgSummary, nil)
		mockTGManager.EXPECT().Delete(ctx, gomock.Any()).Return(nil)

		synthesizer := NewTargetGroupSynthesizer(
			gwlog.FallbackLogger, nil, mockClient, mockTGManager, nil, mockSvcBuilder, nil)

		_, err := synthesizer.SynthesizeUnusedDelete(ctx)
		assert.Nil(t, err)
	})

	t.Run("Route model differs", func(t *testing.T) {
		// current logic requires we return at least one tg
		// but match logic is deferred to tgManager.IsTargetGroupMatch
		svcModelTg := model.TargetGroup{
			Spec: model.TargetGroupSpec{
				VpcId:           "vpc-id",
				Type:            "IP",
				Port:            8080,
				Protocol:        "HTTP",
				ProtocolVersion: "HTTP1",
				IpAddressType:   "IPV4",
				TargetGroupTagFields: model.TargetGroupTagFields{
					K8SClusterName:      "cluster-name",
					K8SServiceName:      "svc",
					K8SServiceNamespace: "ns",
					K8SRouteName:        "route-name",
					K8SRouteNamespace:   "route-ns",
					K8SSourceType:       model.SourceTypeSvcExport,
				},
			},
		}

		stack := core.NewDefaultStack(core.StackID{Name: "foo", Namespace: "bar"})
		svcModelTg.ResourceMeta = core.NewResourceMeta(stack, "AWS:VPCServiceNetwork::TargetGroup", "tg-id")
		stack.AddResource(&svcModelTg)

		mockSvcBuilder.EXPECT().Build(ctx, gomock.Any()).Return(stack, nil).Times(2)

		mockClient.EXPECT().Get(ctx, gomock.Any(), gomock.Any()).DoAndReturn(
			func(ctx context.Context, name apitypes.NamespacedName, svcOrSvcExport client.Object, _ ...interface{}) error {
				svcOrSvcExport.SetName("svc")
				svcOrSvcExport.SetNamespace("ns")
				return nil
			},
		).Times(2) // scan, then re-check under the lock

		mockTGManager.EXPECT().ListInVpc(ctx, config.VpcID).Return(deleteTgs, nil)
		// important bit below, return false for match
		// this is actually what decides if the tgs are a match or not
		mockTGManager.EXPECT().IsTargetGroupMatch(ctx, gomock.Any(), gomock.Any(), gomock.Any()).
			Return(false, nil).Times(2)
		// GC re-reads the candidate under the lock and checks it again before deleting
		mockTGManager.EXPECT().Get(ctx, "tg-svc-arn").Return(&deleteTgs[0].tgSummary, nil)
		mockTGManager.EXPECT().Delete(ctx, gomock.Any()).Return(nil)

		synthesizer := NewTargetGroupSynthesizer(
			gwlog.FallbackLogger, nil, mockClient, mockTGManager, nil, mockSvcBuilder, nil)

		_, err := synthesizer.SynthesizeUnusedDelete(ctx)
		assert.Nil(t, err)
	})
}

// TODO: Error cases should not delete

func Test_SynthesizeCreate_WithServiceExportTargetGroup(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()

	// Create a mock target group manager
	mockTGManager := NewMockTargetGroupManager(c)

	// Create a stack with a ServiceExport target group
	stack := core.NewDefaultStack(core.StackID{Name: "test", Namespace: "default"})
	tgSpec := model.TargetGroupSpec{
		Protocol:          "HTTP",
		ProtocolVersion:   "HTTP1",
		Port:              80,
		VpcId:             "vpc-123",
		Type:              model.TargetGroupTypeIP,
		IpAddressType:     "IPV4",
		HealthCheckConfig: nil,
		TargetGroupTagFields: model.TargetGroupTagFields{
			K8SSourceType:       model.SourceTypeSvcExport,
			K8SServiceName:      "test-service",
			K8SServiceNamespace: "default",
			K8SClusterName:      "test-cluster",
		},
	}

	tg, err := model.NewTargetGroup(stack, tgSpec)
	assert.NoError(t, err)
	tg.IsDeleted = false

	// Mock the target group manager to expect the Upsert call
	mockTGManager.EXPECT().Upsert(ctx, gomock.Any()).Return(
		model.TargetGroupStatus{Name: "test-tg", Arn: "arn:test", Id: "tg-123"}, nil)

	// Create the synthesizer with nil k8sClient to test graceful handling when no k8sClient is available
	synthesizer := NewTargetGroupSynthesizer(
		gwlog.FallbackLogger, nil, nil, mockTGManager, nil, nil, stack)

	// Execute SynthesizeCreate - should not fail even when k8sClient is nil
	err = synthesizer.SynthesizeCreate(ctx)
	assert.NoError(t, err)
}

func Test_SynthesizeCreate_WithNonServiceExportTargetGroup(t *testing.T) {
	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()

	// Create a mock target group manager
	mockTGManager := NewMockTargetGroupManager(c)

	// Create a stack with a non-ServiceExport target group (HTTPRoute)
	stack := core.NewDefaultStack(core.StackID{Name: "test", Namespace: "default"})
	tgSpec := model.TargetGroupSpec{
		Protocol:          "HTTP",
		ProtocolVersion:   "HTTP1",
		Port:              80,
		VpcId:             "vpc-123",
		Type:              model.TargetGroupTypeIP,
		IpAddressType:     "IPV4",
		HealthCheckConfig: nil,
		TargetGroupTagFields: model.TargetGroupTagFields{
			K8SSourceType:       model.SourceTypeHTTPRoute, // Not ServiceExport
			K8SServiceName:      "test-service",
			K8SServiceNamespace: "default",
			K8SRouteName:        "test-route",
			K8SRouteNamespace:   "default",
			K8SClusterName:      "test-cluster",
		},
	}

	tg, err := model.NewTargetGroup(stack, tgSpec)
	assert.NoError(t, err)
	tg.IsDeleted = false

	// Mock the target group manager - should not attempt policy resolution for non-ServiceExport target groups
	mockTGManager.EXPECT().Upsert(ctx, gomock.Any()).Return(
		model.TargetGroupStatus{Name: "test-tg", Arn: "arn:test", Id: "tg-123"}, nil)

	// Create the synthesizer
	synthesizer := NewTargetGroupSynthesizer(
		gwlog.FallbackLogger, nil, nil, mockTGManager, nil, nil, stack)

	// Execute SynthesizeCreate - should work normally for non-ServiceExport target groups
	err = synthesizer.SynthesizeCreate(ctx)
	assert.NoError(t, err)
}

func Test_SynthesizeUnusedDelete_ExternalTgRouteRebuild(t *testing.T) {
	ctx := context.TODO()

	config.VpcID = "vpc-id"
	config.ClusterName = "cluster-name"

	orphanTg := copyTgOutput(getBaseTg())
	orphanTg.tgSummary.Arn = aws.String("tg-orphan-arn")
	orphanTg.tags[model.K8SSourceTypeKey] = string(model.SourceTypeHTTPRoute)
	orphanTg.tags[model.K8SRouteNameKey] = "route"
	orphanTg.tags[model.K8SRouteNamespaceKey] = "route-ns"
	orphanTg.tags[model.K8SProtocolVersionKey] = "HTTP1"

	t.Run("route rebuild succeeds and target group no longer matches, orphan deleted", func(t *testing.T) {
		c := gomock.NewController(t)
		defer c.Finish()
		mockTGManager := NewMockTargetGroupManager(c)
		mockClient := mock_client.NewMockClient(c)
		mockSvcBuilder := gateway.NewMockLatticeServiceBuilder(c)

		mockTGManager.EXPECT().ListInVpc(ctx, config.VpcID).Return([]tgListOutput{orphanTg}, nil)
		mockClient.EXPECT().Get(ctx, gomock.Any(), gomock.Any()).DoAndReturn(
			func(ctx context.Context, name apitypes.NamespacedName, route client.Object, _ ...interface{}) error {
				route.SetName("route")
				route.SetNamespace("route-ns")
				return nil
			},
		).Times(2) // scan, then re-check under the lock
		emptyStack := core.NewDefaultStack(core.StackID{Name: "route", Namespace: "route-ns"})
		nonMatchingTg := model.TargetGroup{
			ResourceMeta: core.NewResourceMeta(emptyStack, "AWS:VPCServiceNetwork::TargetGroup", "tg-other"),
		}
		emptyStack.AddResource(&nonMatchingTg)
		mockSvcBuilder.EXPECT().Build(ctx, gomock.Any()).Return(emptyStack, nil).Times(2)
		mockTGManager.EXPECT().IsTargetGroupMatch(ctx, gomock.Any(), gomock.Any(), gomock.Any()).
			Return(false, nil).Times(2)
		// GC re-reads the candidate under the lock and checks it again before deleting
		mockTGManager.EXPECT().Get(ctx, "tg-orphan-arn").Return(&orphanTg.tgSummary, nil)
		mockTGManager.EXPECT().Delete(ctx, gomock.Any()).Return(nil)

		synthesizer := NewTargetGroupSynthesizer(
			gwlog.FallbackLogger, nil, mockClient, mockTGManager, nil, mockSvcBuilder, nil)
		_, err := synthesizer.SynthesizeUnusedDelete(ctx)
		assert.Nil(t, err)
	})

	t.Run("route rebuild errors, orphan kept", func(t *testing.T) {
		c := gomock.NewController(t)
		defer c.Finish()
		mockTGManager := NewMockTargetGroupManager(c)
		mockClient := mock_client.NewMockClient(c)
		mockSvcBuilder := gateway.NewMockLatticeServiceBuilder(c)

		mockTGManager.EXPECT().ListInVpc(ctx, config.VpcID).Return([]tgListOutput{orphanTg}, nil)
		mockClient.EXPECT().Get(ctx, gomock.Any(), gomock.Any()).DoAndReturn(
			func(ctx context.Context, name apitypes.NamespacedName, route client.Object, _ ...interface{}) error {
				route.SetName("route")
				route.SetNamespace("route-ns")
				return nil
			},
		)
		mockSvcBuilder.EXPECT().Build(ctx, gomock.Any()).Return(nil, assert.AnError)

		synthesizer := NewTargetGroupSynthesizer(
			gwlog.FallbackLogger, nil, mockClient, mockTGManager, nil, mockSvcBuilder, nil)
		_, err := synthesizer.SynthesizeUnusedDelete(ctx)
		assert.Nil(t, err)
	})
}

// GC can only delete TGs in its own VPC (vpcMatchesConfig), so it should only list and
// fetch tags for those. With DISABLE_TAGGING_SERVICE_API=true every TG it fetches tags
// for costs one ListTagsForResource call, so in an account shared by clusters in several
// VPCs, an account-wide scan costs each controller one call per TG in the account.
func Test_SynthesizeUnusedDelete_OnlyFetchesTagsForOwnVpc(t *testing.T) {
	const vpcCount, tgsPerVpc = 10, 100

	c := gomock.NewController(t)
	defer c.Finish()
	ctx := context.TODO()

	prevVpc, prevCluster := config.VpcID, config.ClusterName
	defer func() { config.VpcID, config.ClusterName = prevVpc, prevCluster }()
	config.VpcID = "vpc-0"
	config.ClusterName = "cluster-name"

	var accountTgs []types.TargetGroupSummary
	for v := 0; v < vpcCount; v++ {
		for i := 0; i < tgsPerVpc; i++ {
			accountTgs = append(accountTgs, types.TargetGroupSummary{
				Arn:           aws.String(fmt.Sprintf("arn:tg-%d-%d", v, i)),
				Id:            aws.String(fmt.Sprintf("tg-%d-%d", v, i)),
				Name:          aws.String(fmt.Sprintf("tg-%d-%d", v, i)),
				VpcIdentifier: aws.String(fmt.Sprintf("vpc-%d", v)),
				Type:          types.TargetGroupTypeIp,
			})
		}
	}

	// apply the VpcIdentifier filter the way the ListTargetGroups API does
	mockLattice := mocks.NewMockLattice(c)
	mockLattice.EXPECT().ListTargetGroupsAsList(ctx, gomock.Any()).DoAndReturn(
		func(_ context.Context, in *vpclattice.ListTargetGroupsInput) ([]types.TargetGroupSummary, error) {
			if in.VpcIdentifier == nil {
				return accountTgs, nil
			}
			var out []types.TargetGroupSummary
			for _, tg := range accountTgs {
				if aws.ToString(tg.VpcIdentifier) == aws.ToString(in.VpcIdentifier) {
					out = append(out, tg)
				}
			}
			return out, nil
		})

	tagLookups := 0
	mockTagging := mocks.NewMockTagging(c)
	mockTagging.EXPECT().GetTagsForArns(ctx, gomock.Any()).DoAndReturn(
		func(_ context.Context, arns []string) (map[string]mocks.Tags, error) {
			tagLookups += len(arns)
			out := map[string]mocks.Tags{}
			for _, arn := range arns {
				out[arn] = mocks.Tags{}
			}
			return out, nil
		})

	cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)
	tgManager := NewTargetGroupManager(gwlog.FallbackLogger, cloud, nil)
	synthesizer := NewTargetGroupSynthesizer(gwlog.FallbackLogger, nil, nil, tgManager, nil, nil, nil)

	_, err := synthesizer.SynthesizeUnusedDelete(ctx)
	assert.Nil(t, err)
	assert.Equal(t, tgsPerVpc, tagLookups, "GC should fetch tags only for the TGs in its own VPC")
}
