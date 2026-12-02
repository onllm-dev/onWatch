#!/usr/bin/env bash
# tools/nix-vendor-hash.sh test suite.
#
# Runs the script in a throwaway git repo with fake podman/docker on PATH, so
# no container or nix ever runs. The fake runtime acts like nix building the
# vendor derivation: when the staged flake.nix holds nix's fake hash it
# reports the real one ("got:"), and when it holds any other hash it prints
# nothing, as a persistent /nix store that already built that derivation does.
#
# On macOS the script runs under /bin/bash (3.2) and BSD sed.
# Usage: bash tests/test_nix_vendor_hash.sh
set -uo pipefail

SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
TOOL="${SCRIPT_DIR}/../tools/nix-vendor-hash.sh"
BASH_BIN=bash
[ -x /bin/bash ] && BASH_BIN=/bin/bash
PASS=0
FAIL=0

pass() { PASS=$((PASS + 1)); echo "  ok   $1"; }
fail() { FAIL=$((FAIL + 1)); echo "  FAIL $1"; }

OLD="sha256-OLDOLDOLDOLDOLDOLDOLDOLDOLDOLDOLDOLDOLDOLD0="
NEW="sha256-NEWNEWNEWNEWNEWNEWNEWNEWNEWNEWNEWNEWNEWNEW0="
FAKE="sha256-AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA="

# setup builds a repo whose flake.nix holds $1 as vendorHash, with a tracked
# file deleted from the working tree, and fake runtimes: podman is installed
# but not running (`podman info` fails), docker works. FAKE_NIX picks what the
# fake nix does: hash (default) or error.
setup() {
    WORK=$(mktemp -d)
    REPO="$WORK/repo"
    mkdir -p "$REPO/tools" "$WORK/bin"
    cp "$TOOL" "$REPO/tools/nix-vendor-hash.sh"
    cat > "$REPO/flake.nix" <<EOF
{
  outputs = { self }: {
    vendorHash = "$1";
  };
}
EOF
    echo "example.com/mod v1.0.0 h1:abc=" > "$REPO/go.sum"
    echo "gone" > "$REPO/gone.txt"
    (cd "$REPO" && git init -q && git add -A &&
        git -c user.name=t -c user.email=t@example.com commit -qm init && rm gone.txt)

    cat > "$WORK/bin/podman" <<EOF
#!/bin/sh
echo "podman \$*" >> "$WORK/calls"
[ "\$1" = info ] && exit 125
exit 1
EOF
    cat > "$WORK/bin/docker" <<EOF
#!/bin/sh
echo "docker \$1" >> "$WORK/calls"
case "\$1" in
  info|volume) exit 0 ;;
  run)
    stage=""; prev=""
    for a in "\$@"; do
      if [ "\$prev" = "-v" ]; then
        case "\$a" in *:/src:ro,Z) stage=\${a%:/src:ro,Z} ;; esac
      fi
      prev=\$a
    done
    (cd "\$stage" && find . -type f | sort) > "$WORK/staged"
    if [ "\${FAKE_NIX:-hash}" = error ]; then
      echo "error: cannot connect to the daemon" >&2; exit 1
    fi
    if grep -q '$FAKE' "\$stage/flake.nix"; then
      echo "error: hash mismatch in fixed-output derivation" >&2
      echo "         specified: $FAKE" >&2
      echo "            got:    $NEW" >&2
      exit 1
    fi
    exit 0 ;;
esac
exit 0
EOF
    chmod +x "$WORK/bin/podman" "$WORK/bin/docker"
}

teardown() { rm -rf "$WORK"; }

run_tool() {
    (cd "$REPO" && PATH="$WORK/bin:$PATH" CONTAINER_RUNTIME= "$BASH_BIN" tools/nix-vendor-hash.sh "$@") \
        >"$WORK/stdout" 2>"$WORK/stderr"
}

echo "nix-vendor-hash.sh ($("$BASH_BIN" -c 'echo bash $BASH_VERSION'))"

# A go.sum change with no VERSION bump: the store already built the old
# derivation, so only the fake hash makes nix report the real one.
setup "$OLD"
if run_tool && [ "$(cat "$WORK/stdout")" = "$NEW" ] && ! grep -q "already up to date" "$WORK/stderr"; then
    pass "reports the real hash even when the store has the old derivation"
else
    fail "reports the real hash (stdout: $(cat "$WORK/stdout"))"; cat "$WORK/stderr"
fi
if grep -q "^docker run" "$WORK/calls" && ! grep -q "^podman run" "$WORK/calls"; then
    pass "skips a runtime whose info fails"
else
    fail "skips a runtime whose info fails"; cat "$WORK/calls"
fi
if [ -f "$WORK/staged" ] && ! grep -q "gone.txt" "$WORK/staged" && grep -q "./go.sum" "$WORK/staged"; then
    pass "stages the tree without tracked-but-deleted files"
else
    fail "stages the tree without tracked-but-deleted files"; cat "$WORK/staged" 2>/dev/null
fi
if grep -q "$OLD" "$REPO/flake.nix"; then
    pass "without --write the repo flake.nix is untouched"
else
    fail "without --write the repo flake.nix is untouched"
fi
teardown

# --write updates flake.nix (BSD sed on macOS) and leaves no temp file.
setup "$OLD"
if run_tool --write && grep -q "vendorHash = \"$NEW\";" "$REPO/flake.nix"; then
    pass "--write updates flake.nix"
else
    fail "--write updates flake.nix"; cat "$WORK/stderr"; cat "$REPO/flake.nix"
fi
if [ -z "$(cd "$REPO" && git status --porcelain --untracked-files=all | grep -v ' flake.nix$' | grep -v ' gone.txt$')" ]; then
    pass "--write leaves no stray files"
else
    fail "--write leaves no stray files"; (cd "$REPO" && git status --porcelain --untracked-files=all)
fi
teardown

# A flake.nix already holding the real hash is reported as up to date.
setup "$NEW"
if run_tool && [ "$(cat "$WORK/stdout")" = "$NEW" ] && grep -q "already up to date" "$WORK/stderr"; then
    pass "an up-to-date hash is reported as such"
else
    fail "an up-to-date hash is reported as such"; cat "$WORK/stderr"
fi
teardown

# nix failing without a hash is an error, not "up to date".
setup "$OLD"
if FAKE_NIX=error run_tool; then
    fail "a nix failure is reported as an error"; cat "$WORK/stderr"
else
    pass "a nix failure is reported as an error"
fi
teardown

echo ""
echo "passed: $PASS  failed: $FAIL"
[ "$FAIL" -eq 0 ]
