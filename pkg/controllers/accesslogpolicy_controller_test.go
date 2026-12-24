package controllers

import (
	"context"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	testclient "sigs.k8s.io/controller-runtime/pkg/client/fake"
	gwv1 "sigs.k8s.io/gateway-api/apis/v1"
	gwv1alpha2 "sigs.k8s.io/gateway-api/apis/v1alpha2"

	anv1alpha1 "github.com/aws/aws-application-networking-k8s/pkg/apis/applicationnetworking/v1alpha1"
	"github.com/aws/aws-application-networking-k8s/pkg/deploy"
	"github.com/aws/aws-application-networking-k8s/pkg/gateway"
	"github.com/aws/aws-application-networking-k8s/pkg/k8s"
	"github.com/aws/aws-application-networking-k8s/pkg/model/core"
	model "github.com/aws/aws-application-networking-k8s/pkg/model/lattice"
	"github.com/aws/aws-application-networking-k8s/pkg/utils/gwlog"
)

func TestAccessLogPolicyReconciler_targetRefToResourceName(t *testing.T) {
	r := &accessLogPolicyReconciler{}

	tests := []struct {
		name          string
		alp           *anv1alpha1.AccessLogPolicy
		targetObj     metav1.Object
		expected      string
		expectError   bool
		errorContains string
	}{
		{
			name: "Gateway targetRef returns gateway name",
			alp: &anv1alpha1.AccessLogPolicy{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "test-namespace",
				},
				Spec: anv1alpha1.AccessLogPolicySpec{
					TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
						Kind: "Gateway",
						Name: "test-gateway",
					},
				},
			},
			targetObj:   nil,
			expected:    "test-gateway",
			expectError: false,
		},
		{
			name: "HTTPRoute targetRef without namespace uses policy namespace",
			alp: &anv1alpha1.AccessLogPolicy{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "policy-namespace",
				},
				Spec: anv1alpha1.AccessLogPolicySpec{
					TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
						Kind: "HTTPRoute",
						Name: "test-route",
					},
				},
			},
			targetObj: &gwv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-route",
					Namespace: "policy-namespace",
				},
			},
			expected:    "test-route-policy-namespace",
			expectError: false,
		},
		{
			name: "HTTPRoute targetRef with namespace uses specified namespace",
			alp: &anv1alpha1.AccessLogPolicy{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "policy-namespace",
				},
				Spec: anv1alpha1.AccessLogPolicySpec{
					TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
						Kind:      "HTTPRoute",
						Name:      "test-route",
						Namespace: (*gwv1alpha2.Namespace)(&[]string{"route-namespace"}[0]),
					},
				},
			},
			targetObj: &gwv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-route",
					Namespace: "route-namespace",
				},
			},
			expected:    "test-route-route-namespace",
			expectError: false,
		},
		{
			name: "HTTPRoute targetRef with valid service name override",
			alp: &anv1alpha1.AccessLogPolicy{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "test-namespace",
				},
				Spec: anv1alpha1.AccessLogPolicySpec{
					TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
						Kind: "HTTPRoute",
						Name: "test-route",
					},
				},
			},
			targetObj: &gwv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-route",
					Namespace: "test-namespace",
					Annotations: map[string]string{
						k8s.ServiceNameOverrideAnnotation: "custom-service-name",
					},
				},
			},
			expected:    "custom-service-name",
			expectError: false,
		},
		{
			name: "HTTPRoute targetRef with invalid service name override",
			alp: &anv1alpha1.AccessLogPolicy{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "test-namespace",
				},
				Spec: anv1alpha1.AccessLogPolicySpec{
					TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
						Kind: "HTTPRoute",
						Name: "test-route",
					},
				},
			},
			targetObj: &gwv1.HTTPRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-route",
					Namespace: "test-namespace",
					Annotations: map[string]string{
						k8s.ServiceNameOverrideAnnotation: "svc-invalid-name",
					},
				},
			},
			expected:      "",
			expectError:   true,
			errorContains: "invalid service name override",
		},
		{
			name: "GRPCRoute targetRef without namespace uses policy namespace",
			alp: &anv1alpha1.AccessLogPolicy{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "policy-namespace",
				},
				Spec: anv1alpha1.AccessLogPolicySpec{
					TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
						Kind: "GRPCRoute",
						Name: "test-grpc-route",
					},
				},
			},
			targetObj: &gwv1.GRPCRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-grpc-route",
					Namespace: "policy-namespace",
				},
			},
			expected:    "test-grpc-route-policy-namespace",
			expectError: false,
		},
		{
			name: "GRPCRoute targetRef with namespace uses specified namespace",
			alp: &anv1alpha1.AccessLogPolicy{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "policy-namespace",
				},
				Spec: anv1alpha1.AccessLogPolicySpec{
					TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
						Kind:      "GRPCRoute",
						Name:      "test-grpc-route",
						Namespace: (*gwv1alpha2.Namespace)(&[]string{"route-namespace"}[0]),
					},
				},
			},
			targetObj: &gwv1.GRPCRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-grpc-route",
					Namespace: "route-namespace",
				},
			},
			expected:    "test-grpc-route-route-namespace",
			expectError: false,
		},
		{
			name: "GRPCRoute targetRef with valid service name override",
			alp: &anv1alpha1.AccessLogPolicy{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "test-namespace",
				},
				Spec: anv1alpha1.AccessLogPolicySpec{
					TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
						Kind: "GRPCRoute",
						Name: "test-grpc-route",
					},
				},
			},
			targetObj: &gwv1.GRPCRoute{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "test-grpc-route",
					Namespace: "test-namespace",
					Annotations: map[string]string{
						k8s.ServiceNameOverrideAnnotation: "custom-grpc-service",
					},
				},
			},
			expected:    "custom-grpc-service",
			expectError: false,
		},
		{
			name: "unsupported targetRef kind returns error",
			alp: &anv1alpha1.AccessLogPolicy{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "test-namespace",
				},
				Spec: anv1alpha1.AccessLogPolicySpec{
					TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
						Kind: "Service",
						Name: "test-service",
					},
				},
			},
			targetObj:     nil,
			expected:      "",
			expectError:   true,
			errorContains: "unsupported targetRef kind",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := r.targetRefToResourceName(tt.alp, tt.targetObj)

			if tt.expectError {
				assert.Error(t, err, "Expected error for test case: %s", tt.name)
				if tt.errorContains != "" {
					assert.Contains(t, err.Error(), tt.errorContains, "Error message should contain expected text")
				}
				assert.Equal(t, tt.expected, result, "Result should match expected value even on error")
			} else {
				assert.NoError(t, err, "Expected no error for test case: %s", tt.name)
				assert.Equal(t, tt.expected, result, "Result should match expected value")
			}
		})
	}
}

