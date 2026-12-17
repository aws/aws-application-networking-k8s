# Security

The controller runs in your cluster and calls VPC Lattice with the IAM role you give it. Its security depends on that role and on who can
write the Kubernetes objects it reads. This page describes both, and how the controller applies `ReferenceGrant`s to cross-namespace references.

You are responsible for the IAM role the controller uses, Kubernetes RBAC and admission control for the objects below, and installing the
Gateway API CRDs (including `ReferenceGrant`) and the controller's `ClusterRole` from the same release. The controller does not manage
your IAM policy, RBAC or admission control.

## IAM permissions

The [recommended inline policy](https://github.com/aws/aws-application-networking-k8s/blob/main/files/controller-installation/recommended-inline-policy.json)
grants `vpc-lattice:*` and a few EC2, CloudWatch Logs, S3, Firehose, tagging and ACM actions on all resources. The role can change S3 bucket
policies and CloudWatch Logs resource policies on any resource. Anyone who can create a route in any namespace the controller watches can
make the controller create, change or delete VPC Lattice resources with this role. Treat write access to Gateway API objects and to the
controller's policy objects as access to VPC Lattice in the account.

To narrow the policy, limit actions that act on a specific resource to ARNs in your partition, account and Region, plus the account that
owns any RAM-shared service network you use. Actions with no resource type, such as list and describe actions, need `"Resource": "*"`; the
[Service Authorization Reference](https://docs.aws.amazon.com/service-authorization/latest/reference/reference_policies_actions-resources-contextkeys.html)
lists which is which. Test a narrowed policy before using it in production. A missing action appears as an `AccessDeniedException` in the
controller logs. A route whose `ServiceImport` uses `target-group-arn` also reports `ExternalTargetGroupNotFound` or `RefNotPermitted` when
the controller cannot read the target group or its tags.

Give the controller its credentials with [EKS Pod Identity](https://docs.aws.amazon.com/eks/latest/userguide/pod-identities.html) or
[IAM roles for service accounts](https://docs.aws.amazon.com/eks/latest/userguide/iam-roles-for-service-accounts.html), as described in
[Controller Installation](deploy.md). Do not put long-term access keys in the cluster.

The controller's `ClusterRole` does not read Secrets. It can create, change and delete Services, Pods, Endpoints, EndpointSlices,
ConfigMaps, `DNSEndpoint`s, Gateways, GatewayClasses and routes cluster-wide, and it can only read `ReferenceGrant`s and Namespaces. Treat
the controller's service account as a cluster-wide writer of those kinds.

## Cross-namespace references

A route can only send traffic to a `Service` or `ServiceImport` in another namespace when a `ReferenceGrant` in that namespace allows it.
When a cross-namespace reference has no grant, the controller does not add the backend to the route and sets the route's `ResolvedRefs`
condition to `False` with reason `RefNotPermitted`. See [ReferenceGrant](../api-types/reference-grant.md) for how grants are matched and
how to upgrade.

* A `ReferenceGrant` is the target namespace's consent. Only give users permission to create `ReferenceGrant`s in namespaces they own.
* If the `ReferenceGrant` CRD is not installed or does not serve `gateway.networking.k8s.io/v1` when the controller starts, every
  cross-namespace reference is blocked. If the controller is not allowed to list `ReferenceGrant`s, it does not start.
* v2.2.0 warns about references without a grant but does not block them, and earlier releases do not check. Blocking starts in v2.3.0.
  Downgrading below v2.3.0 removes the check, so remove cross-namespace references first.
* Status and events for a blocked `backendRef` do not say whether the target exists.
* The pod readiness gate webhook skips blocked references.

### Removing a grant

When you remove or narrow a `ReferenceGrant`, the controller applies the change when it next reconciles the referencing route. To confirm
that a change took effect, check the route's `ResolvedRefs` condition and, if the access matters, the registered targets of the target group
in VPC Lattice. Targets being removed keep serving in-flight requests until the target group's deregistration delay ends.

### ServiceImport

A `ServiceImport` with the `application-networking.k8s.aws/target-group-arn` annotation names a target group directly. The controller
refuses a target group that any cluster's controller created (one with the `application-networking.k8s.aws/ManagedBy` tag), and one whose
tags it cannot read, because routing to it would bypass the other namespace's `ReferenceGrant`. It does not check who owns any other target
group in the account, so a user who can create a `ServiceImport` can route to any such target group the controller's IAM role can use. If
that matters in your cluster, limit who can create `ServiceImport`s. See
[ServiceImport Mode 3](../api-types/service-import.md#mode-3-direct-external-target-group-reference).

A `ServiceImport` without `aws-eks-cluster-name` and `aws-vpc` matches the first exported target group in the account with the same export
name and namespace, whichever cluster created it. In an account shared by several clusters, set both.

## Namespace boundaries

* A Gateway listener's `allowedRoutes` decides which namespaces may attach routes to it. Avoid `allowedRoutes.namespaces.from: All` on a
  Gateway whose service network is shared between teams, and limit who can create Gateways.
* Create `IAMAuthPolicy`, `TargetGroupPolicy` and `VpcAssociationPolicy` objects only where users own the namespace of the resource they
  target. An `AccessLogPolicy` can only target an object in its own namespace, but it reaches further than that: whoever writes it chooses
  the destination bucket or log group with `destinationArn`, and the controller's role is allowed to change the policy of any such
  destination. A policy on a Gateway also covers the traffic of every route on that Gateway. Limit who can create it.
* VPC Lattice does not authenticate callers unless an `IAMAuthPolicy` is attached, and deleting the policy removes the requirement. The
  policy does not apply to clients that call the Kubernetes Service directly. See [IAMAuthPolicy](../api-types/iam-auth-policy.md).
* The [`service-name-override`](service-name-override.md) annotation makes a route use the VPC Lattice service of that name. If that
  service has no `ManagedBy` tag, the controller takes it over, and can then change its listeners and rules and delete it with the route. The
  [`allow-takeover-from`](advanced-configurations.md#bluegreen-multi-cluster-migration-with-service-takeover) annotation takes over a
  service whose `ManagedBy` tag equals its value. Kubernetes RBAC cannot limit who sets one annotation, so use an admission policy to
  restrict both annotations to the users who run migrations.
* A `ServiceNetwork` is cluster-scoped. If a service network with the same name exists and has no `ManagedBy` tag, the controller adopts
  it and changes its tags, so limit who can create `ServiceNetwork` objects to platform administrators.
* A route's first hostname becomes the VPC Lattice service's custom domain name and, when external-dns is used, its DNS record. On a
  TLS-terminating listener without the `application-networking.k8s.aws/certificate-arn` option, the controller attaches the ACM
  certificate in the account whose names match that hostname. Limit who can set `hostnames`, or set the certificate ARN on the listener.
* Tenants can set arbitrary tags on VPC Lattice resources through the `application-networking.k8s.aws/tags` annotation, except tags the controller owns. Do
  not base IAM tag conditions or cost allocation on tags a tenant can write.
* The pod readiness gate webhook has `failurePolicy: Fail` for pod creation in namespaces with the
  `application-networking.k8s.aws/pod-readiness-gate-inject=enabled` label. Label only the namespaces that need it, and not the
  controller's own namespace.

## Reporting a security issue

See [SECURITY.md](https://github.com/aws/aws-application-networking-k8s/blob/main/.github/SECURITY.md) for how to report a potential
security issue. Do not create a public GitHub issue.
