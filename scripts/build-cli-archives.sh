#!/usr/bin/env bash
set -euo pipefail

tag=${1:?supply the release tag}
output=${2:?supply the output directory}
[[ "$tag" == "v$(cat version.txt)" ]]
mkdir -p "$output"
output=$(cd "$output" && pwd)
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT

mkdir "$stage/examples"
bash scripts/stage-docs-site.sh "$stage/examples/docs-site"
cp LICENSE "$stage/"
ln -s jaws "$stage/jaws-core"

archives=()
for os in darwin linux; do
    for arch in amd64 arm64; do
        archive="jaws-core-${tag}-${os}-${arch}.tar.gz"
        CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -trimpath -buildvcs=false -o "$stage/jaws" ./cmd/jaws-core
        # Normalize archive metadata so a retry can verify any asset already uploaded.
        tar -C "$stage" --sort=name --mtime=@0 --owner=0 --group=0 --numeric-owner \
            -cf - jaws jaws-core LICENSE examples | gzip -n > "$output/$archive"
        archives+=("$archive")
    done
done

cd "$output"
sha256sum "${archives[@]}" > SHA256SUMS