// fakeAccessLogStackDeployer stands in for VPC Lattice and gives each access
// log subscription in the stack an ARN.
type fakeAccessLogStackDeployer struct{}

func (fakeAccessLogStackDeployer) Deploy(_ context.Context, stack core.Stack) error {
	var subscriptions []*model.AccessLogSubscription
	if err := stack.ListResources(&subscriptions); err != nil {
		return err
	}
	for _, als := range subscriptions {
		als.Status = &model.AccessLogSubscriptionStatus{Arn: "als-arn"}
	}
	return nil
}

func TestAccessLogPolicyReconciler_targetRefNamespace(t *testing.T) {
	meta := func(namespace string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: "checkout", Namespace: namespace}
	}

	tests := []struct {
		name            string
		policyNamespace string
		kind            gwv1.Kind
		targetNamespace *gwv1.Namespace
		target          client.Object
		wantReason      gwv1.PolicyConditionReason
		wantResource    string
	}{
		{
			name:            "HTTPRoute without namespace uses the policy's namespace",
			policyNamespace: "shop",
			kind:            "HTTPRoute",
			target:          &gwv1.HTTPRoute{ObjectMeta: meta("shop")},
			wantReason:      gwv1.PolicyReasonAccepted,
			wantResource:    "checkout-shop",
		},
		{
			name:            "GRPCRoute without namespace uses the policy's namespace",
			policyNamespace: "shop",
			kind:            "GRPCRoute",
			target:          &gwv1.GRPCRoute{ObjectMeta: meta("shop")},
			wantReason:      gwv1.PolicyReasonAccepted,
			wantResource:    "checkout-shop",
		},
		{
			name:            "Gateway without namespace uses the policy's namespace",
			policyNamespace: "shop",
			kind:            "Gateway",
			target:          &gwv1.Gateway{ObjectMeta: meta("shop")},
			wantReason:      gwv1.PolicyReasonAccepted,
			wantResource:    "checkout",
		},
		{
			name:            "policy in the default namespace still works without a namespace",
			policyNamespace: "default",
			kind:            "HTTPRoute",
			target:          &gwv1.HTTPRoute{ObjectMeta: meta("default")},
			wantReason:      gwv1.PolicyReasonAccepted,
			wantResource:    "checkout-default",
		},
		{
			name:            "explicit namespace that matches the policy's is accepted",
			policyNamespace: "shop",
			kind:            "HTTPRoute",
			targetNamespace: ptr.To(gwv1.Namespace("shop")),
			target:          &gwv1.HTTPRoute{ObjectMeta: meta("shop")},
			wantReason:      gwv1.PolicyReasonAccepted,
			wantResource:    "checkout-shop",
		},
		{
			name:            "explicit namespace that differs from the policy's is invalid",
			policyNamespace: "shop",
			kind:            "HTTPRoute",
			targetNamespace: ptr.To(gwv1.Namespace("other")),
			target:          &gwv1.HTTPRoute{ObjectMeta: meta("other")},
			wantReason:      gwv1.PolicyReasonInvalid,
		},
		{
			name:            "without a namespace, a target in the default namespace isn't used",
			policyNamespace: "shop",
			kind:            "HTTPRoute",
			target:          &gwv1.HTTPRoute{ObjectMeta: meta("default")},
			wantReason:      gwv1.PolicyReasonTargetNotFound,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			scheme := runtime.NewScheme()
			require.NoError(t, gwv1.Install(scheme))
			require.NoError(t, anv1alpha1.Install(scheme))

			alp := &anv1alpha1.AccessLogPolicy{
				ObjectMeta: metav1.ObjectMeta{Name: "logs", Namespace: tt.policyNamespace},
				Spec: anv1alpha1.AccessLogPolicySpec{
					DestinationArn: aws.String("arn:aws:s3:::my-bucket"),
					TargetRef: &gwv1alpha2.NamespacedPolicyTargetReference{
						Group:     gwv1.GroupName,
						Kind:      tt.kind,
						Name:      "checkout",
						Namespace: tt.targetNamespace,
					},
				},
			}
			k8sClient := testclient.NewClientBuilder().
				WithScheme(scheme).
				WithObjects(alp, tt.target).
				WithStatusSubresource(alp).
				Build()

			finalizerManager := k8s.NewMockFinalizerManager(gomock.NewController(t))
			finalizerManager.EXPECT().AddFinalizers(gomock.Any(), gomock.Any(), gomock.Any()).Return(nil)

			r := &accessLogPolicyReconciler{
				log:              gwlog.FallbackLogger,
				client:           k8sClient,
				scheme:           scheme,
				finalizerManager: finalizerManager,
				eventRecorder:    record.NewFakeRecorder(10),
				modelBuilder:     gateway.NewAccessLogSubscriptionModelBuilder(gwlog.FallbackLogger, k8sClient),
				stackDeployer:    fakeAccessLogStackDeployer{},
				stackMarshaller:  deploy.NewDefaultStackMarshaller(),
			}
			require.NoError(t, r.reconcileUpsert(ctx, alp))

			got := &anv1alpha1.AccessLogPolicy{}
			require.NoError(t, k8sClient.Get(ctx, client.ObjectKeyFromObject(alp), got))
			require.Len(t, got.Status.Conditions, 1)
			condition := got.Status.Conditions[0]
			assert.Equal(t, string(tt.wantReason), condition.Reason, condition.Message)
			assert.Equal(t, tt.wantResource,
				got.Annotations[anv1alpha1.AccessLogSubscriptionResourceNameAnnotationKey])
		})
	}
}
