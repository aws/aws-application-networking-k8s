package lattice

import (
	"context"
	"errors"

	"github.com/aws/aws-sdk-go-v2/service/vpclattice"

	pkg_aws "github.com/aws/aws-application-networking-k8s/pkg/aws"
	"github.com/aws/aws-application-networking-k8s/pkg/aws/services"
	model "github.com/aws/aws-application-networking-k8s/pkg/model/lattice"
)

const (
	svcNotManagedMsg     = "Found existing resource not owned by controller"
	svcOtherNamespaceMsg = "VPC Lattice service belongs to a route in another namespace"
)

var errSvcMissingRouteTags = errors.New("VPC Lattice service has no route tags yet")

// checkSvcOwner requires the Service to be managed by this cluster and created for a
// route in the given namespace. Route tags are set by the route controller and
// cannot be set by tenants.
func checkSvcOwner(ctx context.Context, cloud pkg_aws.Cloud, arn, name, namespace string) error {
	resp, err := cloud.Lattice().ListTagsForResource(ctx, &vpclattice.ListTagsForResourceInput{ResourceArn: &arn})
	if err != nil {
		return err
	}
	if cloud.GetManagedByFromTags(resp.Tags) != cloud.DefaultTags()[pkg_aws.TagManagedBy] {
		return services.NewConflictError("service", name, svcNotManagedMsg)
	}
	routeNamespace := model.ServiceTagFieldsFromTags(resp.Tags).RouteNamespace
	if routeNamespace == "" {
		return errSvcMissingRouteTags
	}
	if routeNamespace != namespace {
		return services.NewConflictError("service", name, svcOtherNamespaceMsg)
	}
	return nil
}

// IsServiceOwnerConflict reports whether err is a checkSvcOwner rejection.
func IsServiceOwnerConflict(err error) bool {
	var ce *services.ConflictError
	return errors.As(err, &ce) && (ce.Message == svcNotManagedMsg || ce.Message == svcOtherNamespaceMsg)
}
