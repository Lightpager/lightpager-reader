#!/usr/bin/env bash
# release.sh <version> <registry> builds, signs and publishes the image and the chart of one version. The workflow release.yml runs it, and rehearse.sh tries
# it with a registry and a key of its own: SIGN holds more words for cosign, and PLAIN those for Helm.
set -euo pipefail
version=${1:?a version} registry=${2:?a registry}
image=$registry/lightpager-reader chart=$registry/charts/lightpager-reader
read -ra sign <<< "${SIGN:-}"
read -ra plain <<< "${PLAIN:-}"

if docker buildx imagetools inspect "$image:$version" > /dev/null 2>&1 || helm show chart "oci://$chart" --version "$version" "${plain[@]}" > /dev/null 2>&1; then
  echo "Version $version is released already, and a version never changes. Raise the number." >&2
  exit 1
fi

# The image gets its version after its signature. So a run that breaks off before that leaves nothing that anybody installs, and it can run again.
docker buildx create --name release --driver-opt "image=moby/buildkit:v0.35.2@sha256:806a47f64ca083ba5729962932a9a5221cce2caf09948e20e671161835091f0c,network=host" > /dev/null
docker buildx build --builder release --platform linux/amd64,linux/arm64 --metadata-file image.json \
  --output "type=image,name=$image,push-by-digest=true,name-canonical=true,push=true" .
digest=$(jq -er '."containerimage.digest"' image.json)
cosign sign --yes "${sign[@]}" "$image@$digest"
docker buildx imagetools create --tag "$image:$version" "$image@$digest"
if [ "$(docker buildx imagetools inspect "$image:$version" --format '{{json .Manifest}}' | jq -r .digest)" != "$digest" ]; then
  echo "The version $version does not name the image that was signed." >&2
  exit 1
fi

# The chart carries the address and the digest of its image, so whoever installs a chart gets the image that belongs to it.
sed -i -e "s|^  lightpager.com/registry: \"\"$|  lightpager.com/registry: $registry|" -e "s|^  lightpager.com/digest: \"\"$|  lightpager.com/digest: $digest|" chart/Chart.yaml
grep -qxF "  lightpager.com/registry: $registry" chart/Chart.yaml
grep -qxF "  lightpager.com/digest: $digest" chart/Chart.yaml
helm package chart
helm push "lightpager-reader-$version.tgz" "oci://$registry/charts" "${plain[@]}" 2>&1 | tee push.txt
pushed=$(sed -n 's/^Digest: //p' push.txt | grep '^sha256:')
cosign sign --yes "${sign[@]}" "$chart@$pushed"

# shellcheck disable=SC2016 # The marks are for the page of the release.
printf 'Image: `%s`\n\nChart: `%s`\n' "$image:$version@$digest" "oci://$chart:$version@$pushed" | tee released.md
