package lattice

import (
	"context"
	"fmt"
	"testing"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/vpclattice"
	"github.com/aws/aws-sdk-go-v2/service/vpclattice/types"
	"github.com/stretchr/testify/assert"
	"go.uber.org/mock/gomock"

	pkg_aws "github.com/aws/aws-application-networking-k8s/pkg/aws"
	mocks "github.com/aws/aws-application-networking-k8s/pkg/aws/services"
	model "github.com/aws/aws-application-networking-k8s/pkg/model/lattice"
	"github.com/aws/aws-application-networking-k8s/pkg/utils/gwlog"
)

func Test_buildWeightedTargetGroups(t *testing.T) {
	tests := []struct {
		name     string
		weights  []int64
		expected []int32
	}{
		{name: "weights within the limit are unchanged", weights: []int64{10, 90}, expected: []int32{10, 90}},
		{name: "999 is unchanged", weights: []int64{999, 1}, expected: []int32{999, 1}},
		{name: "all zero", weights: []int64{0, 0}, expected: []int32{0, 0}},
		{name: "zero stays zero when scaling", weights: []int64{1000, 0}, expected: []int32{999, 0}},
		{name: "equal weights stay equal", weights: []int64{5000, 5000}, expected: []int32{999, 999}},
		{name: "ratio is kept", weights: []int64{3000, 1000}, expected: []int32{999, 333}},
		{name: "rounds to nearest", weights: []int64{2000, 1001, 999}, expected: []int32{999, 500, 499}},
		{name: "small weight keeps at least 1", weights: []int64{1000000, 1, 0}, expected: []int32{999, 1, 0}},
		{name: "single backend", weights: []int64{1000000}, expected: []int32{999}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var modelTGs []*model.RuleTargetGroup
			var expected []types.WeightedTargetGroup
			for i, w := range tt.weights {
				id := fmt.Sprintf("tg-%d", i)
				modelTGs = append(modelTGs, &model.RuleTargetGroup{LatticeTgId: id, Weight: w})
				expected = append(expected, types.WeightedTargetGroup{
					TargetGroupIdentifier: aws.String(id),
					Weight:                aws.Int32(tt.expected[i]),
				})
			}
			assert.Equal(t, expected, buildWeightedTargetGroups(modelTGs))
		})
	}

	t.Run("invalid backends are skipped and do not affect scaling", func(t *testing.T) {
		actual := buildWeightedTargetGroups([]*model.RuleTargetGroup{
			{LatticeTgId: model.InvalidBackendRefTgId, Weight: 1000000},
			{LatticeTgId: "tg-0", Weight: 90},
			{LatticeTgId: "tg-1", Weight: 10},
		})
		assert.Equal(t, []types.WeightedTargetGroup{
			{TargetGroupIdentifier: aws.String("tg-0"), Weight: aws.Int32(90)},
			{TargetGroupIdentifier: aws.String("tg-1"), Weight: aws.Int32(10)},
		}, actual)
	})
}

func Test_RuleManager_ScalesWeightsAboveLimit(t *testing.T) {
	ctx := context.TODO()
	svc := &model.Service{Status: &model.ServiceStatus{Id: "svc-id"}}
	listener := &model.Listener{Status: &model.ListenerStatus{Id: "listener-id"}}
	rule := &model.Rule{
		Spec: model.RuleSpec{
			Priority:        1,
			PathMatchPrefix: true,
			PathMatchValue:  "/",
			Action: model.RuleAction{
				TargetGroups: []*model.RuleTargetGroup{
					{LatticeTgId: "stable", Weight: 1000},
					{LatticeTgId: "canary", Weight: 0},
				},
			},
		},
	}
	forward := func(stable, canary int32) types.RuleAction {
		return &types.RuleActionMemberForward{Value: types.ForwardAction{
			TargetGroups: []types.WeightedTargetGroup{
				{TargetGroupIdentifier: aws.String("stable"), Weight: aws.Int32(stable)},
				{TargetGroupIdentifier: aws.String("canary"), Weight: aws.Int32(canary)},
			},
		}}
	}

	tests := []struct {
		name         string
		current      types.RuleAction
		expectUpdate bool
	}{
		{name: "updates the rule with scaled weights", current: forward(500, 500), expectUpdate: true},
		{name: "no update when Lattice already has the scaled weights", current: forward(999, 0)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := gomock.NewController(t)
			defer c.Finish()
			mockLattice := mocks.NewMockLattice(c)
			mockTagging := mocks.NewMockTagging(c)
			cloud := pkg_aws.NewDefaultCloudWithTagging(mockLattice, mockTagging, TestCloudConfig)

			mockLattice.EXPECT().GetRulesAsList(ctx, gomock.Any()).Return([]*vpclattice.GetRuleOutput{{
				Arn:      aws.String("rule-arn"),
				Id:       aws.String("rule-id"),
				Priority: aws.Int32(1),
				Action:   tt.current,
				Match: &types.RuleMatchMemberHttpMatch{Value: types.HttpMatch{PathMatch: &types.PathMatch{
					CaseSensitive: aws.Bool(true),
					Match:         &types.PathMatchTypeMemberPrefix{Value: "/"},
				}}},
			}}, nil)
			mockTagging.EXPECT().UpdateTags(ctx, "rule-arn", gomock.Any(), nil).Return(nil)
			if tt.expectUpdate {
				mockLattice.EXPECT().UpdateRule(ctx, gomock.Any()).DoAndReturn(
					func(_ context.Context, input *vpclattice.UpdateRuleInput, _ ...interface{}) (*vpclattice.UpdateRuleOutput, error) {
						assert.Equal(t, forward(999, 0), input.Action)
						return &vpclattice.UpdateRuleOutput{}, nil
					})
			}

			_, err := NewRuleManager(gwlog.FallbackLogger, cloud).Upsert(ctx, rule, listener, svc)
			assert.NoError(t, err)
		})
	}
}

func Test_ListenerManager_ScalesTLSPassthroughWeightsAboveLimit(t *testing.T) {
	lm := NewListenerManager(gwlog.FallbackLogger, nil)
	action, err := lm.getLatticeListenerDefaultAction(context.TODO(), &model.Listener{
		Spec: model.ListenerSpec{
			Protocol: string(types.ListenerProtocolTlsPassthrough),
			DefaultAction: &model.DefaultAction{Forward: &model.RuleAction{
				TargetGroups: []*model.RuleTargetGroup{
					{LatticeTgId: "tg-0", Weight: 9000},
					{LatticeTgId: "tg-1", Weight: 1000},
				},
			}},
		},
	})
	assert.NoError(t, err)
	assert.Equal(t, &types.RuleActionMemberForward{Value: types.ForwardAction{
		TargetGroups: []types.WeightedTargetGroup{
			{TargetGroupIdentifier: aws.String("tg-0"), Weight: aws.Int32(999)},
			{TargetGroupIdentifier: aws.String("tg-1"), Weight: aws.Int32(111)},
		},
	}}, action)
}
