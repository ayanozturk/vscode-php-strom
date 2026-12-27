#!/usr/bin/env bash
set -euo pipefail
export GOWORK=off
export LC_ALL=C

if [[ $# != 1 || ! -f $1 ]]; then
  echo "Usage: bash test/check-vsix-go-vulns.sh path/to/phpstrom.vsix" >&2
  exit 2
fi
vsix=$1
scratch=$(mktemp -d)
trap 'rm -rf -- "$scratch"' EXIT
database=https://vuln.go.dev

# Compare the complete archive manifest, retaining duplicates. Never execute
# archive members or scan a potentially different copy from the build folder.
for target in darwin-arm64 darwin-x64 linux-arm64 linux-x64 win32-arm64 win32-x64; do
  suffix=
  if [[ $target == win32-* ]]; then suffix=.exe; fi
  printf 'extension/bin/%s/%s%s\n' "$target" phpstrom "$suffix" "$target" tusk-mcp "$suffix"
done | sort > "$scratch/expected"
unzip -Z1 "$vsix" | awk '/^extension\/bin\// && !/\/$/' | sort > "$scratch/actual"
if ! diff -u "$scratch/expected" "$scratch/actual"; then
  echo "Unexpected, missing, or duplicate binaries in the release archive." >&2
  exit 1
fi

failed=0
scanned=0
while IFS= read -r member; do
  printf '\n==> Archive binary: %s\n' "$member"
  unzip -p "$vsix" "$member" > "$scratch/binary"
  test -s "$scratch/binary"
  if ! govulncheck -db "$database" -show version -mode binary "$scratch/binary"; then
    failed=1
  fi
  scanned=$((scanned + 1))
done < "$scratch/expected"

# The source scans cover call reachability in the runner's build configuration;
# each platform's binary result is checked separately and never ignored.
printf '\n==> Language server source\n'
if ! (cd server && govulncheck -db "$database" -show version .); then
  failed=1
fi
printf '\n==> MCP server source\n'
if ! (cd mcp && CGO_ENABLED=0 govulncheck -db "$database" -show version .); then
  failed=1
fi

if (( failed )); then
  echo "A Go security scan reported findings or could not complete." >&2
  exit 1
fi
printf '\nGo security gate passed: %d archived binaries and both host entry points.\n' "$scanned"
