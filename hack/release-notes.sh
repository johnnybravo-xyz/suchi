#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later
set -euo pipefail

tag=${1:?usage: release-notes.sh vX.Y.Z}
semver='^v(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z-]+(\.[0-9A-Za-z-]+)*)?$'
if [[ ! $tag =~ $semver || ${tag#*-} =~ (^|\.)0[0-9]+(\.|$) ]]; then
  echo "invalid release tag: $tag" >&2
  exit 1
fi

# Read the tagged file even when dispatching from a different checkout.
git show "refs/tags/$tag:CHANGELOG.md" | awk -v heading="## [${tag#v}]" '
  /^## \[/ { include = ($0 == heading || index($0, heading " - ") == 1); next }
  include { print; if (NF) nonempty = 1 }
  END { if (!nonempty) { print "Missing or empty changelog section: " heading > "/dev/stderr"; exit 1 } }
'
