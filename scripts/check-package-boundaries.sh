#!/bin/sh
# Keep policy reusable by executors and keep concrete providers behind workload interfaces.
set -eu
module=$(go list -m)
check_deps() {
    packages=$1
    shift
    deps=$(go list -deps "$packages")
    for layer do
        if echo "$deps" | grep -Fq "$module/internal/$layer/"; then
            echo "$packages must not depend on internal/$layer" >&2
            exit 1
        fi
    done
}
check_deps ./internal/config workload provider
check_deps ./internal/workload/... provider
