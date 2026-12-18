#!/usr/bin/env bash
set -euo pipefail

bin=$(cd "${1:?supply the CLI directory}" && pwd)
fixture=$(cd "${2:?supply the bundled examples/docs-site path}" && pwd)
work=$(mktemp -d)
trap 'rm -rf "$work"' EXIT

printf 'Platform: %s\nFixture: %s\n' "$(uname -sm)" "$fixture"
clean=(env -i "HOME=$work" "PATH=$bin" AWS_EC2_METADATA_DISABLED=true)
test "$("${clean[@]}" /bin/sh -c 'command -v jaws')" = "$bin/jaws"
test "$("${clean[@]}" /bin/sh -c 'command -v jaws-core')" = "$bin/jaws-core"
"${clean[@]}" jaws --help | tee "$work/help"
grep -q '^  core ' "$work/help"
grep -q '^  beacon ' "$work/help"
"${clean[@]}" jaws beacon --help
grep -q '^  configure ' "$work/help"
"${clean[@]}" jaws configure set aws_profile example-reader
"${clean[@]}" jaws configure list | tee "$work/configured"
grep -Eq "^aws_profile +example-reader +$work/.jaws/config.hcl$" "$work/configured"

compare() {
    local expected=$1 grouped=0 legacy=0
    shift
    printf 'Comparing jaws core and jaws-core'
    printf ' %q' "$@"
    printf '\n'
    "${clean[@]}" jaws core "$@" > "$work/grouped.out" 2> "$work/grouped.err" || grouped=$?
    "${clean[@]}" jaws-core "$@" > "$work/legacy.out" 2> "$work/legacy.err" || legacy=$?
    diff -u "$work/grouped.out" "$work/legacy.out"
    diff -u "$work/grouped.err" "$work/legacy.err"
    cat "$work/grouped.out"
    cat "$work/grouped.err" >&2
    printf 'Grouped: %s. Legacy: %s. Expected: %s. Both output streams match.\n' "$grouped" "$legacy" "$expected"
    test "$grouped" = "$expected" && test "$legacy" = "$expected"
}

declarations=(--platform "$fixture/platform" --project "$fixture/project")
compare 0 validate --platform "$fixture/platform/.jaws/platform.hcl" --project "$fixture/project/.jaws/project.hcl"
cp "$work/grouped.out" "$work/explicit"
compare 0 validate "${declarations[@]}"
cmp "$work/explicit" "$work/grouped.out"
preview=(preview "${declarations[@]}" --repository https://github.com/example-org/product-docs
    --deployment publish --inventory "$fixture/inventory.json")
compare 0 "${preview[@]}" --artifact "$fixture/artifact"
grep -Fxq $'add\tassets/site.css' "$work/grouped.out"
grep -Fxq $'overwrite\tindex.html' "$work/grouped.out"
grep -Fxq $'retain\tretained/notes.txt' "$work/grouped.out"
compare 0 validate --help
compare 0 workforce preview --help
compare 2 workforce preview

cp -R "$fixture/artifact" "$work/blocked-artifact"
mkdir -p "$work/blocked-artifact/site/retained"
printf 'Example unowned file\n' > "$work/blocked-artifact/site/retained/notes.txt"
compare 1 "${preview[@]}" --artifact "$work/blocked-artifact"
compare 2 preview
