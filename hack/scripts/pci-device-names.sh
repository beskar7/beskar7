#!/usr/bin/env bash
# Print candidate PCI label entries from pci.ids.
#
# Usage: hack/scripts/pci-device-names.sh [--vendor VENDOR] [--filter REGEX]
#        [--families FILE] [--file PATH | --url [--refresh]]
#
# Prints one tab-separated line per device: vendorID-deviceID, a label, and the
# device name from pci.ids. Without --families the label is a suggested slug.
# With --families the label comes from the first matching pattern in FILE
# (label<TAB>lowercase ERE per line, !vendorID-deviceID lines exclude an ID)
# and non-matching devices are skipped.
# pci.ids does not identify PCI classes, so confirm class 03 or 12 before
# adding an entry.
set -euo pipefail

default_ids_file=/usr/share/hwdata/pci.ids
url=${PCI_IDS_URL:-https://pci-ids.ucw.cz/v2.2/pci.ids.gz}
cache=${XDG_CACHE_HOME:-$HOME/.cache}/beskar7/pci.ids
vendor=10de
filter=
families=
use_url=0
refresh=0
ids_file=

usage() {
  cat <<'USAGE'
usage: hack/scripts/pci-device-names.sh [--vendor VENDOR] [--filter REGEX] [--families FILE] [--file PATH | --url [--refresh]]

  --vendor VENDOR   four-digit lowercase hex vendor ID (default: 10de, NVIDIA)
  --filter REGEX    case-insensitive extended regex matched against the device name
  --families FILE   map matching device names to labels from label<TAB>regex lines in FILE
  --file PATH       read a local pci.ids (default: /usr/share/hwdata/pci.ids)
  --url             download pci.ids from pci-ids.ucw.cz instead of reading a local file
  --refresh         download pci.ids again when using --url even when cached

Set PCI_IDS_URL to change the download URL.
USAGE
}

while [ "$#" -gt 0 ]; do
  case "$1" in
    --vendor)
      if [ "$#" -lt 2 ]; then
        usage >&2
        exit 2
      fi
      vendor=$2
      shift 2
      ;;
    --filter)
      if [ "$#" -lt 2 ]; then
        usage >&2
        exit 2
      fi
      filter=$2
      shift 2
      ;;
    --families)
      if [ "$#" -lt 2 ]; then
        usage >&2
        exit 2
      fi
      families=$2
      shift 2
      ;;
    --refresh)
      refresh=1
      shift
      ;;
    --url)
      use_url=1
      shift
      ;;
    --file)
      if [ "$#" -lt 2 ]; then
        usage >&2
        exit 2
      fi
      ids_file=$2
      shift 2
      ;;
    -h|--help)
      usage
      exit 0
      ;;
    *)
      echo "unknown argument: $1" >&2
      usage >&2
      exit 2
      ;;
  esac
done

vendor=$(printf '%s' "$vendor" | tr '[:upper:]' '[:lower:]')
if [[ ! "$vendor" =~ ^[0-9a-f]{4}$ ]]; then
  echo "--vendor must be four hex digits, got: $vendor" >&2
  exit 2
fi

if [ -n "$families" ] && [ ! -s "$families" ]; then
  echo "families file not found: $families" >&2
  exit 2
fi

if [ "$use_url" -eq 1 ] && [ -n "$ids_file" ]; then
  echo "--url and --file cannot be used together" >&2
  exit 2
fi

if [ "$use_url" -eq 1 ]; then
  if [ "$refresh" -eq 1 ] || [ ! -s "$cache" ]; then
    mkdir -p "$(dirname "$cache")"
    tmp=$(mktemp)
    trap 'rm -f "$tmp" "${cache}.tmp"' EXIT
    curl -fsSL "$url" -o "$tmp"
    if gzip -t "$tmp" 2>/dev/null; then
      gzip -dc "$tmp" > "${cache}.tmp"
    else
      cp "$tmp" "${cache}.tmp"
    fi
    mv "${cache}.tmp" "$cache"
    rm -f "$tmp"
    trap - EXIT
  fi
  ids_file=$cache
else
  ids_file=${ids_file:-$default_ids_file}
  if [ ! -s "$ids_file" ]; then
    echo "pci.ids not found: $ids_file (pass --file PATH or --url)" >&2
    exit 2
  fi
fi

awk -v vendor="$vendor" -v filter="$filter" -v families="$families" '
BEGIN {
  n = 0
  if (families != "") {
    while ((getline line < families) > 0) {
      if (line == "" || substr(line, 1, 1) == "#") {
        continue
      }
      if (substr(line, 1, 1) == "!") {
        excluded[substr(line, 2)] = 1
        continue
      }
      split(line, parts, "\t")
      if (parts[1] == "" || parts[2] == "") {
        continue
      }
      labels[++n] = parts[1]
      patterns[n] = tolower(parts[2])
    }
    close(families)
  }
}
/^C [0-9a-fA-F]{2}  / { current = ""; next }
/^[0-9a-fA-F]{4}  / { current = tolower(substr($0, 1, 4)); next }
current == vendor && /^\t[0-9a-fA-F]{4}  / {
  id = tolower(substr($0, 2, 4))
  if ((vendor "-" id) in excluded) {
    next
  }
  name = substr($0, 8)
  sub(/[[:space:]]+$/, "", name)
  lname = tolower(name)
  if (filter != "" && lname !~ tolower(filter)) {
    next
  }
  if (families == "") {
    slug = lname
    gsub(/[^a-z0-9]+/, "-", slug)
    sub(/^-+/, "", slug)
    sub(/-+$/, "", slug)
    if (length(slug) > 63) {
      slug = substr(slug, 1, 63)
    }
    sub(/-+$/, "", slug)
    if (slug == "") {
      next
    }
    print vendor "-" id "\t" slug "\t" name
    next
  }
  matched = ""
  for (i = 1; i <= n; i++) {
    if (lname ~ patterns[i]) {
      matched = labels[i]
      break
    }
  }
  if (matched == "") {
    next
  }
  print vendor "-" id "\t" matched "\t" name
}
' "$ids_file"
