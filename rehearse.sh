#!/usr/bin/env bash
# rehearse.sh releases the present version into a registry on this machine, with a key that is thrown away. It breaks the release off twice on the way, and
# then checks what a customer would get. Nothing leaves the machine. It needs Docker, helm, cosign and jq.
set -euo pipefail
version=$(sed -n 's/^const version = "\(.*\)"/\1/p' main.go) registry=localhost:5001 work=$(mktemp -d)
image=$registry/lightpager-reader:$version chart=$registry/charts/lightpager-reader:$version
end() { docker rm --force release-registry; docker buildx rm release; rm -rf "$work"; }
trap 'end > /dev/null 2>&1 || true' EXIT
cp -R . "$work/source" && cd "$work/source"
docker run --quiet --detach --name release-registry --publish 127.0.0.1:5001:5000 \
  public.ecr.aws/docker/library/registry:3@sha256:5632e29d4a6e320ed59c1a137df0eb5180f5902d27f737f7ff0e337b5c4efa04 > /dev/null
export COSIGN_PASSWORD="" PLAIN=--plain-http SIGN="--key cosign.key --signing-config nowhere.json"
cosign generate-key-pair
cosign signing-config create --out nowhere.json # No public log hears of a rehearsal.

said=0
say() { said=$((said + 1)); printf '\nok %s  %s\n' "$said" "$*"; }
names() { docker buildx imagetools inspect "$1" --format '{{json .Manifest}}' 2> /dev/null | jq -er .digest; }
signed() { cosign verify --key cosign.pub --rekor-threshold 0 "$1" > /dev/null 2>&1; }
unchanged() {
  test "$(names "$image")" = "$before"
  test "$(names "$chart")" = "$half"
}
broken() { # the words of cosign at which it breaks off
  mkdir -p broken
  printf '#!/bin/sh\ncase "$*" in "sign "*%s*) echo "it breaks off here" >&2; exit 1 ;; esac\nexec "%s" "$@"\n' "$1" "$(command -v cosign)" > broken/cosign
  chmod +x broken/cosign
  if PATH="$PWD/broken:$PATH" ./release.sh "$version" "$registry"; then return 1; fi
}

broken "lightpager-reader@"
if names "$image" || names "$chart"; then exit 1; fi
say "a release that ends before the first signature leaves nothing with a version"

broken "charts/lightpager-reader@"
before=$(names "$image") half=$(names "$chart")
signed "$image"
if signed "$chart"; then exit 1; fi
say "a release that ends before the second signature leaves a signed image and a chart without a signature"

./release.sh "$version" "$registry"
signed "$image"
signed "$chart"
unchanged
say "the next run signs the chart and changes nothing else"

./release.sh "$version" "$registry"
unchanged
say "one more run changes nothing"

helm template try "oci://${chart%:*}" --version "$version" --plain-http --set cluster=try,address=https://example.com,token=try > made.yaml
grep -qF "image: \"$image@$before\"" made.yaml
say "the chart installs the image that was signed"

for machine in amd64 arm64; do
  docker buildx imagetools inspect "$image" --raw | jq -e --arg machine "$machine" '.manifests[] | select(.platform.architecture == $machine)' > /dev/null
done
say "the image is there for both kinds of machines"
