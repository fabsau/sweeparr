#!/bin/sh
set -eu
cd "$(dirname "$0")/../.."
spec=$(mktemp)
trap 'rm -f "$spec"' EXIT
go run ./cmd/openapi > "$spec"
scripts/openapi/node_modules/.bin/openapi-typescript --redocly scripts/openapi/redocly.yaml "$spec" --output web/src/generated/openapi.ts "$@"
