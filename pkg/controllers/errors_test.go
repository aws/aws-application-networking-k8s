package controllers

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
	ctrl "sigs.k8s.io/controller-runtime"

	lattice_runtime "github.com/aws/aws-application-networking-k8s/pkg/runtime"
	"github.com/aws/aws-application-networking-k8s/pkg/utils/gwlog"
)

func TestHandleReconcileError(t *testing.T) {
	retry := lattice_runtime.NewRequeueNeededAfter("target pending", time.Minute)
	failure := errors.New("service update failed")
	for _, tc := range []struct {
		name       string
		err        error
		wantError  error
		wantResult ctrl.Result
		wantLevel  zapcore.Level
	}{
		{name: "success"},
		{name: "expected retry", err: retry, wantResult: ctrl.Result{RequeueAfter: time.Minute}, wantLevel: zap.InfoLevel},
		{name: "wrapped retry", err: fmt.Errorf("target group: %w", retry), wantResult: ctrl.Result{RequeueAfter: time.Minute}, wantLevel: zap.InfoLevel},
		{name: "failure", err: failure, wantError: failure, wantLevel: zap.ErrorLevel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			core, logs := observer.New(zap.DebugLevel)
			logger := &gwlog.TracedLogger{InnerLogger: zap.New(core).Sugar()}
			result, err := handleReconcileError(context.Background(), logger, "example", tc.err)

			require.Equal(t, tc.wantResult, result)
			require.Equal(t, tc.wantError, err)
			if tc.err == nil {
				require.Empty(t, logs.All())
				return
			}
			entries := logs.All()
			require.Len(t, entries, 1)
			require.Equal(t, tc.wantLevel, entries[0].Level)
			require.Equal(t, "example", entries[0].ContextMap()["name"])
			require.Equal(t, tc.err.Error(), entries[0].ContextMap()["message"])
		})
	}
}
