#!/usr/bin/env bash
# release.sh <version> <registry> builds, signs and publishes the image and the chart of one version. The workflow release.yml runs it, and rehearse.sh tries
# it with a registry and a key of its own: SIGN holds more words for cosign, and PLAIN those for Helm.
#
# A run that broke off can run again. What has its version already stays as it is, so a version never changes.
set -euo pipefail
version=${1:?a version} registry=${2:?a registry}
image=$registry/lightpager-reader chart=$registry/charts/lightpager-reader
read -ra sign <<< "${SIGN:-}"
read -ra plain <<< "${PLAIN:-}"

# digest prints what a name in the registry stands for, and nothing when nobody has given that name. Any other answer ends the release.
digest() {
  if docker buildx imagetools inspect "$1" --format '{{json .Manifest}}' > said.json 2> trouble.txt; then
    jq -er .digest said.json
  elif ! grep -qiE 'not found|denied|403 Forbidden' trouble.txt; then
    echo "The registry does not say whether it has $1: $(cat trouble.txt)" >&2
    return 1
  fi
}

built=$(digest "$image:$version")
if [ -z "$built" ]; then
  docker buildx inspect release > /dev/null 2>&1 || docker buildx create --name release \
    --driver-opt "image=moby/buildkit:v0.35.2@sha256:806a47f64ca083ba5729962932a9a5221cce2caf09948e20e671161835091f0c,network=host" > /dev/null
  docker buildx build --builder release --platform linux/amd64,linux/arm64 --metadata-file image.json \
    --output "type=image,name=$image,push-by-digest=true,name-canonical=true,push=true" .
  built=$(jq -er '."containerimage.digest"' image.json)
  # The image gets its version after its signature, so nobody finds one without the other.
  cosign sign --yes "${sign[@]}" "$image@$built"
  docker buildx imagetools create --tag "$image:$version" "$image@$built"
  if [ "$(digest "$image:$version")" != "$built" ]; then
    echo "The version $version does not name the image that was signed." >&2
    exit 1
  fi
fi

packed=$(digest "$chart:$version")
if [ -z "$packed" ]; then
  # The chart carries the address and the digest of its image, so whoever installs a chart gets the image that belongs to it.
  sed -i -e "s|^  lightpager.com/registry: .*|  lightpager.com/registry: $registry|" -e "s|^  lightpager.com/digest: .*|  lightpager.com/digest: $built|" chart/Chart.yaml
  grep -qxF "  lightpager.com/registry: $registry" chart/Chart.yaml
  grep -qxF "  lightpager.com/digest: $built" chart/Chart.yaml
  helm package chart
  helm push "lightpager-reader-$version.tgz" "oci://$registry/charts" "${plain[@]}" 2>&1 | tee push.txt
  packed=$(sed -n 's/^Digest: //p' push.txt | grep '^sha256:')
fi
# Helm gives a chart its version as it pushes it, so a run can end between that and this line. A second signature of the same chart does no harm.
cosign sign --yes "${sign[@]}" "$chart@$packed"

# shellcheck disable=SC2016 # The marks are for the page of the release.
printf 'Image: `%s`\n\nChart: `%s`\n' "$image:$version@$built" "oci://$chart:$version@$packed" | tee released.md
