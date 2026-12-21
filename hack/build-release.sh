#!/usr/bin/env bash
# SPDX-License-Identifier: AGPL-3.0-or-later
# Build the downloadable assets and push version tags only. Signing, GitHub
# publication and moving channels belong to the release machine.
set -euo pipefail

if [[ $# != 2 || $2 != --push ]]; then
  echo 'usage: bash hack/build-release.sh vX.Y.Z --push' >&2
  exit 2
fi
cd "$(dirname "$0")/.."
tag=$1
repo=johnnybravo-xyz/suchi
image=ghcr.io/$repo
for tool in git gpg go bun make docker jq syft gh tar sha256sum; do
  if ! command -v "$tool" >/dev/null; then
    echo "Missing release prerequisite: $tool (not found on PATH)" >&2
    exit 1
  fi
done
./hack/verify-release-tag.sh "$tag"
revision=$(git rev-parse "refs/tags/$tag^{commit}")
if [[ $(git rev-parse HEAD) != "$revision" || -n $(git status --porcelain) ]]; then
  echo "Build from a clean checkout of $tag." >&2
  exit 1
fi
if [[ $(gh run list --repo "$repo" --workflow release.yml --event workflow_dispatch \
    --branch "$tag" --commit "$revision" --limit 1 --json conclusion --jq '.[0].conclusion') != success ]]; then
  echo "The latest validation for $tag at $revision must pass before building." >&2
  exit 1
fi
for ref in "$image:$tag" "$image:$tag-full"; do
  if result=$(docker buildx imagetools inspect "$ref" 2>&1); then
    echo "Refusing to replace $ref." >&2
    exit 1
  elif [[ $result != *"$ref: not found"* && $result != *"manifest unknown"* ]]; then
    echo "$result" >&2
    exit 1
  fi
done

# Public downloads must also work when unpacked by a different user.
umask 022
out=dist/release
mkdir -p dist
mkdir "$out"
bash hack/release-notes.sh "$tag" > "$out/notes.md"
make ui
COPYFILE_DISABLE=1 tar -czf "$out/suchi-$tag-ui.tar.gz" -C core/ui/spa/dist .
for target in linux/amd64 linux/arm64 darwin/amd64 darwin/arm64 windows/amd64; do
  os=${target%/*}
  arch=${target#*/}
  bin=suchi-$tag-$os-$arch
  if [[ $os == windows ]]; then bin+=.exe; fi
  CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build -tags=embedded_ui -trimpath \
    -ldflags="-s -w -X main.version=$tag -X main.revision=$revision" -o "$out/$bin" ./distro/cmd/suchi
done

# The archives and both image variants must contain the very same converter.
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
anydoc_tag=$(awk -F= '$1 == "ARG ANYDOC_TAG" {print $2}' Dockerfile)
anydoc_commit=$(awk -F= '$1 == "ARG ANYDOC_COMMIT" {print $2}' Dockerfile)
test -n "$anydoc_tag"
test -n "$anydoc_commit"
for arch in amd64 arm64; do
  docker buildx build --platform "linux/$arch" --target anydoc --output "type=local,dest=$tmp/export-$arch" .
  bundle=anydoc-$tag-linux-$arch
  test -x "$tmp/export-$arch/$arch/anydoc"
  test -s "$tmp/export-$arch/$arch/LICENSE"
  mkdir -p "$tmp/context"
  mv "$tmp/export-$arch/$arch" "$tmp/context/"
  cp -R "$tmp/context/$arch" "$tmp/$bundle"
  printf 'Redistributed from https://github.com/firecrawl/anydoc %s (%s) under the MIT license.\n' \
    "$anydoc_tag" "$anydoc_commit" > "$tmp/$bundle/NOTICE"
  tar -C "$tmp" -czf "$out/$bundle.tar.gz" "$bundle"
done

for target in standard full; do
  ref=$image:$tag
  if [[ $target == full ]]; then ref+=-full; fi
  docker buildx build --platform linux/amd64,linux/arm64 --target "$target" \
    --build-context "anydoc=$tmp/context" --build-arg "VERSION=$tag" --build-arg "REVISION=$revision" \
    --label "org.opencontainers.image.source=https://github.com/$repo" \
    --label "org.opencontainers.image.version=$tag" --label org.opencontainers.image.licenses=AGPL-3.0 \
    --provenance=mode=max --sbom=true --metadata-file "$tmp/$target.json" --tag "$ref" --push .
  digest=$(jq -er '."containerimage.digest" | select(test("^sha256:[0-9a-f]{64}$"))' "$tmp/$target.json")
  printf '%s  %s\n' "$digest" "$ref" >> "$out/IMAGE_DIGESTS"
  syft "registry:$image@$digest" -o "spdx-json=$out/suchi-$target.spdx.json" \
    -o "cyclonedx-json=$out/suchi-$target.cyclonedx.json"
done
cd "$out"
sha256sum suchi-* anydoc-*.tar.gz IMAGE_DIGESTS notes.md | sort > SHA256SUMS
sha256sum -c SHA256SUMS
