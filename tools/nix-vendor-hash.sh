#!/usr/bin/env bash
# Prints the vendorHash that flake.nix needs for the current go.mod and go.sum,
# without nix installed: it runs nix in a throwaway container (podman or docker).
#
#   tools/nix-vendor-hash.sh           print the hash
#   tools/nix-vendor-hash.sh --write   also write it into flake.nix
#
# Progress goes to stderr and the hash alone to stdout, so
# `hash=$(tools/nix-vendor-hash.sh)` works.
#
# Environment:
#   CONTAINER_RUNTIME  podman or docker (default: the first one that is running)
#   NIX_IMAGE          image that provides nix (default: nixos/nix 2.36.0, pinned
#                      by digest)
#   NIX_VOLUME         named volume holding /nix, so a rerun reuses the downloads
#                      (default: onwatch-nix-store)
#
# Runs on macOS's bash 3.2 and BSD sed as well as on Linux.
set -euo pipefail

write=false
case "${1:-}" in
  "") ;;
  --write) write=true ;;
  *) echo "usage: ${0##*/} [--write]" >&2; exit 2 ;;
esac

root=$(git rev-parse --show-toplevel)
runtime=${CONTAINER_RUNTIME:-}
if [ -z "$runtime" ]; then
  # Installed is not enough: a podman machine or docker daemon that is not
  # running fails every command, so take the first one that answers.
  for candidate in podman docker; do
    if command -v "$candidate" >/dev/null 2>&1 && "$candidate" info >/dev/null 2>&1; then
      runtime=$candidate
      break
    fi
  done
fi
if [ -z "$runtime" ]; then
  echo "need a running podman or docker (or set CONTAINER_RUNTIME)" >&2
  exit 1
fi
image=${NIX_IMAGE:-docker.io/nixos/nix:2.36.0@sha256:746280551ddc1c72177d1a597c05eacac86dfaa18d5d649bf86411278bcd5470}
volume=${NIX_VOLUME:-onwatch-nix-store}

# nix's placeholder hash. A fixed-output derivation is named by its declared
# hash, so with the real one a persistent /nix store that built it before
# (same VERSION, older go.sum) reports success and never prints "got:".
fake_hash="sha256-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="

# set_vendor_hash FILE HASH rewrites vendorHash in FILE through a temp file:
# BSD sed (macOS) has no GNU-style `sed -i`.
set_vendor_hash() {
  local file=$1 hash=$2 tmp
  tmp=$(mktemp "$file.XXXXXX")
  cp -p "$file" "$tmp" # keep the file mode
  sed "s|vendorHash = \"sha256-[^\"]*\"|vendorHash = \"$hash\"|" "$file" >"$tmp" || { rm -f "$tmp"; return 1; }
  mv "$tmp" "$file"
}

# A flake in a git repo only sees tracked files, so a new file would be missing
# until it is committed. Staging a copy and building it as a path: flake sees
# the working tree as it is, tracked or not, minus anything gitignored.
stage=$(mktemp -d)
log=$(mktemp)
trap 'rm -rf "$stage" "$log"' EXIT
# A tracked file deleted from the working tree is still listed, and tar stops
# on a missing path, so only paths that exist are passed on.
(
  cd "$root"
  git ls-files -co --exclude-standard -z | while IFS= read -r -d '' path; do
    if [ -e "$path" ] || [ -L "$path" ]; then printf '%s\0' "$path"; fi
  done | tar --null -T - -cf -
) | tar -xf - -C "$stage"
set_vendor_hash "$stage/flake.nix" "$fake_hash"
current=$(sed -n 's/.*vendorHash = "\(sha256-[^"]*\)".*/\1/p' "$root/flake.nix" | head -n 1)

# podman errors on an existing volume where docker does not, so check first.
"$runtime" volume inspect "$volume" >/dev/null 2>&1 || "$runtime" volume create "$volume" >/dev/null

# Building only the vendor derivation (goModules) is enough: its hash check
# fails with the hash we want, and nothing is compiled. sandbox=false because
# nix's build sandbox needs privileges a rootless container does not have.
status=0
"$runtime" run --rm \
  -v "$volume":/nix \
  -v "$stage":/src:ro,Z \
  "$image" \
  nix --extra-experimental-features 'nix-command flakes' \
      --option sandbox false \
      build 'path:/src#onwatch.goModules' --no-link 2>&1 | tee "$log" >&2 || status=$?

got=$(sed -n 's/^ *got: *\(sha256-[A-Za-z0-9+\/=]*\).*/\1/p' "$log" | head -n 1)
if [ -z "$got" ]; then
  # The staged flake has the placeholder hash, so nix always reports the real
  # one; no hash means nix failed for some other reason.
  echo "nix failed without reporting a hash (exit $status); see the output above" >&2
  exit 1
fi
if [ "$got" = "$current" ]; then
  echo "vendorHash in flake.nix is already up to date" >&2
elif $write; then
  set_vendor_hash "$root/flake.nix" "$got"
  echo "updated vendorHash in flake.nix" >&2
else
  echo "flake.nix has $current; run with --write to update it" >&2
fi
echo "$got"
