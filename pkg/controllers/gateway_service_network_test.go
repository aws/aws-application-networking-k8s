package controllers

import (
	"context"
	"errors"
	"testing"

	pkg_aws "github.com/aws/aws-application-networking-k8s/pkg/aws"
	"github.com/aws/aws-application-networking-k8s/pkg/aws/services"
	"github.com/aws/aws-application-networking-k8s/pkg/k8s"
	lattice_runtime "github.com/aws/aws-application-networking-k8s/pkg/runtime"
	"github.com/aws/aws-application-networking-k8s/pkg/utils/gwlog"
	"github.com/aws/aws-sdk-go-v2/aws"
	latticetypes "github.com/aws/aws-sdk-go-v2/service/vpclattice/types"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	testclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
)

// A Gateway whose service network doesn't exist yet, or can't be resolved
// because several share its name, has to be checked again later: the fix
// happens in VPC Lattice, so no Kubernetes event will reconcile it.
func TestGatewayReconcileUpsert_ServiceNetworkLookup(t *testing.T) {
	tests := []struct {
		name           string
		snInfo         *services.ServiceNetworkInfo
		snErr          error
		wantRequeue    bool
		wantProgrammed metav1.ConditionStatus
		wantReason     gwv1.GatewayConditionReason
	}{
		{
			name:           "service network not found",
			snErr:          services.NewNotFoundError("Service network", "gw"),
			wantRequeue:    true,
			wantProgrammed: metav1.ConditionFalse,
			wantReason:     gwv1.GatewayReasonPending,
		},
		{
			name:           "several service networks match the name",
			snErr:          services.ErrNameConflict,
			wantRequeue:    true,
			wantProgrammed: metav1.ConditionFalse,
			wantReason:     gwv1.GatewayReasonInvalid,
		},
		{
			name: "service network found",
			snInfo: &services.ServiceNetworkInfo{
				SvcNetwork: latticetypes.ServiceNetworkSummary{
					Id:   aws.String("sn-1234"),
					Name: aws.String("gw"),
					Arn:  aws.String("arn:aws:vpc-lattice:us-west-2:123456789012:servicenetwork/sn-1234"),
				},
			},
			wantRequeue:    false,
			wantProgrammed: metav1.ConditionTrue,
			wantReason:     gwv1.GatewayReasonProgrammed,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.TODO()
			c := gomock.NewController(t)
			defer c.Finish()

			scheme := runtime.NewScheme()
			clientgoscheme.AddToScheme(scheme)
			gwv1.Install(scheme)

			gw := &gwv1.Gateway{ObjectMeta: metav1.ObjectMeta{Name: "gw", Namespace: "ns"}}
			k8sClient := testclient.NewClientBuilder().WithScheme(scheme).WithObjects(gw).
				WithStatusSubresource(&gwv1.Gateway{}).Build()

			mockLattice := services.NewMockLattice(c)
			mockLattice.EXPECT().FindServiceNetwork(gomock.Any(), "gw").Return(tt.snInfo, tt.snErr)
			mockCloud := pkg_aws.NewMockCloud(c)
			mockCloud.EXPECT().Lattice().Return(mockLattice).AnyTimes()

			r := &gatewayReconciler{
				log:              gwlog.FallbackLogger,
				client:           k8sClient,
				finalizerManager: k8s.NewDefaultFinalizerManager(k8sClient),
				cloud:            mockCloud,
			}

			err := r.reconcileUpsert(ctx, gw)

			var requeue *lattice_runtime.RequeueNeededAfter
			if tt.wantRequeue {
				require.True(t, errors.As(err, &requeue), "expected a requeue, got %v", err)
				assert.Positive(t, requeue.Duration())
				res, retryErr := handleReconcileError(ctx, gwlog.FallbackLogger, gw.Name, err)
				assert.NoError(t, retryErr)
				assert.Equal(t, requeue.Duration(), res.RequeueAfter)
			} else {
				assert.NoError(t, err)
			}

			got := &gwv1.Gateway{}
			require.NoError(t, k8sClient.Get(ctx, client.ObjectKeyFromObject(gw), got))
			cond := meta.FindStatusCondition(got.Status.Conditions, string(gwv1.GatewayConditionProgrammed))
			require.NotNil(t, cond)
			assert.Equal(t, tt.wantProgrammed, cond.Status)
			assert.Equal(t, string(tt.wantReason), cond.Reason)
		})
	}
}
