#!/usr/bin/env bash
set -euo pipefail

SCRIPT_DIR="$(cd "$(dirname "$0")" && pwd)"
VERSION=$(cat "$SCRIPT_DIR/VERSION")
BINARY="onwatch"
DARWIN_FULL_TAGS="menubar,desktop,production"
# Linux/Windows tray is pure Go (fyne.io/systray over D-Bus / Win32), so the
# menubar tag needs no cgo there and keeps static cross-compilation intact.
DESKTOP_TAGS="menubar"
DARWIN_CGO_LDFLAGS="-framework UniformTypeIdentifiers -Wl,-no_warn_duplicate_libraries"

# --- Colors ---
RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
CYAN='\033[0;36m'
BOLD='\033[1m'
NC='\033[0m'

info()    { echo -e "${CYAN}${BOLD}==> $1${NC}"; }
success() { echo -e "${GREEN}${BOLD}==> $1${NC}"; }
error()   { echo -e "${RED}${BOLD}==> ERROR: $1${NC}" >&2; }
warn()    { echo -e "${YELLOW}${BOLD}==> $1${NC}"; }

# --- Usage ---
usage() {
    cat <<EOF
${BOLD}onWatch v${VERSION} -- Project Management Script${NC}

${CYAN}USAGE:${NC}
    ./app.sh [FLAGS...]

${CYAN}FLAGS:${NC}
    --build,   -b                  Build production binary (macOS includes menubar support)
    --test,    -t                  Run Go tests with race detection and coverage
    --test-frontend                Run the dashboard JS tests (vitest; needs node >= 22.12)
    --smoke,   -s                  Quick validation: vet + build check + short tests
    --generate, -g                 Rebuild internal/web/static/app.js from internal/web/frontend/
                                   (--build, --run, --smoke and --release do this too;
                                   build, run and smoke fall back to the committed bundle if it fails)
    --run,     -r                  Build and run in debug mode (foreground)
    --release                      Run tests, then build release binaries
    --clean,   -c                  Remove binary, coverage files, dist/, test cache
    --stop                         Stop a running instance (native or Docker)
    --docker                       Docker mode: --build/--run/--clean/--stop use Docker
    --deps,    -d, --install,
               --dependencies,
               --requirements      Install dependencies (Go, git) for your OS
    --help,    -h                  Show this help message

${CYAN}EXAMPLES:${NC}
    ./app.sh --build               # Build production binary
    ./app.sh --test                # Run Go test suite
    ./app.sh --test-frontend       # Run the dashboard JS tests (opt-in)
    ./app.sh --smoke               # Quick pre-commit check
    ./app.sh --generate            # Rebuild the dashboard JS bundle after editing frontend/
    ./app.sh --clean --build --run  # Clean, rebuild, and run
    ./app.sh --deps --build --test  # Install deps, build, test
    ./app.sh --release              # Full release build (5 platforms)
    ./app.sh --docker --build      # Build Docker image
    ./app.sh --docker --run        # Build image and start container
    ./app.sh --docker --stop       # Stop running container
    ./app.sh --docker --clean      # Remove container and image

${CYAN}NOTES:${NC}
    Flags can be combined. Execution order is always:
    deps -> clean -> generate -> build -> test -> test-frontend -> smoke -> release -> run
    With --docker, build/run/clean/stop operate on Docker instead of native Go.
EOF
}

# --- Flag parsing ---
DO_DEPS=false
DO_CLEAN=false
DO_GENERATE=false
# GENERATE_REQUIRED: only an explicit --generate or --release must regenerate
# the bundle. Build, run and smoke fall back to the committed one.
GENERATE_REQUIRED=false
DO_BUILD=false
DO_TEST=false
DO_TEST_FRONTEND=false
DO_SMOKE=false
DO_RELEASE=false
DO_RUN=false
DO_STOP=false
DO_DOCKER=false

if [[ $# -eq 0 ]]; then
    usage
    exit 0
fi

# Build, run, smoke and release embed static/app.js, so they also set
# DO_GENERATE and never ship a stale bundle.
for arg in "$@"; do
    case "$arg" in
        --generate|-g)
            DO_GENERATE=true
            GENERATE_REQUIRED=true ;;
        --build|-b)
            DO_BUILD=true
            DO_GENERATE=true ;;
        --test|-t)
            DO_TEST=true ;;
        --test-frontend)
            DO_TEST_FRONTEND=true ;;
        --smoke|-s)
            DO_SMOKE=true
            DO_GENERATE=true ;;
        --run|-r)
            DO_RUN=true
            DO_GENERATE=true ;;
        --release)
            DO_RELEASE=true
            DO_GENERATE=true
            GENERATE_REQUIRED=true ;;
        --clean|-c)
            DO_CLEAN=true ;;
        --stop)
            DO_STOP=true ;;
        --docker)
            DO_DOCKER=true ;;
        --deps|-d|--install|--dependencies|--requirements)
            DO_DEPS=true ;;
        --help|-h)
            usage
            exit 0 ;;
        *)
            error "Unknown flag: $arg"
            echo ""
            usage
            exit 1 ;;
    esac
