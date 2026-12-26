#!/bin/sh
set -eu

binary=$1
toolchain=$2
goos=$3
goarch=$4
tusk=$5
revision=$6

# Capture first so an unreadable binary or failed go command cannot pass awk.
stamp=$(GOWORK=off "${GO:-go}" version -m "$binary")
if ! printf '%s\n' "$stamp" | awk \
  -v toolchain="$toolchain" -v os="$goos" -v arch="$goarch" \
  -v tusk="$tusk" -v revision="$revision" '
    NR == 1 { go_version = $NF }
    $1 == "dep" && $2 == "github.com/ayanozturk/tusk" { tusk_version = $3 }
    $1 == "=>" { replaced = 1 }
    $1 == "build" && $2 == "GOOS=" os { target_os = 1 }
    $1 == "build" && $2 == "GOARCH=" arch { target_arch = 1 }
    $1 == "build" && $2 == "vcs.revision=" revision { exact_revision = 1 }
    $1 == "build" && $2 == "vcs.modified=false" { clean = 1 }
    END {
      exit !(go_version == toolchain && tusk_version == tusk && !replaced &&
             target_os && target_arch && (!length(revision) || (exact_revision && clean)))
    }
  '; then
    printf 'ERROR: unexpected Go build metadata in %s.\n%s\n' "$binary" "$stamp" >&2
    exit 1
fi
printf '    Verified %s: %s, %s/%s, Tusk %s\n' "$binary" "$toolchain" "$goos" "$goarch" "$tusk"
