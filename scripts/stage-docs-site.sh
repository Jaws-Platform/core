#!/usr/bin/env bash
# Project the pinned Contract fixtures into two separate repository roots.
set -euo pipefail
fixture=${1:?supply a new fixture directory}
contract=github.com/Jaws-Platform/contract
go mod download "$contract"
examples=$(go list -m -f '{{.Dir}}/examples' "$contract")
mkdir "$fixture"
mkdir -p "$fixture/platform/.jaws" "$fixture/project/.jaws"
cp "$examples/platform/platform.hcl" "$fixture/platform/.jaws/"
cp -R "$examples/platform/registries" "$fixture/platform/.jaws/"
cp "$examples/projects/docs.hcl" "$fixture/project/.jaws/project.hcl"
cp -R examples/docs-site/artifact examples/docs-site/inventory.json "$fixture/"
# The module cache has read-only directories. Recipients can edit the copy.
chmod -R u+w "$fixture"
