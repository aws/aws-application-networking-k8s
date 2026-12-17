package controllers

import (
	"context"
	"errors"

	ctrl "sigs.k8s.io/controller-runtime"

	lattice_runtime "github.com/aws/aws-application-networking-k8s/pkg/runtime"
	"github.com/aws/aws-application-networking-k8s/pkg/utils/gwlog"
)

var (
	GroupNameError    = errors.New("wrong group name")
	KindError         = errors.New("target kind error")
	TargetRefNotFound = errors.New("targetRef not found")
	TargetRefConflict = errors.New("targetRef has conflict")
)

func handleReconcileError(ctx context.Context, log gwlog.Logger, name string, err error) (ctrl.Result, error) {
	result, reconcileErr := lattice_runtime.HandleReconcileError(err)
	if reconcileErr != nil {
		log.Errorw(ctx, "reconcile error", "name", name, "message", reconcileErr.Error())
	} else if err != nil {
		log.Infow(ctx, "reconcile waiting", "name", name, "message", err.Error())
	}
	return result, reconcileErr
}
