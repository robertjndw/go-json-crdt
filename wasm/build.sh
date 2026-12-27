#!/bin/sh
# Builds the browser package: ./wasm/build.sh [output directory]
set -eu
cd "$(dirname "$0")"
out=${1:-dist}
mkdir -p "$out"
GOOS=js GOARCH=wasm go build -trimpath -ldflags="-s -w" -o "$out/crdt.wasm" .
cp "$(go env GOROOT)/lib/wasm/wasm_exec.js" index.mjs index.d.mts "$out/"
