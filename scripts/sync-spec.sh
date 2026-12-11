#!/bin/sh
# Copies the schemas and examples from OpenAWF-Specification at the tag in
# spec.version into internal/schema/<version>/, in the spec's layout, and
# replaces the .awf/_ store with the examples: a sealed example as its
# version, an unsealed one as the draft.
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
tag=$(cat "$root/spec.version")
version=${tag#v}
version=${version%%-*}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

# SPEC_DIR names a local OpenAWF-Specification checkout to copy instead of the
# tag.
if [ -n "${SPEC_DIR:-}" ]; then
  cp -R "$SPEC_DIR/." "$tmp"
  tag="$SPEC_DIR"
else
  curl -fsSL "https://github.com/dwwescalelol/OpenAWF-Specification/archive/refs/tags/$tag.tar.gz" | tar -xz -C "$tmp" --strip-components=1
fi

out="$root/internal/schema/$version"
rm -rf "$out"
mkdir -p "$out"
cp -R "$tmp/$version/schemas" "$tmp/$version/examples" "$out"
# store <kind> <id> <ext> <file> writes <file> as the store entry <id>.
store() {
  dir="$root/.awf/_/$1/$2"
  if grep -q '^sha: [a-z0-9]*-' "$4"; then
    name=$(sed -n 's/^version: *//p' "$4" | head -n 1)
  else
    name=draft
  fi
  mkdir -p "$dir"
  cp "$4" "$dir/$name.$3"
}
rm -rf "$root/.awf/_"
for f in "$out"/examples/tasks/*.md; do
  store task "$(basename "$f" .md)" md "$f"
done
for f in "$out"/examples/workflows/*.yaml; do
  store workflow "$(basename "$f" .yaml)" yaml "$f"
done
# A path $ref names a task file. Point it at that task's store entry, relative
# to the workflow's own directory.
for f in "$root"/.awf/_/workflow/*/*.yaml; do
  sed -n 's/^ *\$ref: *//p' "$f" | while read -r ref; do
    case $ref in *@*) continue ;; esac
    id=$(basename "$ref" .md)
    if [ ! -d "$root/.awf/_/task/$id" ]; then
      id=$(basename "$(dirname "$ref")")
    fi
    entry=$(ls "$root/.awf/_/task/$id" 2>/dev/null | head -n 1)
    [ -n "$entry" ] || continue
    sed -i.bak "s#\$ref: *$ref\$#\$ref: ../../task/$id/$entry#" "$f"
    rm "$f.bak"
  done
done
echo "synced $tag"