done

# --- Step functions ---

do_deps() {
    info "Installing dependencies..."
    if [[ "$(uname)" == "Darwin" ]]; then
        info "Detected macOS -- using Homebrew"
        if ! command -v brew &>/dev/null; then
            error "Homebrew not found. Install from https://brew.sh"
            exit 1
        fi
        if ! command -v go &>/dev/null; then
            info "Installing Go..."
            brew install go
        else
            success "Go already installed: $(go version)"
        fi
        if ! command -v git &>/dev/null; then
            info "Installing git..."
            brew install git
        else
            success "git already installed: $(git --version)"
        fi
    elif [[ -f /etc/debian_version ]]; then
        info "Detected Debian/Ubuntu -- using apt"
        sudo apt-get update -qq
        if ! command -v go &>/dev/null; then
            info "Installing Go..."
            sudo apt-get install -y golang
        else
            success "Go already installed: $(go version)"
        fi
        if ! command -v git &>/dev/null; then
            info "Installing git..."
            sudo apt-get install -y git
        else
            success "git already installed: $(git --version)"
        fi
    elif [[ -f /etc/redhat-release ]] || [[ -f /etc/fedora-release ]]; then
        info "Detected Fedora/RHEL -- using dnf"
        if ! command -v go &>/dev/null; then
            info "Installing Go..."
            sudo dnf install -y golang
        else
            success "Go already installed: $(go version)"
        fi
        if ! command -v git &>/dev/null; then
            info "Installing git..."
            sudo dnf install -y git
        else
            success "git already installed: $(git --version)"
        fi
    else
        error "Unsupported OS. Please install Go and git manually."
        exit 1
    fi
    success "Dependencies ready."
}

do_clean() {
    info "Cleaning build artifacts..."
    rm -f "$SCRIPT_DIR/$BINARY"
    rm -f "$SCRIPT_DIR/coverage.out" "$SCRIPT_DIR/coverage.html"
    rm -rf "$SCRIPT_DIR/dist/"
    go clean -testcache
    success "Clean complete."
}

# static/app.js is generated from internal/web/frontend/ by esbuild (a Go tool
# dependency) and committed, so a plain `go build` works too.
#
# When regenerating fails (offline with an empty module cache, say) and the
# bundle was only needed for a build, run or smoke check, the committed
# static/app.js is used instead, restored first in case esbuild left it half
# written. An explicit --generate or --release still fails.
do_generate() {
    info "Bundling dashboard JS (go generate ./internal/web)..."
    local bundle="$SCRIPT_DIR/internal/web/static/app.js"
    local backup=""
    if [[ -f "$bundle" ]]; then
        backup=$(mktemp)
        cp "$bundle" "$backup"
    fi
    if (cd "$SCRIPT_DIR" && go generate ./internal/web); then
        [[ -n "$backup" ]] && rm -f "$backup"
        return 0
    fi
    if $GENERATE_REQUIRED || [[ -z "$backup" ]]; then
        [[ -n "$backup" ]] && { cp "$backup" "$bundle"; rm -f "$backup"; }
        error "go generate ./internal/web failed."
        return 1
    fi
    if ! git -C "$SCRIPT_DIR" diff --quiet HEAD -- internal/web/frontend ||
       [[ -n "$(git -C "$SCRIPT_DIR" ls-files --others --exclude-standard -- internal/web/frontend)" ]]; then
        cp "$backup" "$bundle"
        rm -f "$backup"
        error "Bundle fallback refused: frontend sources differ from HEAD, or not a git checkout."
        return 1
    fi
    cp "$backup" "$bundle"
    rm -f "$backup"
    warn "go generate ./internal/web failed; building with the committed internal/web/static/app.js."
    warn "Frontend sources are unchanged. Run ./app.sh --generate once the module cache or network is back."
}

do_build() {
    info "Building onWatch v${VERSION}..."
    build_native_binary "$SCRIPT_DIR/$BINARY"
    success "Built ./$BINARY ($(du -h "$BINARY" | cut -f1 | xargs))"
}

