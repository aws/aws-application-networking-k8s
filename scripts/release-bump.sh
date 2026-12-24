#!/usr/bin/env bash
# Bumps the release version in the repo at $1 (default: this repo) and generates its deploy file. Makes no commits.

set -euo pipefail

REPO_DIR="$(realpath "${1:-$(dirname "${BASH_SOURCE[0]}")/..}")"
cd "$REPO_DIR"

if [[ ! "${RELEASE_VERSION:-}" =~ ^v[0-9]+\.[0-9]+\.[0-9]+$ ]]; then
  echo "RELEASE_VERSION must look like v1.2.3, got '${RELEASE_VERSION:-}'" >&2
  exit 1
fi

OLD_VERSION="$(grep '^version:' helm/Chart.yaml | awk '{print $2}')"
if [[ "$OLD_VERSION" == "$RELEASE_VERSION" ]]; then
  echo "helm/Chart.yaml is already at $RELEASE_VERSION" >&2
  exit 1
fi
if [[ "$(printf '%s\n' "$OLD_VERSION" "$RELEASE_VERSION" | sort -V | tail -1)" != "$RELEASE_VERSION" ]]; then
  echo "$RELEASE_VERSION is lower than the current version $OLD_VERSION" >&2
  exit 1
fi
echo "Bumping $OLD_VERSION to $RELEASE_VERSION"

replace() {
  local file="$1" old="$2" new="$3"
  if ! grep -qF -- "$old" "$file"; then
    echo "'$old' not found in $file" >&2
    exit 1
  fi
  OLD="$old" NEW="$new" perl -pi -e 's/\Q$ENV{OLD}\E/$ENV{NEW}/g' "$file"
}

replace README.md "tag/$OLD_VERSION" "tag/$RELEASE_VERSION"
replace config/manager/kustomization.yaml "newTag: $OLD_VERSION" "newTag: $RELEASE_VERSION"
replace helm/Chart.yaml "version: $OLD_VERSION" "version: $RELEASE_VERSION"
replace helm/Chart.yaml "appVersion: $OLD_VERSION" "appVersion: $RELEASE_VERSION"
replace helm/values.yaml "tag: $OLD_VERSION" "tag: $RELEASE_VERSION"
replace docs/guides/deploy.md "deploy-$OLD_VERSION.yaml" "deploy-$RELEASE_VERSION.yaml"
replace docs/guides/deploy.md "--version=$OLD_VERSION" "--version=$RELEASE_VERSION"
replace docs/guides/getstarted.md "--version=$OLD_VERSION" "--version=$RELEASE_VERSION"
replace docs/guides/getstarted.md "deploy-$OLD_VERSION.yaml" "deploy-$RELEASE_VERSION.yaml"
replace scripts/setup.sh "CURRENT_CONTROLLER_VERSION=\"${OLD_VERSION#v}\"" "CURRENT_CONTROLLER_VERSION=\"${RELEASE_VERSION#v}\""

if grep -nF -- "$OLD_VERSION" README.md config/manager/kustomization.yaml helm/Chart.yaml helm/values.yaml \
  docs/guides/deploy.md docs/guides/getstarted.md scripts/setup.sh; then
  echo "$OLD_VERSION is still referenced above" >&2
  exit 1
fi

make build-deploy VERSION="$RELEASE_VERSION" CLUSTER_NAME=none CLUSTER_VPC_ID=none AWS_ACCOUNT_ID=none REGION=none
if ! grep -qF "aws-gateway-controller:$RELEASE_VERSION" deploy.yaml; then
  echo "deploy.yaml does not use image tag $RELEASE_VERSION" >&2
  exit 1
fi
mv deploy.yaml "files/controller-installation/deploy-$RELEASE_VERSION.yaml"

# Keep the deploy files of the 5 newest releases, as github-release.sh did.
ls files/controller-installation/deploy-v*.yaml | sort -V | awk '{f[NR] = $0} END {for (i = 1; i <= NR - 5; i++) print f[i]}' | while read -r f; do
  echo "Removing $f"
  git rm -q -f "$f"
done
