#!/bin/bash
# Builds the slatedb_uniffi shared library that the SlateDB Go binding links
# against, at the version go.mod requires, and puts it into lib/.
#
# It needs git and rustup. The Rust toolchain SlateDB pins is installed by
# rustup on first use.

set -euo pipefail

cd "$(dirname "$0")/.."

version=$(go list -m -f '{{.Version}}' slatedb.io/slatedb-go)
src=".cache/slatedb-${version}"

if [ "$(cat lib/slatedb.version 2>/dev/null)" = "$version" ] && ls lib/libslatedb_uniffi.* >/dev/null 2>&1; then
    echo "lib/ already holds slatedb_uniffi $version"
    touch lib/slatedb.version
    exit 0
fi

if [ ! -d "$src" ]; then
    mkdir -p .cache
    git clone --quiet --depth 1 --branch "$version" https://github.com/slatedb/slatedb.git "$src"
fi

(cd "$src" && cargo build --release -p slatedb-uniffi)

mkdir -p lib
for ext in so dylib; do
    if [ -f "$src/target/release/libslatedb_uniffi.$ext" ]; then
        cp "$src/target/release/libslatedb_uniffi.$ext" lib/
    fi
done
echo "$version" > lib/slatedb.version
ls -l lib