build_native_binary() {
    local output="$1"
    cd "$SCRIPT_DIR"

    if [[ "$(uname)" == "Darwin" ]]; then
        CGO_ENABLED=1 CGO_LDFLAGS="$DARWIN_CGO_LDFLAGS" go build \
            -tags "$DARWIN_FULL_TAGS" \
            -ldflags="-s -w -X main.version=$VERSION" \
            -o "$output" ./cmd/onwatch
        # macOS taskgated kills unsigned pages (SIGKILL Code Signature Invalid).
        # Re-apply an ad-hoc signature after the Go linker strip.
        if command -v codesign >/dev/null 2>&1; then
            codesign --force --sign - --identifier com.onllm.onwatch "$output" >/dev/null 2>&1 || true
        fi
        return
    fi

    go build \
        -tags "$DESKTOP_TAGS" \
        -ldflags="-s -w -X main.version=$VERSION" \
        -o "$output" ./cmd/onwatch
}

build_darwin() {
    cd "$SCRIPT_DIR"
    if [[ "$(uname)" != "Darwin" ]]; then
        error "macOS menubar builds require a macOS host"
        return 1
    fi

    mkdir -p "$SCRIPT_DIR/dist"
    for arch in arm64 amd64; do
        local output="dist/onwatch-darwin-${arch}"
        info "Building ${output}..."
        CGO_ENABLED=1 CGO_LDFLAGS="$DARWIN_CGO_LDFLAGS" GOOS=darwin GOARCH="$arch" go build \
            -tags "$DARWIN_FULL_TAGS" \
            -ldflags="-s -w -X main.version=$VERSION" \
            -o "$SCRIPT_DIR/$output" ./cmd/onwatch
    done

    success "Built macOS binaries in dist/"
}

do_test() {
    info "Running Go tests with race detection and coverage..."
    cd "$SCRIPT_DIR"
    # Default Go timeout (10m) is too short for ./internal/web under -race.
    # CI uses 15m; local/full-module runs need a little more headroom.
    go test -race -cover -count=1 -timeout 20m ./...
    success "All Go tests passed."
    info "Dashboard JS tests are opt-in: run ./app.sh --test-frontend (needs node >= 22.12)."
}

# The dashboard JS (lint with biome, tests with vitest) lives in internal/web/frontend
# and is not Go. It is opt-in (--test-frontend, and do_release) because npm installs
# and runs packages as the invoking user, with access to the Keychain, ~/.claude and
# provider API keys; --test must stay Go only. This path is deliberate, so a
# missing or too-old node is an error rather than a silent skip. The node check
# also rejects a node that does not run (e.g. a mise shim with no version set).
do_js_test() {
    local frontend="$SCRIPT_DIR/internal/web/frontend"
    local node_ok='const [major, minor] = process.versions.node.split(".").map(Number); process.exit(major > 22 || (major === 22 && minor >= 12) ? 0 : 1)'

    if ! command -v npm &>/dev/null || ! command -v node &>/dev/null; then
        error "The dashboard JS lint and tests need npm and node >= 22.12, but one is missing."
        return 1
    fi
    if ! node -e "$node_ok" 2>/dev/null; then
        error "The dashboard JS lint and tests need node >= 22.12 (found $(node --version 2>/dev/null || echo unknown))."
        return 1
    fi

    # npm ci wipes node_modules, so only run it when the lockfile is newer than the last install.
    # --ignore-scripts (also set in internal/web/frontend/.npmrc) keeps install
    # scripts from running on the developer's machine.
    if [[ "$frontend/package-lock.json" -nt "$frontend/node_modules/.package-lock.json" ]]; then
        npm --prefix "$frontend" ci --ignore-scripts
    fi

    info "Running dashboard JS lint (biome)..."
    npm --prefix "$frontend" run lint

    info "Running dashboard JS tests (vitest)..."
    npm --prefix "$frontend" test
}

do_smoke() {
    info "Running smoke checks..."
    cd "$SCRIPT_DIR"

    info "  go vet ./..."
    go vet ./...

    info "  Build check..."
    build_native_binary /dev/null

    info "  Short tests..."
    go test -short -count=1 ./...

    success "Smoke checks passed."
}

do_release() {
    info "Running tests before release..."
    cd "$SCRIPT_DIR"
    go test -race -cover -count=1 -timeout 20m ./...
    # A release is a deliberate, CI-like path, so run the dashboard JS tests too.
    # They need node >= 22.12 and fail clearly if it is missing.
    do_js_test
    success "Tests passed."

    info "Building release artifacts for onWatch v${VERSION}..."
    mkdir -p "$SCRIPT_DIR/dist"

    if [[ "$(uname)" == "Darwin" ]]; then
        build_darwin
    else
        warn "Skipping macOS binaries on non-macOS host. Use macOS CI or a local macOS build host for menubar artifacts."
    fi

    local targets=(
        "linux:amd64:"
        "linux:arm64:"
        "windows:amd64:.exe"
        "windows:arm64:.exe"
    )

    for target in "${targets[@]}"; do
        IFS=':' read -r os arch ext <<< "$target"
        local output="dist/onwatch-${os}-${arch}${ext}"
        info "  Building ${output}..."
        CGO_ENABLED=0 GOOS="$os" GOARCH="$arch" go build \
            -tags "$DESKTOP_TAGS" \
            -ldflags="-s -w -X main.version=$VERSION" \
            -o "$SCRIPT_DIR/$output" ./cmd/onwatch
    done

    success "Release build complete. Binaries in dist/:"
    ls -lh "$SCRIPT_DIR/dist/"
}

