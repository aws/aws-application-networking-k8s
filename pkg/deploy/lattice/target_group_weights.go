package lattice

import (
	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/vpclattice/types"

	model "github.com/aws/aws-application-networking-k8s/pkg/model/lattice"
)

// VPC Lattice accepts target group weights from 0 to 999, Gateway API allows up to 1,000,000.
const maxLatticeTargetGroupWeight = 999

// buildWeightedTargetGroups converts model target groups to VPC Lattice ones. If any weight is
// above the VPC Lattice limit, all of them are scaled down so the largest becomes 999.
func buildWeightedTargetGroups(modelTGs []*model.RuleTargetGroup) []types.WeightedTargetGroup {
	var validTGs []*model.RuleTargetGroup
	var maxWeight int64
	for _, tg := range modelTGs {
		// skip any invalid TGs - eventually VPC Lattice may support weighted fixed response
		// and this logic can be more in line with the spec
		if tg.LatticeTgId == model.InvalidBackendRefTgId {
			continue
		}
		validTGs = append(validTGs, tg)
		maxWeight = max(maxWeight, tg.Weight)
	}

	var latticeTGs []types.WeightedTargetGroup
	for _, tg := range validTGs {
		latticeTGs = append(latticeTGs, types.WeightedTargetGroup{
			TargetGroupIdentifier: aws.String(tg.LatticeTgId),
			Weight:                aws.Int32(scaleWeight(tg.Weight, maxWeight)),
		})
	}
	return latticeTGs
}

func scaleWeight(weight, maxWeight int64) int32 {
	if maxWeight <= maxLatticeTargetGroupWeight || weight == 0 {
		return int32(weight)
	}
	// round to nearest, but keep at least 1 so that a backend with a small weight still gets traffic
	scaled := (weight*maxLatticeTargetGroupWeight + maxWeight/2) / maxWeight
	return int32(max(scaled, 1))
}
