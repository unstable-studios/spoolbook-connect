#!/bin/sh
# Makes the prusa-connect checkout the browser half builds against: Connect's
# @prusa packages aren't on npm. Clones the pinned commit into .prusa-connect
# (once), checks it is that commit, and builds the SDK and the component
# library. The commit, not the tag, is what's trusted: a tag can be moved.
#
#   sh scripts/ui-deps.sh
set -eu

# v0.1.0-beta.3
REF=v0.1.0-beta.3
COMMIT=8093c2177599e245d4ff8aac558e201fd8fa5dde
DIR=.prusa-connect

# The standards come from GitHub rather than the checkout (see
# ui/pnpm-workspace.yaml), so two more places have to name $COMMIT: the
# override there, and what the lockfile installs.
if ! grep -qxF "  '@prusa/frontend-standards': 'github:prusa3d/prusa-connect#$COMMIT&path:/packages/standards'" ui/pnpm-workspace.yaml; then
	echo "ui/pnpm-workspace.yaml doesn't take @prusa/frontend-standards from $COMMIT ($REF): change it there and update ui/pnpm-lock.yaml" >&2
	exit 1
fi
resolved=$(grep '^ *resolution: {.*prusa-connect' ui/pnpm-lock.yaml || true)
if [ -z "$resolved" ] || echo "$resolved" | grep -qv "tarball: https://codeload\.github\.com/prusa3d/prusa-connect/tar\.gz/$COMMIT}\$"; then
	echo "ui/pnpm-lock.yaml doesn't install @prusa/frontend-standards from $COMMIT ($REF): update it" >&2
	exit 1
fi
# The importer's version and the package keys, without their peers: the entry
# above could be an unused one.
used=$(awk '
	/^      \047@prusa\/frontend-standards\047:$/ { importer = 1 }
	importer && $1 == "version:" { importer = 0; sub(/\(.*/, "", $2); print $2 }
	sub(/^  \047@prusa\/frontend-standards@/, "") { sub(/[(\047].*/, ""); print }
' ui/pnpm-lock.yaml)
if echo "$used" | grep -qvxF "https://codeload.github.com/prusa3d/prusa-connect/tar.gz/$COMMIT#path:/packages/standards"; then
	echo "ui/pnpm-lock.yaml takes @prusa/frontend-standards from somewhere other than $COMMIT ($REF): update it" >&2
	exit 1
fi

if [ ! -e "$DIR" ]; then
	git clone --quiet --depth 1 --branch "$REF" https://github.com/prusa3d/prusa-connect.git "$DIR"
fi

have=$(git -C "$DIR" rev-parse HEAD)
if [ "$have" != "$COMMIT" ]; then
	echo "$DIR is at $have, not $COMMIT ($REF): delete it and run this again" >&2
	exit 1
fi

for pkg in typescript svelte; do
	echo "building @prusa $pkg"
	(cd "$DIR/packages/$pkg" && pnpm install --frozen-lockfile --silent && pnpm run --silent build)
done
