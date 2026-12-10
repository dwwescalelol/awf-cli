#!/bin/sh
# Copies the schemas and examples from OpenAWF-Specification at the tag in
# spec.version into internal/schema/<version>/, in the spec's layout, and
# writes each example into the .awf/_ store: a sealed example as its version,
# an unsealed one as the draft.
set -eu
root=$(cd "$(dirname "$0")/.." && pwd)
tag=$(cat "$root/spec.version")
version=${tag#v}
version=${version%%-*}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT

curl -fsSL "https://github.com/dwwescalelol/OpenAWF-Specification/archive/refs/tags/$tag.tar.gz" | tar -xz -C "$tmp" --strip-components=1

out="$root/internal/schema/$version"
rm -rf "$out"
mkdir -p "$out"
cp -R "$tmp/$version/schemas" "$tmp/$version/examples" "$out"
# store <kind> <id> <ext> <file> replaces the store entry <id> with <file>.
store() {
  dir="$root/.awf/_/$1/$2"
  if grep -q '^sha: null' "$4"; then
    name=draft
  else
    name=$(sed -n 's/^version: *//p' "$4" | head -n 1)
  fi
  rm -rf "$dir"
  mkdir -p "$dir"
  cp "$4" "$dir/$name.$3"
}
for f in "$out"/examples/workflows/*.yaml; do
  store workflow "$(basename "$f" .yaml)" yaml "$f"
done
for f in "$out"/examples/tasks/*.md; do
  store task "$(basename "$f" .md)" md "$f"
done
echo "synced $tag"
