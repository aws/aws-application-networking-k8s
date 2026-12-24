package k8s

const (
	// Generic events
	ReconcilingEvent     = "Reconciling"
	ReconciledEvent      = "Reconciled"
	FailedReconcileEvent = "FailedReconcile"

	// Gateway events
	GatewayEventReasonFailedAddFinalizer = "FailedAddFinalizer"
	GatewayEventReasonFailedBuildModel   = "FailedBuildModel"
	GatewayEventReasonFailedDeployModel  = "FailedDeployModel"

	// Route events
	RouteEventReasonReconcile            = "Reconcile"
	RouteEventReasonDeploySucceed        = "DeploySucceed"
	RouteEventReasonFailedAddFinalizer   = "FailedAddFinalizer"
	RouteEventReasonFailedBuildModel     = "FailedBuildModel"
	RouteEventReasonFailedDeployModel    = "FailedDeployModel"
	RouteEventReasonRetryReconcile       = "Retry-Reconcile"
	RouteEventReasonServiceQuotaExceeded = "ServiceQuotaExceeded"

	RouteEventReasonCrossNamespaceRefNotPermitted = "CrossNamespaceRefNotPermitted"

	// Service events
	ServiceEventReasonFailedAddFinalizer = "FailedAddFinalizer"
	ServiceEventReasonFailedBuildModel   = "FailedBuildModel"
	ServiceEventReasonFailedDeployModel  = "FailedDeployModel"

	// ServiceExport events
	ServiceExportEventReasonFailedAddFinalizer = "FailedAddFinalizer"
	ServiceExportEventReasonFailedBuildModel   = "FailedBuildModel"
	ServiceExportEventReasonFailedDeployModel  = "FailedDeployModel"

	// VpcAssociationPolicy events
	VpcAssociationPolicyEventReasonPrivateDnsMismatch = "PrivateDnsMismatch"
	VpcAssociationPolicyEventReasonSkippedCleanup     = "SkippedCleanup"

	// ServiceImport events
	ServiceImportEventReasonFailedAddFinalizer = "FailedAddFinalizer"
	ServiceImportEventReasonFailedBuildModel   = "FailedBuildModel"
	ServiceImportEventReasonFailedDeployModel  = "FailedDeployModel"

	// IAMAuthPolicy events
	IAMAuthPolicyEventReasonSkippedCleanup = "SkippedCleanup"
)
