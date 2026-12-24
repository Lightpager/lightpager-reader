#!/usr/bin/env bash
# rehearse.sh releases the present version into a registry on this machine, with a key that is thrown away, and checks what a customer would get. Nothing
# leaves the machine. It needs Docker, helm, cosign and jq.
set -euo pipefail
version=$(sed -n 's/^const version = "\(.*\)"/\1/p' main.go) registry=localhost:5001 work=$(mktemp -d)
cp -R . "$work/source" && cd "$work/source"
docker run --quiet --detach --name release-registry --publish 127.0.0.1:5001:5000 \
  public.ecr.aws/docker/library/registry:3@sha256:5632e29d4a6e320ed59c1a137df0eb5180f5902d27f737f7ff0e337b5c4efa04 > /dev/null
export COSIGN_PASSWORD="" PLAIN=--plain-http SIGN="--key cosign.key --signing-config nowhere.json"
cosign generate-key-pair
cosign signing-config create --out nowhere.json # No public log hears of a rehearsal.
./release.sh "$version" "$registry"

say() { printf '\nok  %s\n' "$*"; }
digest=$(jq -er '."containerimage.digest"' image.json)
for what in lightpager-reader charts/lightpager-reader; do
  cosign verify --key cosign.pub --rekor-threshold 0 "$registry/$what:$version" > /dev/null
  say "the version $version of $what is signed"
done
helm template try "oci://$registry/charts/lightpager-reader" --version "$version" --plain-http --set cluster=try,address=https://example.com,token=try > made.yaml
grep -qF "image: \"$registry/lightpager-reader:$version@$digest\"" made.yaml
say "the chart installs the image that was signed"
for machine in amd64 arm64; do
  docker buildx imagetools inspect "$registry/lightpager-reader:$version" --raw | jq -e --arg machine "$machine" '.manifests[] | select(.platform.architecture == $machine)' > /dev/null
done
say "the image is there for both kinds of machines"
if ./release.sh "$version" "$registry" > again.txt 2>&1 || ! grep -q "is released already" again.txt; then
  cat again.txt
  exit 1
fi
say "a second release of the same version is refused"
