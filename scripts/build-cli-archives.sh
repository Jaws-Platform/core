#!/usr/bin/env bash
set -euo pipefail

tag=${1:?supply the release tag}
output=${2:?supply the output directory}
[[ "$tag" == "v$(cat version.txt)" ]]
mkdir -p "$output"
output=$(cd "$output" && pwd)
stage=$(mktemp -d)
trap 'rm -rf "$stage"' EXIT

fixture="$stage/examples/docs-site"
contract=github.com/Jaws-Platform/contract
go mod download "$contract"
contract_examples=$(go list -m -f '{{.Dir}}/examples' "$contract")
mkdir -p "$fixture/project"
cp -R "$contract_examples/platform" examples/docs-site/artifact examples/docs-site/inventory.json "$fixture/"
cp "$contract_examples/projects/docs.hcl" "$fixture/project/docs.hcl"
# Go's module cache marks source directories read-only. Normalize the staged
# copy so the build user can remove it and recipients can edit the fixture.
chmod -R u+w "$fixture"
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
