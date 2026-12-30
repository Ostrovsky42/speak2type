#!/usr/bin/env bash
# Fetch the C API and only the two models used by Speak2Type.
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
REPO="$ROOT/third_party/tinyasr"
REF="c2e03f26442ab2e4b9e14c3919a85eede2f86d84"

if [ ! -d "$REPO/.git" ]; then
    if [ -e "$REPO" ]; then
        echo "Expected a Git checkout in $REPO. Move the existing directory first." >&2
        exit 1
    fi
    git init -q "$REPO"
    git -C "$REPO" remote add origin https://github.com/dkaraush/tinyasr.git
fi

# Filter before fetching. A normal shallow clone includes every language pack.
cd "$REPO"
git config remote.origin.promisor true
git config remote.origin.partialclonefilter blob:none
git sparse-checkout set --no-cone '/Cargo.toml' '/LICENSE' '/include/' '/src/' \
    '/models/en-ru-uk.tzf.gz' '/models/tinylid.bin.gz'
if [ "$(git rev-parse --verify HEAD 2>/dev/null || true)" != "$REF" ]; then
    git fetch --depth 1 --filter=blob:none origin "$REF"
    git checkout --detach "$REF"
fi
if ! git diff --quiet "$REF" --; then
    echo "TinyASR checkout differs from $REF. Restore local changes before building." >&2
    exit 1
fi

mkdir -p "$ROOT/models"
for name in en-ru-uk.tzf tinylid.bin; do
    tmp="$(mktemp "$ROOT/models/.tinyasr.XXXXXX")"
    trap 'rm -f "$tmp"' EXIT
    gzip -dc "models/$name.gz" > "$tmp"
    chmod 644 "$tmp"
    mv "$tmp" "$ROOT/models/$name"
done