do_run() {
    info "Building and running onWatch v${VERSION} in debug mode..."
    do_build
    info "Starting ./onwatch --debug"
    exec "$SCRIPT_DIR/$BINARY" --debug
}

do_stop() {
    info "Stopping onWatch..."
    if [[ -f "$SCRIPT_DIR/$BINARY" ]]; then
        "$SCRIPT_DIR/$BINARY" stop && success "Stopped." || warn "No running instance found."
    else
        warn "Binary not found. Build first with --build."
    fi
}

# --- Docker functions ---

docker_ensure() {
    if ! command -v docker &>/dev/null; then
        error "Docker not found. Install from https://docs.docker.com/get-docker/"
        exit 1
    fi
    if ! docker info &>/dev/null 2>&1; then
        error "Docker daemon is not running."
        exit 1
    fi
}

do_docker_build() {
    docker_ensure
    info "Building Docker image onwatch:${VERSION}..."
    docker build -t onwatch:latest \
        --build-arg VERSION="$VERSION" \
        --build-arg BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)" \
        "$SCRIPT_DIR"
    local size
    size=$(docker image ls onwatch:latest --format '{{.Size}}')
    success "Docker image built: onwatch:latest ($size)"
}

do_docker_run() {
    docker_ensure
    # Build if image doesn't exist
    if ! docker image inspect onwatch:latest &>/dev/null; then
        do_docker_build
    fi

    # Stop existing container if running
    docker rm -f onwatch 2>/dev/null || true

    # Create data dir
    mkdir -p "$SCRIPT_DIR/onwatch-data"

    # Build env-file arg
    local env_args=()
    if [[ -f "$SCRIPT_DIR/.env" ]]; then
        env_args=(--env-file "$SCRIPT_DIR/.env")
    else
        warn "No .env file found. Create one from .env.docker.example"
    fi

    info "Starting onWatch container..."
    docker run -d --name onwatch \
        -p "${ONWATCH_PORT:-9211}:9211" \
        -v "$SCRIPT_DIR/onwatch-data:/data" \
        "${env_args[@]}" \
        --restart unless-stopped \
        --memory 64m \
        onwatch:latest

    success "Container started. Dashboard: http://localhost:${ONWATCH_PORT:-9211}"
    info "  Logs:  docker logs -f onwatch"
    info "  Stop:  ./app.sh --docker --stop"
}

do_docker_stop() {
    docker_ensure
    info "Stopping onWatch container..."
    if docker stop onwatch 2>/dev/null; then
        docker rm onwatch 2>/dev/null || true
        success "Container stopped and removed."
    else
        warn "No running container named 'onwatch' found."
    fi
}

do_docker_clean() {
    docker_ensure
    info "Cleaning Docker resources..."
    docker rm -f onwatch 2>/dev/null && info "  Removed container: onwatch" || true
    docker rmi onwatch:latest 2>/dev/null && info "  Removed image: onwatch:latest" || true
    success "Docker clean complete."
}

# --- Execute in order: deps -> clean -> generate -> build -> test -> test-frontend -> smoke -> release -> run/stop ---

if $DO_DOCKER; then
    $DO_DEPS    && do_deps
    $DO_CLEAN   && do_docker_clean
    $DO_BUILD   && do_docker_build
    $DO_TEST    && do_test
    $DO_TEST_FRONTEND && do_js_test
    $DO_SMOKE   && do_docker_build
    $DO_RELEASE && { warn "Release builds native binaries, not Docker images. Skipping."; }
    $DO_STOP    && do_docker_stop
    $DO_RUN     && do_docker_run
else
    $DO_DEPS    && do_deps
    $DO_CLEAN   && do_clean
    $DO_GENERATE && do_generate
    $DO_BUILD   && do_build
    $DO_TEST    && do_test
    $DO_TEST_FRONTEND && do_js_test
    $DO_SMOKE   && do_smoke
    $DO_RELEASE && do_release
    $DO_STOP    && do_stop
    $DO_RUN     && do_run
fi

exit 0
