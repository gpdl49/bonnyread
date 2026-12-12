#!/bin/sh
set -eu
cd "$(dirname "$0")"
corpus=$(mktemp)
trap 'rm -f "$corpus"' EXIT
python3 export.py > "$corpus"
go run . "$@" "$corpus" control.jsonl
