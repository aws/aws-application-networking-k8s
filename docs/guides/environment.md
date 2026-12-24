### Environment Variables
The Amazon VPC Lattice Gateway API Controller supports a number of configuration options, which are set through environment variables.
The following environment variables are available, and all of them are optional.

---

#### `CLUSTER_NAME`

**Type:** *string*

**Default:** *Inferred from IMDS metadata*

A unique name to identify a cluster. This will be used in AWS resource tags to record ownership.
This variable is required except for EKS cluster. This needs to be specified if IMDS is not available.

---

#### `CLUSTER_VPC_ID`

**Type:** *string*

**Default:** *Inferred from IMDS metadata*

When running the Amazon VPC Lattice Gateway API Controller outside the Kubernetes Cluster, this specifies the VPC of the cluster. This needs to be specified if IMDS is not available.

---

#### `AWS_ACCOUNT_ID`

**Type:** *string*

**Default:** *Inferred from IMDS metadata*

When running the Amazon VPC Lattice Gateway API Controller outside the Kubernetes Cluster, this specifies the AWS account. This needs to be specified if IMDS is not available.

---

#### `REGION`

**Type:** *string*

**Default:** *Inferred from IMDS metadata*

When running the Amazon VPC Lattice Gateway API Controller outside the Kubernetes Cluster, this specifies the AWS Region of VPC Lattice Service endpoint. This needs to be specified if IMDS is not available.

---

#### `LOG_LEVEL`

**Type:** *string*

**Default:** *"info"*

When set as "debug", the Amazon VPC Lattice Gateway API Controller will emit debug level logs.


---

#### `DEFAULT_SERVICE_NETWORK`

**Type:** *string*

**Default:** ""

When set as a non-empty value, creates a service network with that name.
The created service network will be also associated with cluster VPC.

The association created at start-up has private DNS disabled. To resolve the custom domain names of resource
configurations from the cluster VPC, attach a [VpcAssociationPolicy](../api-types/vpc-association-policy.md#private-dns-for-custom-domain-names)
with `privateDnsEnabled: true` to the Gateway; an existing association is updated in place.

---

#### `ENABLE_SERVICE_NETWORK_OVERRIDE`

**Type:** *string*

**Default:** ""

When set as "true", the controller will run in "single service network" mode that will override all gateways to point to default service network, instead of searching for service network with the same name. Can be used for small setups and conformance tests.

The Helm chart exposes this setting as `enableServiceNetworkOverride`.

---

#### `WEBHOOK_ENABLED`

**Type:** *string*

**Default:** ""

When set as "true", the controller will start the webhook listener responsible for pod readiness gate injection 
(see `pod-readiness-gates.md`). This is disabled by default for `deploy.yaml` because the controller will not start 
successfully without the TLS certificate for the webhook in place. While this can be fixed by running 
`scripts/gen-webhook-cert.sh`, it requires manual action. The webhook is enabled by default for the Helm install
as the Helm install will also generate the necessary certificate.

---

#### `DISABLE_TAGGING_SERVICE_API`

**Type:** *string*

**Default:** ""

When set as "true", the controller will not use the [AWS Resource Groups Tagging API](https://docs.aws.amazon.com/resourcegroupstagging/latest/APIReference/overview.html). 

The Resource Groups Tagging API is only available on the public internet and customers using private clusters will need to enable this feature. When enabled, the controller will use VPC Lattice APIs to lookup tags which are not as performant and requires more API calls.

The Helm chart sets this value to "false" by default.

---

#### `DISABLE_CONTROLLER_ID_USER_AGENT`

**Type:** *string*

**Default:** ""

By default, the controller adds a `controller-id/<id>` token to the user agent of its AWS API calls so the number of running controllers can be counted. The ID is the first 16 hex characters of a SHA-256 hash of the `kube-system` namespace UID. It is stable for the life of the cluster and contains no account, cluster name or other identifying information. The controller needs `get` on the `kube-system` namespace, which the cluster-scoped install already grants. Namespace-scoped installs (`installScope: namespace`) can't read it, so they log a warning and send no token. If the lookup fails for any reason, the token is omitted.

When set as "true", the token is not sent. The existing `amazon-vpc-lattice-gateway-api-controller/<version>` user agent is unaffected.

The Helm chart sets this value to "false" by default.

---

#### `ROUTE_MAX_CONCURRENT_RECONCILES`

**Type:** *int*

**Default:** 1

Maximum number of concurrently running reconcile loops per route type (HTTP, GRPC, TLS)

---

#### `RECONCILE_DEFAULT_RESYNC_SECONDS`

**Type:** *int (seconds)*

**Default:** 0 (disabled)

When set to a positive value (minimum 60), all controllers will periodically re-reconcile resources at the specified interval in seconds. This enables drift detection: if a VPC Lattice resource (service, listener, rule, target group, etc.) is modified or deleted out-of-band (e.g. via the AWS Console or CLI), the controller will detect the discrepancy and restore the resource to match the desired state defined in Kubernetes.

When set to 0 (default), reconciliation only occurs in response to Kubernetes object changes, preserving the current behavior. A random jitter of 0-20% is added to each requeue to prevent thundering herd at controller startup.

See the [Drift Detection guide](drift-detection.md) for detailed information on how this works, configuration examples, and important considerations around DNS and RAM sharing.

---

#### `ENABLE_MAKE_BEFORE_BREAK_TARGETS`

**Type:** *string*

**Default:** ""

When set as "true", a target that leaves a target group stays registered while its replacements are not yet healthy. This covers a Service selector change that replaces every endpoint at once, such as a blue/green promotion (for example with Argo Rollouts): without it, all old targets are deregistered in one call while the new ones are still in the `INITIAL` health check state, so the target group has no healthy target until the new ones pass their health checks.

A departing target is kept only while all of these hold:

- at least one desired target is not yet `HEALTHY` (`UNAVAILABLE` and `UNUSED` count as ready, since no health check runs),
- its pod still exists in the namespace of the desired targets, is `Ready`, and is not being deleted,
- it has been kept for less than `MAKE_BEFORE_BREAK_TARGETS_TIMEOUT`.

Pods removed by a scale-down or rolling update are terminating, so they are deregistered immediately, as before (see [pod readiness gates](pod-readiness-gates.md) for rolling updates). While a target is kept, the controller requeues the reconcile every 10 seconds. The old pods must outlive the new targets' health check warm-up (health check interval x healthy threshold) for this to prevent a gap; for Argo Rollouts, set `scaleDownDelaySeconds` longer than that.

While a target is kept, the controller logs the replacement targets that are not ready yet (for example `10.0.1.3:8080 (INITIAL)`), so a replacement that never becomes healthy is easy to find.

The Helm chart sets this value to "false" by default.

---

#### `MAKE_BEFORE_BREAK_TARGETS_TIMEOUT`

**Type:** *duration* (for example `5m`, `90s`)

**Default:** `5m`

Longest time a departing target is kept registered when `ENABLE_MAKE_BEFORE_BREAK_TARGETS` is "true". After this, it is deregistered even if its replacements are not healthy. The timer is kept in memory, so after a controller restart or a leader change, a target that is still kept starts its timer again and can be kept for up to one more full timeout.
