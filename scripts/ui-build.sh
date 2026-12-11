#!/bin/sh
# Builds the browser half: the generated client, then the bundle in ui/dist.
# Run scripts/ui-deps.sh once first.
#
#   sh scripts/ui-build.sh          # the bundle
#   sh scripts/ui-build.sh check    # lint, format, types and tests, then the bundle
set -eu

# client/ is generated from openapi.json by Connect's own generator, so it
# follows every route change; CI fails when the committed copy is stale.
ROOT=$PWD
(cd .prusa-connect && go run ./cmd/generate-client-sdk -module -document "$ROOT/openapi.json" \
	-namespace com.github.aux.unstable-studios.spoolbook-connect -name spoolbook-connect-client -out "$ROOT/client")
(cd client && pnpm install --frozen-lockfile && pnpm run generate:types && pnpm run build)
cd ui
pnpm install --frozen-lockfile
if [ "${1:-}" = check ]; then
	pnpm exec playwright install --with-deps chromium
	pnpm run check
fi
pnpm run build
