#!/usr/bin/env bash
# Package the pinned chart with the gbocplab2 worker image override.
set -euo pipefail
if [[ $# != 2 ]]; then
  echo "Usage: $0 PATH_TO_K8BOSS_CHART OUTPUT_DIRECTORY" >&2
  exit 2
fi
source_chart=$1
output_dir=$2
here=$(cd -- "$(dirname -- "$0")" && pwd)
metadata=$(helm show chart "$source_chart")
grep -qx 'name: k8boss' <<<"$metadata"
grep -qx 'version: 0.1.1' <<<"$metadata"
stage=$(mktemp -d)
trap 'rm -rf -- "$stage"' EXIT
cp -R "$source_chart/." "$stage/"
patch --batch --forward --fuzz=0 -d "$stage" -p1 < "$here/chart-worker-image.patch"
mkdir -p "$output_dir"
helm package "$stage" --destination "$output_dir"
