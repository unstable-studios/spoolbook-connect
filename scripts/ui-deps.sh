#!/bin/sh
# Makes the prusa-connect checkout the browser half builds against: Connect's
# @prusa packages aren't on npm. Clones the tag into .prusa-connect (once) and
# builds the SDK and the component library.
#
#   sh scripts/ui-deps.sh            # PRUSA_CONNECT_REF overrides the tag
set -eu

REF=${PRUSA_CONNECT_REF:-v0.1.0-beta.3}
DIR=.prusa-connect

if [ ! -d "$DIR/.git" ]; then
	git clone --quiet --depth 1 --branch "$REF" https://github.com/prusa3d/prusa-connect.git "$DIR"
fi

have=$(git -C "$DIR" describe --tags --exact-match 2>/dev/null || echo unknown)
if [ "$have" != "$REF" ]; then
	echo "$DIR is at $have, not $REF: delete it and run this again" >&2
	exit 1
fi

for pkg in typescript svelte; do
	echo "building @prusa $pkg"
	(cd "$DIR/packages/$pkg" && pnpm install --frozen-lockfile --silent && pnpm run --silent build)
done
