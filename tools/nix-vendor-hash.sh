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
#   CONTAINER_RUNTIME  podman or docker (default: whichever is installed)
#   NIX_IMAGE          image that provides nix (default: docker.io/nixos/nix:latest)
#   NIX_VOLUME         named volume holding /nix, so a rerun reuses the downloads
#                      (default: onwatch-nix-store)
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
  for candidate in podman docker; do
    if command -v "$candidate" >/dev/null 2>&1; then runtime=$candidate; break; fi
  done
fi
if [ -z "$runtime" ]; then
  echo "need podman or docker (or set CONTAINER_RUNTIME)" >&2
  exit 1
fi
image=${NIX_IMAGE:-docker.io/nixos/nix:latest}
volume=${NIX_VOLUME:-onwatch-nix-store}

# A flake in a git repo only sees tracked files, so a new file would be missing
# until it is committed. Staging a copy and building it as a path: flake sees
# the working tree as it is, tracked or not, minus anything gitignored.
stage=$(mktemp -d)
log=$(mktemp)
trap 'rm -rf "$stage" "$log"' EXIT
(cd "$root" && git ls-files -co --exclude-standard -z | tar --null -T - -cf -) | tar -xf - -C "$stage"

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
  # No mismatch reported: either flake.nix already has the right hash, or nix
  # failed for some other reason.
  if [ "$status" -ne 0 ]; then
    echo "nix failed without reporting a hash; see the output above" >&2
    exit 1
  fi
  got=$(sed -n 's/.*vendorHash = "\(sha256-[^"]*\)".*/\1/p' "$root/flake.nix" | head -n 1)
  echo "vendorHash in flake.nix is already up to date" >&2
elif $write; then
  sed -i "s|vendorHash = \"sha256-[^\"]*\"|vendorHash = \"$got\"|" "$root/flake.nix"
  echo "updated vendorHash in flake.nix" >&2
fi
echo "$got"
