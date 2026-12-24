# Releasing

Releases are made with two manually triggered GitHub Actions workflows. Only maintainers can run them.

## Steps

1. Pick a commit on `main` whose merge queue e2e run passed. Releasing is refused for any other commit.
2. Run **Prepare release** (`release-prepare.yaml`) from `main` with the new version, e.g. `v2.5.0`, and optionally the commit SHA (default: head of `main`).
   It pushes branch `release-v2.5.0` and annotated tag `v2.5.0` with the version bump and `files/controller-installation/deploy-v2.5.0.yaml`.
   `./scripts/github-release.sh` does the same from your machine, but its push also publishes the versioned docs right away.
3. Open the release PR from `release-v2.5.0` to `main` **as a draft**, using the link in the job summary. Do not merge it yet: it points the docs and Helm instructions at the new version.
4. Run **Publish release** (`release-publish.yaml`) from `main` with the version. The run:
    1. checks, without credentials, that the tag is on its release branch, that its parent is on `main` with a passing merge queue e2e run, and that it changes nothing but the version and the deploy files;
    2. waits for approval in the `release` environment (the approver should open the compare link in the run summary);
    3. builds the image for linux/amd64 and linux/arm64, pushes it and the Helm chart to public ECR, and checks both;
    4. runs the Gateway API conformance suite against the published release;
    5. creates a draft GitHub Release with generated notes, marks the release PR ready for review, and publishes the versioned docs.
5. Merge the release PR, edit and publish the GitHub Release, and announce it.

Publishing never overwrites an image or chart that already exists for the version. Re-running a failed run pushes only what is missing, and fails if an existing image or chart was not built from the tagged commit.

## If a run fails

- Before approval or during the build: fix the cause and run Publish release again.
- After the push (conformance or the last job): use "Re-run failed jobs", or finish by hand:
  `gh release create vX.Y.Z --draft --generate-notes --verify-tag`, `gh pr ready <PR>`, `gh workflow run publish-doc.yaml --ref release-vX.Y.Z`.
- To abandon a version: delete the tag (this needs a bypass if the tag ruleset is in place) and the release branch, delete the docs version with `mike delete vX.Y.Z --push`, and, if it was published,
  delete the image and chart in public ECR by hand. Use a new version number rather than reusing a published one.

## Repository setup

- Environment `release`: required reviewers, "Prevent self-review" on, deployment branches limited to `main`, and secret `RELEASE_PUBLISH_ROLE`.
- `RELEASE_PUBLISH_ROLE` is an IAM role in the account that owns the public ECR registry. Its trust policy allows `sts:AssumeRoleWithWebIdentity`
  from the GitHub OIDC provider with `StringEquals` on `token.actions.githubusercontent.com:aud` = `sts.amazonaws.com` and
  `token.actions.githubusercontent.com:sub` = `repo:aws/aws-application-networking-k8s:environment:release`. It needs
  `ecr-public:GetAuthorizationToken`, `sts:GetServiceBearerToken`, and `ecr-public:DescribeImages`, `BatchCheckLayerAvailability`, `InitiateLayerUpload`,
  `UploadLayerPart`, `CompleteLayerUpload`, `PutImage` on the `aws-gateway-controller` and `aws-gateway-controller-chart` repositories.
- Environment `conformance-test`, as described in `test/conformance/README.md`.
- Recommended: a tag ruleset on `refs/tags/v*` that blocks updates and deletions.

To test the workflows on a fork, set environment secrets `CHART_REGISTRY` and `IMAGE_REPOSITORY` to a private ECR registry and repository in both
`release` and `conformance-test` (they must match), and remove the `github.repository` conditions on a test branch.
