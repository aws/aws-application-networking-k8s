# Security

The controller runs in your cluster and calls VPC Lattice with the IAM role you give it. Its security depends on that role and on who can
write the Kubernetes objects it reads. This page describes both, and how the controller keeps one namespace from routing to another.

## Shared responsibility

You are responsible for:

* the IAM role the controller uses, and how it is attached (see [Controller Installation](deploy.md));
* Kubernetes RBAC: which users may create routes, `ServiceImport`s, `ReferenceGrant`s and policies in which namespaces;
* installing the Gateway API CRDs, including `ReferenceGrant`, and the controller's `ClusterRole` from the same release.

The controller is responsible for applying only the references your namespaces allow, as described below.

## IAM permissions

The [recommended inline policy](https://github.com/aws/aws-application-networking-k8s/blob/main/files/controller-installation/recommended-inline-policy.json)
grants `vpc-lattice:*` and a few EC2, CloudWatch Logs, S3, Firehose, tagging and ACM actions on all resources. Anyone who can create a route in
any namespace the controller watches can make the controller create, change or delete VPC Lattice resources with this role. Treat write access
to Gateway API objects in the cluster as access to VPC Lattice in the account.

Use [EKS Pod Identity](https://docs.aws.amazon.com/eks/latest/userguide/pod-identities.html) or
[IAM roles for service accounts](https://docs.aws.amazon.com/eks/latest/userguide/iam-roles-for-service-accounts.html) for the controller's
credentials. Do not put long-term access keys in the cluster.

## Cross-namespace references

A route can only send traffic to a `Service` or `ServiceImport` in another namespace when a `ReferenceGrant` in that namespace allows it.
Without one, the controller sends no traffic to the backend and sets the route's `ResolvedRefs` condition to `False` with reason
`RefNotPermitted`. See [ReferenceGrant](../api-types/reference-grant.md) for how grants are matched and how to upgrade.

* A `ReferenceGrant` is the target namespace's consent. Only give users permission to create `ReferenceGrant`s in namespaces they own.
* If the `ReferenceGrant` CRD is not installed when the controller starts, every cross-namespace reference is blocked.
* Status and events for a blocked reference do not say whether the target exists.
* The pod readiness gate webhook ignores blocked references, so a route in one namespace cannot add readiness gates to another namespace's pods.

### ServiceImport with `target-group-arn`

A `ServiceImport` can name a target group directly with the `application-networking.k8s.aws/target-group-arn` annotation. The controller
refuses a target group that any cluster's controller created (one with the `application-networking.k8s.aws/ManagedBy` tag), and one whose
tags it cannot read, because routing to it would bypass the other namespace's `ReferenceGrant`.

The controller does not check who owns any other target group in the account. A user who can create a `ServiceImport` can route to any such
target group the controller's IAM role can use. If that matters in your cluster, limit who can create `ServiceImport`s. See
[ServiceImport Mode 3](../api-types/service-import.md#mode-3-direct-external-target-group-reference).

## Reporting a security issue

If you discover a potential security issue in this project, notify AWS/Amazon Security through the
[vulnerability reporting page](http://aws.amazon.com/security/vulnerability-reporting/). Do not create a public GitHub issue.
