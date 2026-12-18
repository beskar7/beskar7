#!/usr/bin/env bash
# Collect the licence and notice files of every module linked into the given
# Go packages, so they can ship next to the binaries built from them.
#
# Usage: hack/third-party-licenses.sh OUTPUT_DIR PACKAGE...
#
# Run it with the same GOOS, GOARCH and CGO_ENABLED as the build, so the module
# set matches the binary. OUTPUT_DIR gets modules.txt (every linked module and
# its version), the Go standard library's licence, and one directory per module
# with the licence and notice files from the module's root. The script fails if
# a linked module has no such file, so a new dependency cannot ship without one.
set -euo pipefail
shopt -s nocasematch

if [ "$#" -lt 2 ]; then
  echo "usage: $0 OUTPUT_DIR PACKAGE..." >&2
  exit 2
fi
out=$1
shift

# Names, matched case-insensitively at a module's root, of files that carry licence or notice text.
licence_pattern='^(licen[cs]e|copying|notice|patents|copyright|unlicense)([._-].*)?$'
stdlib_dir="go-standard-library"
list_format='{{with .Module}}{{if not .Main}}{{.Path}}{{"\t"}}{{if .Replace}}{{.Replace.Version}}{{else}}{{.Version}}{{end}}{{"\t"}}{{if .Replace}}{{.Replace.Dir}}{{else}}{{.Dir}}{{end}}{{end}}{{end}}'

mkdir -p "$out/$stdlib_dir"
inventory="$out/modules.txt"
goroot=$(go env GOROOT)
# Some packaged Go installs keep the licence one level above GOROOT.
for candidate in "$goroot" "$goroot/.."; do
  if [ -f "$candidate/LICENSE" ]; then
    cp "$candidate/LICENSE" "$out/$stdlib_dir/"
    break
  fi
done
if [ ! -f "$out/$stdlib_dir/LICENSE" ]; then
  echo "no LICENSE file for the Go standard library in or above $goroot" >&2
  exit 1
fi
if [ -f "$goroot/PATENTS" ]; then
  cp "$goroot/PATENTS" "$out/$stdlib_dir/"
fi
echo "std $(go env GOVERSION)" > "$inventory"

modules=$(go list -deps -f "$list_format" "$@" | sort -u)
missing=0
while IFS=$'\t' read -r path version dir; do
  [ -n "$path" ] || continue
  echo "$path $version" >> "$inventory"
  dest="$out/$path"
  mkdir -p "$dest"
  found=0
  for file in "$dir"/*; do
    [ -f "$file" ] || continue
    if [[ $(basename "$file") =~ $licence_pattern ]]; then
      cp "$file" "$dest/"
      found=1
    fi
  done
  if [ "$found" -eq 0 ]; then
    echo "no licence or notice file at the root of $path $version ($dir)" >&2
    missing=1
  fi
done <<< "$modules"

exit "$missing"
