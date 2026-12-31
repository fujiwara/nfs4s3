#!/usr/bin/env bash
# Checks the models in this directory with goint: every configuration of
# goint.yaml, and every mutant in the specifications.
#
#   models/check.sh                    all of them
#   models/check.sh --run '^takeover'  those whose name matches
#
# goint is built once, from the commit pinned here, into the cache
# directory; GOINT names another copy. Building it needs Go 1.27 or later.
set -euo pipefail
cd "$(dirname "$0")"

version=69d57d40f83e6a5c445c074494e6fe89592940db

goint=${GOINT:-}
if [[ -z $goint ]]; then
    cache=${XDG_CACHE_HOME:-$HOME/.cache}/nfs4s3/goint-$version
    goint=$cache/goint
    if [[ ! -x $goint ]]; then
        GOBIN=$cache GOFLAGS=-mod=mod go install "github.com/ymmt2005/goint/cmd/goint@$version"
    fi
fi
exec "$goint" check "$@" .
