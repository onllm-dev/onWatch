#!/usr/bin/env bash
# ═══════════════════════════════════════════════════════════════════════
# onWatch Installer
# Usage: curl -fsSL https://raw.githubusercontent.com/onllm-dev/onwatch/main/install.sh | bash
# ═══════════════════════════════════════════════════════════════════════
set -euo pipefail

INSTALL_DIR="${ONWATCH_INSTALL_DIR:-$HOME/.onwatch}"
BIN_DIR="${INSTALL_DIR}/bin"
REPO="onllm-dev/onwatch"
SERVICE_NAME="onwatch"
SYSTEMD_MODE="user"  # "user" or "system" — auto-detected at runtime
INSTALL_VERSION="latest"

# Collected during interactive setup, used by start_service
SETUP_USERNAME=""
SETUP_PASSWORD=""
SETUP_PORT=""

# ─── Colors ───────────────────────────────────────────────────────────
RED=$'\033[0;31m'; GREEN=$'\033[0;32m'; YELLOW=$'\033[1;33m'
BLUE=$'\033[0;34m'; CYAN=$'\033[0;36m'; BOLD=$'\033[1m'
DIM=$'\033[2m'; NC=$'\033[0m'

info()    { printf "  ${BLUE}info${NC}  %s\n" "$*"; }
ok()      { printf "  ${GREEN} ok ${NC}  %s\n" "$*"; }
warn()    { printf "  ${YELLOW}warn${NC}  %s\n" "$*"; }
fail()    { printf "  ${RED}fail${NC}  %b\n" "$*" >&2; exit 1; }

# ─── systemd Helpers ────────────────────────────────────────────────
# Wrappers that use --user or system-wide mode based on SYSTEMD_MODE
_systemctl() {
    if [[ "$SYSTEMD_MODE" == "system" ]]; then
        systemctl "$@"
    else
        systemctl --user "$@"
    fi
}

_journalctl() {
    if [[ "$SYSTEMD_MODE" == "system" ]]; then
        journalctl -u onwatch "$@"
    else
        journalctl --user -u onwatch "$@"
    fi
}

_sctl_cmd() {
    if [[ "$SYSTEMD_MODE" == "system" ]]; then
        echo "systemctl"
    else
        echo "systemctl --user"
    fi
}

_jctl_cmd() {
    if [[ "$SYSTEMD_MODE" == "system" ]]; then
        echo "journalctl -u onwatch"
    else
        echo "journalctl --user -u onwatch"
    fi
}

# ─── Input Helpers ──────────────────────────────────────────────────

# Generate a random 12-char alphanumeric password
# Reads a bounded 512 bytes (~124 alphanumerics expected) rather than piping
# the endless /dev/urandom through tr: when SIGPIPE is ignored (CI runners,
# Node-spawned terminals) BSD tr never exits after head closes the pipe.
generate_password() {
    local bytes
    bytes=$(head -c 512 /dev/urandom 2>/dev/null | LC_ALL=C tr -dc 'A-Za-z0-9' 2>/dev/null | head -c 12) || true
    printf '%s' "$bytes"
}

# Numbered menu, returns selection number
# Usage: choice=$(prompt_choice "Which provider?" "Synthetic only" "Z.ai only" "Both")
prompt_choice() {
    local prompt="$1"; shift
    local options=("$@")
    printf "\n  ${BOLD}%s${NC}\n" "$prompt" >&2
    for i in "${!options[@]}"; do
        printf "    ${CYAN}%d)${NC} %s\n" "$((i+1))" "${options[$i]}" >&2
    done
    while true; do
        printf "  ${BOLD}>${NC} " >&2
        if ! read -u 3 -r choice && [[ -z "$choice" ]]; then
            setup_input_ended
        fi
        if [[ "$choice" =~ ^[0-9]+$ ]] && (( choice >= 1 && choice <= ${#options[@]} )); then
            echo "$choice"
            return
        fi
        printf "  ${RED}Please enter 1-%d${NC}\n" "${#options[@]}" >&2
    done
}

# setup_input_ended stops a prompt that needs an answer when its input has
# ended (stdin closed or piped), instead of asking again forever. It runs in
# the prompt's command substitution, so the non-zero exit stops the installer
# through set -e.
setup_input_ended() {
    echo "" >&2
    fail "Setup input ended before every question was answered. Run the installer in a terminal."
}

# Read a secret value (no echo), show masked version, validate with callback
# Usage: prompt_secret "Synthetic API key" synthetic_key "starts_with_syn"
prompt_secret() {
    local prompt="$1" validation="$2"
    local value=""
    while true; do
        printf "  %s: " "$prompt" >&2
        if ! read -u 3 -rs value && [[ -z "$value" ]]; then
            setup_input_ended
        fi
        echo "" >&2
        # Drop a trailing CR from a Windows paste, then any spaces or tabs
        # around the value (read keeps spaces that sat before the CR).
        value="${value%$'\r'}"
        value="${value#"${value%%[![:space:]]*}"}"
        value="${value%"${value##*[![:space:]]}"}"
        if [[ -z "$value" ]]; then
            printf "  ${RED}Cannot be empty${NC}\n" >&2
            continue
        fi
        # Run validation. Call the function directly: building a command
        # string for eval would run any quotes or $(...) inside the pasted
        # secret as shell code.
        if "$validation" "$value"; then
            local masked
            if [[ ${#value} -gt 10 ]]; then
                masked="${value:0:6}...${value: -4}"
            else
                masked="${value:0:3}..."
            fi
            printf "  ${GREEN}✓${NC} ${DIM}%s${NC}\n" "$masked" >&2
            echo "$value"
            return
        fi
    done
}

# Prompt with a default value shown in brackets
# Usage: result=$(prompt_with_default "Dashboard port" "9211")
prompt_with_default() {
    local prompt="$1" default="$2"
    printf "  %s ${DIM}[%s]${NC}: " "$prompt" "$default" >&2
    read -u 3 -r value
    if [[ -z "$value" ]]; then
        echo "$default"
    else
        echo "$value"
    fi
}

# ─── Validation Helpers ─────────────────────────────────────────────

validate_synthetic_key() {
    local val="$1"
    if [[ "$val" == syn_* ]]; then
        return 0
    fi
    printf "  ${RED}Key must start with 'syn_'${NC}\n" >&2
    return 1
}

validate_ollama_key() {
    local val="$1"
    if [[ -n "$val" && "$val" != *[[:space:]]* ]]; then
        return 0
    fi
    printf "  ${RED}Key cannot be empty or contain whitespace${NC}\n" >&2
    return 1
}

# Zenmux Management API Keys are opaque single-line values.
validate_zenmux_key() {
    validate_ollama_key "$1"
}

# validate_token_whitespace refuses a token pasted with "Bearer " or with
# spaces inside it, which would never authenticate.
validate_token_whitespace() {
    local val="$1"
    local lower
    lower=$(printf '%s' "$val" | tr '[:upper:]' '[:lower:]')
    if [[ "$lower" == "bearer "* ]]; then
        printf "  ${RED}Paste the token alone, without the \"Bearer \" prefix.${NC}\n" >&2
        return 1
    fi
    if [[ "$val" == *[[:space:]]* ]]; then
        printf "  ${RED}The token contains spaces. Paste only the token itself.${NC}\n" >&2
        return 1
    fi
    return 0
}

# The Anthropic usage endpoint onWatch reads only accepts the Claude Code OAuth
# token. A Console API key (sk-ant-api...) can never work there (issue #161).
validate_anthropic_token() {
    local val="$1"
    validate_nonempty "$val" || return 1
    validate_token_whitespace "$val" || return 1
    if [[ "$val" == sk-ant-api* ]]; then
        printf "  ${RED}This is an Anthropic Console API key (sk-ant-api...). onWatch needs the Claude Code OAuth access token (sk-ant-oat...): log in with 'claude', or choose 'Show help' to find it.${NC}\n" >&2
        return 1
    fi
    return 0
}

# The ChatGPT usage endpoint only accepts the Codex OAuth access token. An
# OpenAI platform API key (sk-...) can never work there (issue #161).
validate_codex_token() {
    local val="$1"
    validate_nonempty "$val" || return 1
    validate_token_whitespace "$val" || return 1
    if [[ "$val" == sk-* ]]; then
        printf "  ${RED}This is an OpenAI API key (sk-...). onWatch needs the Codex OAuth access token from ~/.codex/auth.json: log in with 'codex', or choose 'Show help' to find it.${NC}\n" >&2
        return 1
    fi
    return 0
}

validate_nonempty() {
    local val="$1"
    if [[ -n "$val" ]]; then
        return 0
    fi
    printf "  ${RED}Cannot be empty${NC}\n" >&2
    return 1
}

validate_https_url() {
    local val="$1"
    if [[ "$val" == https://* ]]; then
        return 0
    fi
    printf "  ${RED}URL must start with 'https://'${NC}\n" >&2
    return 1
}

validate_port() {
    local val="$1"
    if [[ "$val" =~ ^[0-9]+$ ]] && (( val >= 1 && val <= 65535 )); then
        return 0
    fi
    printf "  ${RED}Must be a number between 1 and 65535${NC}\n" >&2
    return 1
}

validate_interval() {
    local val="$1"
    if [[ "$val" =~ ^[0-9]+$ ]] && (( val >= 10 && val <= 3600 )); then
        return 0
    fi
    printf "  ${RED}Must be a number between 10 and 3600${NC}\n" >&2
    return 1
}

print_usage() {
    cat <<EOF
Usage: install.sh [--version <tag>]

Options:
  --version <tag>     Download a specific release tag instead of latest
  --help              Show this help text
EOF
}

parse_args() {
    while [[ $# -gt 0 ]]; do
        case "$1" in
            --version)
                [[ $# -ge 2 ]] || fail "--version requires a release tag"
                INSTALL_VERSION="$2"
                shift 2
                ;;
            --help|-h)
                print_usage
                exit 0
                ;;
            *)
                fail "Unknown option: $1"
                ;;
        esac
    done
}

# ─── Detect Platform ─────────────────────────────────────────────────
detect_platform() {
    local os arch
    os="$(uname -s)"
    arch="$(uname -m)"

    case "$os" in
        Linux)   OS="linux" ;;
        Darwin)  OS="darwin" ;;
        MINGW*|MSYS*|CYGWIN*)
            fail "Windows detected. Use PowerShell installer instead:\n       irm https://raw.githubusercontent.com/onllm-dev/onwatch/main/install.ps1 | iex" ;;
        *) fail "Unsupported OS: $os (supported: Linux, macOS)" ;;
    esac

    case "$arch" in
        x86_64|amd64)   ARCH="amd64" ;;
        aarch64|arm64)  ARCH="arm64" ;;
        *) fail "Unsupported architecture: $arch (supported: x86_64, arm64)" ;;
    esac

    PLATFORM="${OS}-${ARCH}"
    resolve_asset_name
}

resolve_asset_name() {
    ASSET_NAME="onwatch-${PLATFORM}"
}

# ─── Migrate from SynTrack ──────────────────────────────────────────
migrate_from_syntrack() {
    local old_dir="$HOME/.syntrack"
    if [[ ! -d "$old_dir" ]]; then
        return
    fi

    info "Found existing SynTrack installation at ${old_dir}"
    info "Migrating to onWatch..."

    # Stop old service
    if [[ "$OS" == "linux" ]] && command -v systemctl &>/dev/null; then
        if [[ "$SYSTEMD_MODE" == "system" ]]; then
            systemctl stop syntrack 2>/dev/null || true
            systemctl disable syntrack 2>/dev/null || true
        else
            systemctl --user stop syntrack 2>/dev/null || true
            systemctl --user disable syntrack 2>/dev/null || true
        fi
    elif [[ -f "${old_dir}/bin/syntrack" ]]; then
        "${old_dir}/bin/syntrack" stop 2>/dev/null || true
        sleep 1
    fi

    # Create new directories
    mkdir -p "${INSTALL_DIR}" "${BIN_DIR}" "${INSTALL_DIR}/data"

    # Copy and transform .env (SYNTRACK_ -> ONWATCH_)
    # Also remove DB_PATH so the default (~/.onwatch/data/onwatch.db) takes effect
    if [[ -f "${old_dir}/.env" ]]; then
        sed -e 's/SYNTRACK_/ONWATCH_/g' -e '/^ONWATCH_DB_PATH=/d' -e '/^SYNTRACK_DB_PATH=/d' "${old_dir}/.env" > "${INSTALL_DIR}/.env"
        ok "Migrated .env (SYNTRACK_* -> ONWATCH_*, removed DB_PATH override)"
    fi

    # Move DB files (rename syntrack.db -> onwatch.db)
    for ext in "" "-journal" "-wal" "-shm"; do
        if [[ -f "${old_dir}/data/syntrack.db${ext}" ]]; then
            cp "${old_dir}/data/syntrack.db${ext}" "${INSTALL_DIR}/data/onwatch.db${ext}"
        elif [[ -f "${old_dir}/syntrack.db${ext}" ]]; then
            cp "${old_dir}/syntrack.db${ext}" "${INSTALL_DIR}/data/onwatch.db${ext}"
        fi
    done
    ok "Migrated database files (syntrack.db -> onwatch.db)"

    # Remove old systemd service
    if [[ "$OS" == "linux" ]] && command -v systemctl &>/dev/null; then
        if [[ "$SYSTEMD_MODE" == "system" ]]; then
            rm -f /etc/systemd/system/syntrack.service
            systemctl daemon-reload 2>/dev/null || true
        else
            rm -f "$HOME/.config/systemd/user/syntrack.service"
            systemctl --user daemon-reload 2>/dev/null || true
        fi
        ok "Removed old syntrack systemd service"
    fi

    # Clean PATH entries for .syntrack
    for rc_file in "$HOME/.zshrc" "$HOME/.bashrc" "$HOME/.bash_profile"; do
        if [[ -f "$rc_file" ]]; then
            # Remove lines containing .syntrack PATH export and the comment above it
            sed -i.bak '/# SynTrack/d; /\.syntrack/d' "$rc_file" 2>/dev/null || true
            rm -f "${rc_file}.bak"
        fi
    done

    # Remove old directory
    rm -rf "$old_dir"
    ok "Removed old SynTrack directory"

    echo ""
    printf "  ${GREEN}${BOLD}Migration complete: SynTrack -> onWatch${NC}\n"
    printf "  ${DIM}Old directory ${old_dir} has been removed${NC}\n"
    echo ""
}

# ─── Stop Existing Instance ──────────────────────────────────────────
stop_existing() {
    # macOS can replace the executable while it runs. Let service install
    # reload the job instead of asking an older CLI to stop its PID-file owner.
    if [[ "$OS" == "darwin" && -f "$HOME/Library/LaunchAgents/dev.onllm.onwatch.plist" ]]; then
        return 0
    fi
    if [[ -f "${BIN_DIR}/onwatch" ]]; then
        if [[ "$OS" == "linux" ]] && command -v systemctl &>/dev/null; then
            _systemctl stop onwatch 2>/dev/null || true
        else
            "${BIN_DIR}/onwatch" stop 2>/dev/null || true
        fi
        # Wait up to 5 seconds for the process to die.
        # On Linux, writing to a running binary returns ETXTBSY,
        # so we must ensure it's stopped before replacing.
        local waited=0
        while [[ $waited -lt 5 ]]; do
            # Check if any onwatch process is still running from BIN_DIR
            if ! pgrep -f "${BIN_DIR}/onwatch" >/dev/null 2>&1; then
                break
            fi
            sleep 1
            waited=$((waited + 1))
        done
    fi
}

# ─── Download Binary ─────────────────────────────────────────────────
# Downloads to /tmp first (avoids ETXTBSY and filesystem issues),
# then moves into place.
download() {
    local url="https://github.com/${REPO}/releases/latest/download/${ASSET_NAME}"
    if [[ "$INSTALL_VERSION" != "latest" ]]; then
        url="https://github.com/${REPO}/releases/download/${INSTALL_VERSION}/${ASSET_NAME}"
    fi
    local dest="${BIN_DIR}/onwatch"
    local tmp_dest="/tmp/onwatch-download-$$"

    info "Downloading onwatch for ${BOLD}${PLATFORM}${NC}..."
    info "  URL:  $url"
    info "  Dest: $dest"

    local dl_exit=0
    if command -v curl &>/dev/null; then
        curl -fSL --progress-bar -o "$tmp_dest" "$url" 2>&1 || dl_exit=$?
        if [[ $dl_exit -ne 0 ]]; then
            local msg="curl failed with exit code $dl_exit."
            [[ $dl_exit -eq 23 ]] && msg="$msg (Write error — check disk space and permissions)"
            [[ $dl_exit -eq 22 ]] && msg="$msg (HTTP error from server)"
            [[ $dl_exit -eq 6 ]]  && msg="$msg (Could not resolve host)"
            [[ $dl_exit -eq 7 ]]  && msg="$msg (Connection refused)"
            rm -f "$tmp_dest"
            fail "Download failed: $msg\n       URL: $url\n       Tmp: $tmp_dest"
        fi
    elif command -v wget &>/dev/null; then
        wget -q -O "$tmp_dest" "$url" || dl_exit=$?
        if [[ $dl_exit -ne 0 ]]; then
            rm -f "$tmp_dest"
            fail "Download failed: wget exit code $dl_exit\n       URL: $url"
        fi
    else
        fail "curl or wget is required"
    fi

    # Validate download
    if [[ ! -s "$tmp_dest" ]]; then
        rm -f "$tmp_dest"
        fail "Downloaded file is empty"
    fi

    local dl_size
    dl_size=$(wc -c < "$tmp_dest" 2>/dev/null || echo 0)
    info "Downloaded ${dl_size} bytes"

    # Sanity check: binary should be at least 1MB
    if [[ "$dl_size" -lt 1000000 ]]; then
        rm -f "$tmp_dest"
        fail "Downloaded file too small (${dl_size} bytes) - expected ~15MB binary"
    fi

    chmod +x "$tmp_dest"

    # Move into place (rm old first to avoid ETXTBSY on Linux)
    rm -f "$dest"
    mv "$tmp_dest" "$dest"

    local ver
    ver="$("$dest" --version 2>/dev/null | head -1 || echo "unknown")"
    ok "Installed ${BOLD}onwatch ${ver}${NC}"
}

# ─── Create Wrapper Script ───────────────────────────────────────────
# The binary loads .env from the working directory. This wrapper ensures
# we always cd to ~/.onwatch before running, so .env is always found.
create_wrapper() {
    local wrapper="${INSTALL_DIR}/onwatch"

    cat > "$wrapper" <<WRAPPER
#!/usr/bin/env bash
cd "\$HOME/.onwatch" 2>/dev/null && exec "\$HOME/.onwatch/bin/onwatch" "\$@"
WRAPPER
    chmod +x "$wrapper"
}

# ─── .env Helpers ───────────────────────────────────────────────────

# Read a value from the existing .env file
# Usage: val=$(env_get "SYNTHETIC_API_KEY")
env_get() {
    local key="$1" env_file="${INSTALL_DIR}/.env"
    grep -E "^${key}=" "$env_file" 2>/dev/null | cut -d= -f2- | tr -d '[:space:]'
}

# env_get_path reads a value written for godotenv, which may be single- or
# double-quoted, and returns it unquoted with spaces intact.
env_get_path() {
    local key="$1" env_file="${INSTALL_DIR}/.env" raw
    raw=$(grep -E "^${key}=" "$env_file" 2>/dev/null | tail -n1 | cut -d= -f2-)
    raw="${raw%$'\r'}"
    if [[ ${#raw} -ge 2 && "$raw" == \'*\' ]]; then
        raw="${raw:1:${#raw}-2}"
    elif [[ ${#raw} -ge 2 && "$raw" == \"*\" ]]; then
        raw="${raw:1:${#raw}-2}"
    fi
    printf '%s' "$raw"
}

# env_single_quote prints value wrapped in single quotes, which godotenv reads
# literally, or returns 1 when the value cannot be represented (it contains the
# quote character or a line break, or ends in a backslash, which godotenv reads
# as escaping the closing quote and then fails the whole .env).
env_single_quote() {
    local value="$1"
    if [[ "$value" == *"'"* || "$value" == *$'\n'* || "$value" == *$'\r'* || "$value" == *"\\" ]]; then
        return 1
    fi
    printf "'%s'" "$value"
}

# is_netscape_export reports whether the file looks like a Netscape cookies.txt
# export: at least one non-comment line with seven tab-separated fields. This
# mirrors api.AlibabaCookiesAreNetscape, so a raw Cookie header (no tabs) is
# never mistaken for an export. The path is read by redirection so a name that
# starts with "-" is not taken as an option.
is_netscape_export() {
    awk -F'\t' '
        { line = $0; sub(/\r$/, "", line) }
        line ~ /^#HttpOnly_/ { line = substr(line, 11) }
        line ~ /^#/ { next }
        line ~ /^[[:space:]]*$/ { next }
        NF >= 7 { found = 1; exit }
        END { exit(found ? 0 : 1) }
    ' < "$1"
}

# alibaba_cookies_file_accepted reports whether the file holds usable cookies:
# a Netscape export with Alibaba-domain cookies, or a non-empty Cookie header
# (at least one name=value pair, optionally prefixed with "Cookie:"). Empty
# files and exports without Alibaba cookies are rejected. Paths are passed via
# redirection or after "--" so a name starting with "-" is never an option.
alibaba_cookies_file_accepted() {
    local path="$1" text
    text=$(cat < "$path" 2>/dev/null) || return 1
    if [[ -z "${text//[[:space:]]/}" ]]; then
        return 1
    fi
    if is_netscape_export "$path"; then
        grep -q -- 'alibabacloud\.com' "$path"
        return
    fi
    # Cookie header input: drop a leading "Cookie:" and check for a pair.
    text="${text#"${text%%[![:space:]]*}"}"
    case "${text:0:7}" in
        [Cc][Oo][Oo][Kk][Ii][Ee]:) text="${text:7}" ;;
    esac
    [[ "$text" =~ [^[:space:]=]+=[^[:space:]=]* ]]
}

# Check if a provider key is configured (non-empty, not a placeholder)
has_synthetic_key() {
    local val
    val="$(env_get SYNTHETIC_API_KEY)"
    [[ -n "$val" && "$val" != "syn_your_api_key_here" ]]
}

has_zai_key() {
    local val
    val="$(env_get ZAI_API_KEY)"
    [[ -n "$val" && "$val" != "your_zai_api_key_here" ]]
}

has_ollama_key() {
    local val
    val="$(env_get OLLAMA_API_KEY)"
    [[ -n "$val" && "$val" != "your_ollama_api_key_here" ]]
}

# Append a provider section to the existing .env
append_synthetic_to_env() {
    local key="$1" env_file="${INSTALL_DIR}/.env"
    printf '\n# Synthetic API key (https://synthetic.new/settings/api)\nSYNTHETIC_API_KEY=%s\n' "$key" >> "$env_file"
}

append_ollama_to_env() {
    local key="$1" env_file="${INSTALL_DIR}/.env"
    printf '\n# Ollama Cloud API key (https://ollama.com/settings/keys)\nOLLAMA_API_KEY=%s\n' "$key" >> "$env_file"
}

has_commandcode_configured() {
    local key cc_on
    key="$(env_get COMMAND_CODE_API_KEY)"
    [[ -n "$key" && "$key" != "your_commandcode_api_key_here" ]] && return 0
    key="$(env_get COMMANDCODE_API_KEY)"
    [[ -n "$key" ]] && return 0
    cc_on="$(env_get COMMANDCODE_ENABLED)"
    [[ "$cc_on" == "true" ]]
}

has_zenmux_configured() {
    local key
    key="$(env_get ZENMUX_MANAGEMENT_API_KEY)"
    [[ -n "$key" && "$key" != "your_zenmux_management_api_key_here" ]]
}

append_zenmux_to_env() {
    local key="$1" env_file="${INSTALL_DIR}/.env"
    printf '\n# Zenmux Management API Key (https://zenmux.ai) - see docs/ZENMUX_SETUP.md\nZENMUX_MANAGEMENT_API_KEY=%s\n' "$key" >> "$env_file"
}

append_commandcode_to_env() {
    local key="$1" env_file="${INSTALL_DIR}/.env"
    if [[ -n "$key" ]]; then
        printf '\n# Command Code API key (or leave unset to auto-detect the cmd CLI login)\nCOMMAND_CODE_API_KEY=%s\n' "$key" >> "$env_file"
    else
        printf '\n# Command Code - auto-detected from the cmd CLI login\nCOMMANDCODE_ENABLED=true\n' >> "$env_file"
    fi
}

has_muse_configured() {
    local key muse_on
    key="$(env_get META_API_KEY)"
    [[ -n "$key" && "$key" != "your_meta_api_key_here" ]] && return 0
    muse_on="$(env_get MUSE_ENABLED)"
    [[ "$muse_on" == "true" ]]
}

has_alibaba_configured() {
    local cookies_file cookies on
    cookies_file="$(env_get_path ALIBABA_COOKIES_FILE)"
    [[ -n "$cookies_file" ]] && return 0
    cookies="$(env_get ALIBABA_COOKIES)"
    [[ -n "$cookies" ]] && return 0
    on="$(env_get ALIBABA_ENABLED)"
    [[ "$on" == "true" ]]
}

# collect_alibaba_config asks for the Alibaba Token Plan setup: an optional
# cookies.txt path (empty means add the account from the dashboard after
# install) and a console region. Sets ALIBABA_SETUP_ENABLED,
# ALIBABA_SETUP_COOKIES_FILE and ALIBABA_SETUP_REGION. The cookie contents are
# never read into .env or echoed; only the path is stored.
collect_alibaba_config() {
    printf "\n  ${DIM}onWatch reads the Alibaba console with your browser session cookies.${NC}\n"
    printf "  ${DIM}Add a Cookie: header, or export cookies per docs/ALIBABA_SETUP.md, then give the file path.${NC}\n"
    printf "  ${DIM}Press Enter to skip the file and add an account from the dashboard after install.${NC}\n"

    ALIBABA_SETUP_ENABLED="true"
    ALIBABA_SETUP_COOKIES_FILE=""
    local input
    while true; do
        input=$(prompt_with_default "Alibaba cookie file path [Enter = configure from dashboard]" "")
        if [[ -z "$input" ]]; then
            printf "  ${DIM}Add the Alibaba account in Settings -> Providers after install; see docs/ALIBABA_SETUP.md${NC}\n"
            break
        fi
        if [[ ! -f "$input" ]]; then
            printf "  ${YELLOW}!${NC} Cannot read %s\n" "$input"
            continue
        fi
        # Only keep the path. Reject a file that holds no usable cookies: an
        # empty file, a Netscape export with no Alibaba domains, or text that is
        # not a Cookie header either. A raw DevTools Cookie: header has no
        # domain text and is accepted, matching the Go wizard.
        if ! alibaba_cookies_file_accepted "$input"; then
            printf "  ${YELLOW}!${NC} That file has no Alibaba cookies - paste the Cookie header or export cookies for the Alibaba console site only\n"
            continue
        fi
        # The .env value is single-quoted so godotenv reads the path literally.
        # A path with a quote, line break, or trailing backslash cannot be
        # represented; reject it.
        if ! env_single_quote "$input" >/dev/null; then
            printf "  ${YELLOW}!${NC} That path contains a quote or line break, or ends in a backslash, and cannot be stored in .env - move the export somewhere else\n"
            continue
        fi
        ALIBABA_SETUP_COOKIES_FILE="$input"
        printf "  ${GREEN}✓${NC} Using cookie export %s\n" "$input"
        break
    done

    local region
    while true; do
        region=$(prompt_with_default "Alibaba console region" "ap-southeast-1")
        if [[ "$region" =~ ^[a-z0-9][a-z0-9-]{1,31}$ ]]; then
            break
        fi
        printf "  ${RED}Region must be a lowercase slug such as ap-southeast-1${NC}\n"
    done
    ALIBABA_SETUP_REGION="$region"
}

append_alibaba_to_env() {
    local cookies_file="$1" region="$2" env_file="${INSTALL_DIR}/.env"
    {
        echo ""
        echo "# Alibaba Token Plan - see docs/ALIBABA_SETUP.md"
        if [[ -n "$cookies_file" ]]; then
            echo "# Path to a cookies.txt export (cookies stay in the file, never in .env)"
            echo "ALIBABA_COOKIES_FILE=$(env_single_quote "$cookies_file")"
        else
            echo "# No cookies file yet: add an account in Settings -> Providers after install"
            echo "ALIBABA_ENABLED=true"
        fi
        echo "ALIBABA_REGION=${region}"
    } >> "$env_file"
}

append_muse_to_env() {
    local key="$1" env_file="${INSTALL_DIR}/.env"
    if [[ -n "$key" ]]; then
        printf '\n# Muse (Meta) API key (or leave unset to auto-detect muse login)\nMETA_API_KEY=%s\n' "$key" >> "$env_file"
    else
        printf '\n# Muse (Meta) - auto-detected from muse login\nMUSE_ENABLED=true\n' >> "$env_file"
    fi
}

append_zai_to_env() {
    local key="$1" base_url="$2" env_file="${INSTALL_DIR}/.env"
    printf '\n# Z.ai API key (https://www.z.ai/api-keys)\nZAI_API_KEY=%s\n\n# Z.ai base URL\nZAI_BASE_URL=%s\n' "$key" "$base_url" >> "$env_file"
}

append_codex_to_env() {
    local token="$1" env_file="${INSTALL_DIR}/.env"
    printf '\n# Codex OAuth token\nCODEX_TOKEN=%s\n' "$token" >> "$env_file"
}

# ─── Collect Z.ai Key + Base URL ────────────────────────────────────
# Shared between fresh setup and add-provider flow
collect_zai_config() {
    local _zai_key _zai_base_url

    printf "\n  ${DIM}Get your key: https://www.z.ai/api-keys${NC}\n" >&2
    _zai_key=$(prompt_secret "Z.ai API key" validate_nonempty) || exit 1

    printf "\n" >&2
    local use_default_url
    use_default_url=$(prompt_with_default "Use default Z.ai base URL (https://api.z.ai/api)? (Y/n)" "Y")
    if [[ "$use_default_url" =~ ^[Nn] ]]; then
        while true; do
            _zai_base_url=$(prompt_with_default "Z.ai base URL" "https://open.bigmodel.cn/api")
            if validate_https_url "$_zai_base_url" 2>/dev/null; then
                break
            fi
            printf "  ${RED}URL must start with 'https://'${NC}\n" >&2
        done
    else
        _zai_base_url="https://api.z.ai/api"
    fi

    # Return both values separated by newline
    printf '%s\n%s' "$_zai_key" "$_zai_base_url"
}

# Shared between fresh setup and add-provider flow
collect_codex_config() {
    local _codex_token=""

    printf "\n  ${BOLD}Codex Token Setup${NC}\n" >&2
    printf "  ${DIM}onWatch can auto-detect your Codex OAuth token from auth.json.${NC}\n\n" >&2

    local auto_token=""
    auto_token=$(detect_codex_token 2>/dev/null) || true

    if [[ -n "$auto_token" ]]; then
        printf "  ${GREEN}✓${NC} Auto-detected Codex token\n" >&2
        local masked="${auto_token:0:8}...${auto_token: -4}"
        printf "  ${DIM}Token: %s${NC}\n" "$masked" >&2
        local use_auto
        use_auto=$(prompt_with_default "Use auto-detected token? (Y/n)" "Y")
        if [[ "$use_auto" =~ ^[Yy] ]] || [[ -z "$use_auto" ]]; then
            printf '%s' "$auto_token"
            return
        fi
    else
        printf "  ${YELLOW}!${NC} Could not auto-detect Codex token from auth.json\n" >&2
    fi

    local entry_choice
    entry_choice=$(prompt_choice "How would you like to provide the token?" \
        "Enter token directly" \
        "Show help for retrieving token") || exit 1

    if [[ "$entry_choice" == "2" ]]; then
        printf "\n  ${BOLD}How to retrieve your Codex token:${NC}\n\n" >&2
        printf "  ${CYAN}macOS / Linux (default path):${NC}\n" >&2
        printf "    python3 -c \"import json,os; p=os.path.expanduser('~/.codex/auth.json'); print(json.load(open(p))['tokens']['access_token'])\"\n\n" >&2
        printf "  ${CYAN}Custom CODEX_HOME:${NC}\n" >&2
        printf "    python3 -c \"import json,os; p=os.path.join(os.environ['CODEX_HOME'],'auth.json'); print(json.load(open(p))['tokens']['access_token'])\"\n\n" >&2
        printf "  ${CYAN}Windows (PowerShell):${NC}\n" >&2
        printf "    (Get-Content \"$env:USERPROFILE\\.codex\\auth.json\" | ConvertFrom-Json).tokens.access_token\n\n" >&2
        printf "  ${DIM}Paste the access token below after running the appropriate command above.${NC}\n" >&2
    fi

    _codex_token=$(prompt_secret "Codex token" validate_codex_token) || exit 1
    printf '%s' "$_codex_token"
}

# Shared between fresh setup and add-provider flow
collect_anthropic_config() {
    local _anthropic_token=""

    # Try auto-detection first
    printf "\n  ${BOLD}Anthropic (Claude Code) Token Setup${NC}\n" >&2
    printf "  ${DIM}onWatch can auto-detect your Claude Code credentials.${NC}\n\n" >&2

    local auto_token=""
    auto_token=$(detect_anthropic_token 2>/dev/null) || true

    if [[ -n "$auto_token" ]]; then
        printf "  ${GREEN}✓${NC} Auto-detected Claude Code token\n" >&2
        local masked="${auto_token:0:8}...${auto_token: -4}"
        printf "  ${DIM}Token: %s${NC}\n" "$masked" >&2
        local use_auto
        use_auto=$(prompt_with_default "Use auto-detected token? (Y/n)" "Y")
        if [[ "$use_auto" =~ ^[Yy] ]] || [[ -z "$use_auto" ]]; then
            printf '%s' "$auto_token"
            return
        fi
    else
        printf "  ${YELLOW}!${NC} Could not auto-detect Claude Code credentials\n" >&2
    fi

    # Manual entry
    local entry_choice
    entry_choice=$(prompt_choice "How would you like to provide the token?" \
        "Enter token directly" \
        "Show help for retrieving token") || exit 1

    if [[ "$entry_choice" == "2" ]]; then
        printf "\n  ${BOLD}How to retrieve your Anthropic token:${NC}\n\n" >&2
        printf "  ${CYAN}macOS Keychain:${NC}\n" >&2
        printf "    security find-generic-password -s \"Claude Code-credentials\" -a \"\$(whoami)\" -w \\ \n" >&2
        printf "      | python3 -c \"import sys,json; print(json.loads(sys.stdin.read())['claudeAiOauth']['accessToken'])\"\n\n" >&2
        printf "  ${CYAN}Linux Keyring (GNOME/KDE):${NC}\n" >&2
        printf "    secret-tool lookup service \"Claude Code-credentials\" account \"\$(whoami)\" \\ \n" >&2
        printf "      | python3 -c \"import sys,json; print(json.loads(sys.stdin.read())['claudeAiOauth']['accessToken'])\"\n\n" >&2
        printf "  ${CYAN}Linux / macOS / Windows File Fallback:${NC}\n" >&2
        printf "    python3 -c \"import json; print(json.load(open('\$HOME/.claude/.credentials.json'))['claudeAiOauth']['accessToken'])\"\n\n" >&2
        printf "  ${CYAN}Windows (PowerShell):${NC}\n" >&2
        printf "    (Get-Content \"\$env:USERPROFILE\\.claude\\.credentials.json\" | ConvertFrom-Json).claudeAiOauth.accessToken\n\n" >&2
        printf "  ${DIM}Paste the token below after running the appropriate command above.${NC}\n" >&2
    fi

    _anthropic_token=$(prompt_secret "Anthropic token" validate_anthropic_token) || exit 1
    printf '%s' "$_anthropic_token"
}

# Auto-detect Anthropic token from Claude Code credentials
detect_anthropic_token() {
    local creds_json=""

    case "$(uname -s)" in
        Darwin*)
            creds_json=$(security find-generic-password -s "Claude Code-credentials" -a "$(whoami)" -w 2>/dev/null) || true
            ;;
        Linux*)
            if command -v secret-tool &>/dev/null; then
                creds_json=$(secret-tool lookup service "Claude Code-credentials" account "$(whoami)" 2>/dev/null) || true
            fi
            if [[ -z "$creds_json" ]] && [[ -f "$HOME/.claude/.credentials.json" ]]; then
                creds_json=$(cat "$HOME/.claude/.credentials.json" 2>/dev/null) || true
            fi
            ;;
        *)
            if [[ -f "$HOME/.claude/.credentials.json" ]]; then
                creds_json=$(cat "$HOME/.claude/.credentials.json" 2>/dev/null) || true
            fi
            ;;
    esac

    if [[ -z "$creds_json" ]]; then
        return 1
    fi

    # Extract accessToken using python3
    local token=""
    token=$(printf '%s' "$creds_json" | python3 -c "import sys,json; print(json.loads(sys.stdin.read())['claudeAiOauth']['accessToken'])" 2>/dev/null) || true

    if [[ -z "$token" ]]; then
        return 1
    fi

    printf '%s' "$token"
}

# Auto-detect Codex OAuth access token from auth.json
detect_codex_token() {
    local auth_file="" token=""

    if [[ -n "${CODEX_HOME:-}" ]]; then
        auth_file="${CODEX_HOME}/auth.json"
    else
        auth_file="${HOME}/.codex/auth.json"
    fi

    [[ -f "$auth_file" ]] || return 1

    token=$(python3 -c "import json,sys; d=json.load(open(sys.argv[1])); print((d.get('tokens') or {}).get('access_token','').strip())" "$auth_file" 2>/dev/null) || true
    [[ -n "$token" ]] || return 1
    printf '%s' "$token"
}

# Resolve OpenCode auth.json path (honors OPENCODE_HOME, then XDG_DATA_HOME)
opencode_auth_path() {
    if [[ -n "${OPENCODE_HOME:-}" ]]; then
        echo "${OPENCODE_HOME}/auth.json"
    elif [[ -n "${XDG_DATA_HOME:-}" ]]; then
        echo "${XDG_DATA_HOME}/opencode/auth.json"
    else
        echo "${HOME}/.local/share/opencode/auth.json"
    fi
}

# Returns 0 if an OpenCode auth.json exists on this system
detect_opencode_auth() {
    local auth_file
    auth_file="$(opencode_auth_path)"
    [[ -f "$auth_file" ]]
}

# Append OpenCode config to existing .env
append_opencode_to_env() {
    local env_file="${INSTALL_DIR}/.env"
    {
        echo ""
        echo "# OpenCode (opencode-codex) - reads ~/.local/share/opencode/auth.json (feeds Codex)"
        echo "OPENCODE_ENABLED=true"
    } >> "$env_file"
}

# Check if OpenCode is enabled
has_opencode_enabled() {
    local val
    val=$(env_get OPENCODE_ENABLED)
    [[ "$val" == "true" ]]
}

# Check if Anthropic key is configured
has_anthropic_key() {
    local val
    val=$(env_get ANTHROPIC_TOKEN)
    [[ -n "$val" && "$val" != "your_token_here" ]]
}

# Check if Codex token is configured
has_codex_key() {
    local val
    val=$(env_get CODEX_TOKEN)
    [[ -n "$val" && "$val" != "your_codex_token_here" ]]
}

# Check if Antigravity is enabled
has_antigravity_enabled() {
    local val
    val=$(env_get ANTIGRAVITY_ENABLED)
    [[ "$val" == "true" ]]
}

# Check if Gemini is enabled (auto-detected or explicit)
has_gemini_enabled() {
    local val
    val=$(env_get GEMINI_ENABLED)
    [[ "$val" == "true" ]] || [[ -f "$HOME/.gemini/oauth_creds.json" ]]
}

# Append Anthropic config to existing .env
append_anthropic_to_env() {
    local key="$1"
    local env_file="${INSTALL_DIR}/.env"
    {
        echo ""
        echo "# Anthropic token (Claude Code — auto-detected or manual)"
        echo "ANTHROPIC_TOKEN=${key}"
    } >> "$env_file"
}

# Append Antigravity config to existing .env
append_antigravity_to_env() {
    local env_file="${INSTALL_DIR}/.env"
    {
        echo ""
        echo "# Antigravity (Windsurf) - auto-detected from local process"
        echo "ANTIGRAVITY_ENABLED=true"
        echo "# Data source: both | cli (agy) | ide. Change anytime in dashboard settings."
        echo "ANTIGRAVITY_SOURCE=${ANTIGRAVITY_SOURCE:-both}"
    } >> "$env_file"
}

# Append Gemini config to existing .env
append_gemini_to_env() {
    local env_file="${INSTALL_DIR}/.env"
    {
        echo ""
        echo "# Gemini CLI - auto-detected from ~/.gemini/oauth_creds.json"
        echo "GEMINI_ENABLED=true"
    } >> "$env_file"
}

# Resolve the Grok auth.json path (honors GROK_HOME, defaults to ~/.grok)
grok_auth_path() {
    if [[ -n "${GROK_HOME:-}" ]]; then
        echo "${GROK_HOME%/}/auth.json"
    else
        echo "$HOME/.grok/auth.json"
    fi
}

# Check if Grok is enabled (explicit flag/token or auto-detected auth.json)
has_grok_enabled() {
    local val
    val=$(env_get GROK_ENABLED)
    [[ "$val" == "true" ]] && return 0
    val=$(env_get GROK_TOKEN)
    [[ -n "$val" ]] && return 0
    [[ -f "$(grok_auth_path)" ]]
}

# Append Grok config to existing .env
append_grok_to_env() {
    local env_file="${INSTALL_DIR}/.env"
    {
        echo ""
        echo "# Grok (xAI) - auto-detected from ~/.grok/auth.json (or \$GROK_HOME)"
        echo "GROK_ENABLED=true"
    } >> "$env_file"
}

# ─── Interactive Setup ──────────────────────────────────────────────
# Fully interactive .env configuration for fresh installs.
# On upgrade: checks for missing providers and offers to add them.
# Reads from /dev/tty (fd 3) for piped install compatibility.
interactive_setup() {
    local env_file="${INSTALL_DIR}/.env"
    local _opened_fd3=false

    if [[ -f "$env_file" ]]; then
        # Load existing values for start_service display
        SETUP_PORT="$(env_get ONWATCH_PORT)"
        SETUP_PORT="${SETUP_PORT:-9211}"
        SETUP_USERNAME="$(env_get ONWATCH_ADMIN_USER)"
        SETUP_USERNAME="${SETUP_USERNAME:-admin}"
        SETUP_PASSWORD=""  # Don't show existing password

        local has_syn=false has_zai=false has_anth=false has_codex=false has_opencode=false has_anti=false has_gemini=false has_grok=false has_ollama=false has_muse=false has_commandcode=false has_zenmux=false has_alibaba=false
        has_synthetic_key && has_syn=true
        has_zai_key && has_zai=true
        has_anthropic_key && has_anth=true
        has_codex_key && has_codex=true
        has_opencode_enabled && has_opencode=true
        has_antigravity_enabled && has_anti=true
        has_gemini_enabled && has_gemini=true
        has_grok_enabled && has_grok=true
        has_ollama_key && has_ollama=true
        has_muse_configured && has_muse=true
        has_commandcode_configured && has_commandcode=true
        has_zenmux_configured && has_zenmux=true
        has_alibaba_configured && has_alibaba=true

        if $has_syn && $has_zai && $has_anth && $has_codex && $has_opencode && $has_anti && $has_gemini && $has_grok && $has_ollama && $has_muse && $has_commandcode && $has_zenmux && $has_alibaba; then
            # All providers configured — nothing to do
            info "Existing .env found — all providers configured"
            return
        fi

        if ! $has_syn && ! $has_zai && ! $has_anth && ! $has_codex && ! $has_opencode && ! $has_anti && ! $has_gemini && ! $has_grok && ! $has_ollama && ! $has_muse && ! $has_commandcode && ! $has_zenmux && ! $has_alibaba; then
            # .env exists but no keys at all — run full setup
            warn "Existing .env found but no API keys configured"
            info "Running interactive setup..."
            # Remove the empty .env so the fresh setup flow creates a new one
            rm -f "$env_file"
            # Fall through to fresh setup below
        else
            # Some providers configured — offer to add missing ones
            if ! { true <&3; } 2>/dev/null; then
                exec 3</dev/tty || fail "Cannot read from terminal. Run the script directly instead of piping."
                _opened_fd3=true
            fi

            local configured=""
            $has_syn && configured="${configured}Synthetic "
            $has_zai && configured="${configured}Z.ai "
            $has_anth && configured="${configured}Anthropic "
            $has_codex && configured="${configured}Codex "
            $has_opencode && configured="${configured}OpenCode "
            $has_anti && configured="${configured}Antigravity "
            $has_gemini && configured="${configured}Gemini "
            $has_grok && configured="${configured}Grok "
            $has_ollama && configured="${configured}Ollama "
            $has_muse && configured="${configured}Muse "
            $has_commandcode && configured="${configured}Command Code "
            $has_zenmux && configured="${configured}Zenmux "
            $has_alibaba && configured="${configured}Alibaba Token Plan "
            info "Existing .env found — configured: ${configured}"
            printf "\n"

            if ! $has_syn; then
                local add_syn
                add_syn=$(prompt_with_default "Add Synthetic provider? (y/N)" "N")
                if [[ "$add_syn" =~ ^[Yy] ]]; then
                    printf "\n  ${DIM}Get your key: https://synthetic.new/settings/api${NC}\n"
                    local syn_key
                    syn_key=$(prompt_secret "Synthetic API key (syn_...)" validate_synthetic_key) || exit 1
                    append_synthetic_to_env "$syn_key"
                    ok "Added Synthetic provider to .env"
                fi
            fi

            if ! $has_zai; then
                local add_zai
                add_zai=$(prompt_with_default "Add Z.ai provider? (y/N)" "N")
                if [[ "$add_zai" =~ ^[Yy] ]]; then
                    local zai_result zai_key zai_base_url
                    zai_result=$(collect_zai_config) || exit 1
                    zai_key=$(echo "$zai_result" | head -1)
                    zai_base_url=$(echo "$zai_result" | tail -1)
                    append_zai_to_env "$zai_key" "$zai_base_url"
                    ok "Added Z.ai provider to .env"
                fi
            fi

            if ! $has_anth; then
                # Try auto-detection silently first
                local auto_token=""
                auto_token=$(detect_anthropic_token 2>/dev/null) || true
                if [[ -n "$auto_token" ]]; then
                    printf "  ${GREEN}✓${NC} Claude Code credentials detected on this system\n"
                    local add_anth
                    add_anth=$(prompt_with_default "Enable Anthropic tracking? (Y/n)" "Y")
                    if [[ "$add_anth" =~ ^[Yy] ]] || [[ -z "$add_anth" ]]; then
                        append_anthropic_to_env "$auto_token"
                        ok "Added Anthropic provider to .env (auto-detected)"
                    fi
                else
                    local add_anth
                    add_anth=$(prompt_with_default "Add Anthropic (Claude Code) provider? (y/N)" "N")
                    if [[ "$add_anth" =~ ^[Yy] ]]; then
                        local anth_token
                        anth_token=$(collect_anthropic_config) || exit 1
                        append_anthropic_to_env "$anth_token"
                        ok "Added Anthropic provider to .env"
                    fi
                fi
            fi

            if ! $has_codex; then
                local auto_codex=""
                auto_codex=$(detect_codex_token 2>/dev/null) || true
                if [[ -n "$auto_codex" ]]; then
                    printf "  ${GREEN}✓${NC} Codex auth token detected on this system\n"
                    local add_codex
                    add_codex=$(prompt_with_default "Enable Codex tracking? (Y/n)" "Y")
                    if [[ "$add_codex" =~ ^[Yy] ]] || [[ -z "$add_codex" ]]; then
                        append_codex_to_env "$auto_codex"
                        ok "Added Codex provider to .env (auto-detected)"
                    fi
                else
                    local add_codex
                    add_codex=$(prompt_with_default "Add Codex provider? (y/N)" "N")
                    if [[ "$add_codex" =~ ^[Yy] ]]; then
                        local codex_token
                        codex_token=$(collect_codex_config) || exit 1
                        append_codex_to_env "$codex_token"
                        ok "Added Codex provider to .env"
                    fi
                fi
            fi

            if ! $has_opencode; then
                if detect_opencode_auth; then
                    printf "  ${GREEN}✓${NC} OpenCode (opencode-codex) credentials detected on this system\n"
                    local add_opencode
                    add_opencode=$(prompt_with_default "Enable OpenCode (opencode-codex) tracking? (Y/n)" "Y")
                    if [[ "$add_opencode" =~ ^[Yy] ]] || [[ -z "$add_opencode" ]]; then
                        append_opencode_to_env
                        ok "Added OpenCode provider to .env (auto-detected)"
                    fi
                else
                    local add_opencode
                    add_opencode=$(prompt_with_default "Add OpenCode (opencode-codex) provider? (y/N)" "N")
                    if [[ "$add_opencode" =~ ^[Yy] ]]; then
                        append_opencode_to_env
                        ok "Added OpenCode provider to .env"
                        printf "  ${DIM}Note: run 'opencode auth login' and choose ChatGPT to authenticate${NC}\n"
                    fi
                fi
            fi

            if ! $has_anti; then
                # Try to detect if Antigravity (Windsurf) is running
                if pgrep -f "antigravity" >/dev/null 2>&1; then
                    printf "  ${GREEN}✓${NC} Windsurf (Antigravity) detected running\n"
                    local add_anti
                    add_anti=$(prompt_with_default "Enable Antigravity tracking? (Y/n)" "Y")
                    if [[ "$add_anti" =~ ^[Yy] ]] || [[ -z "$add_anti" ]]; then
                        append_antigravity_to_env
                        ok "Added Antigravity provider to .env"
                    fi
                else
                    local add_anti
                    add_anti=$(prompt_with_default "Add Antigravity (Windsurf) provider? (y/N)" "N")
                    if [[ "$add_anti" =~ ^[Yy] ]]; then
                        append_antigravity_to_env
                        ok "Added Antigravity provider to .env"
                        printf "  ${DIM}Note: Windsurf must be running for auto-detection${NC}\n"
                    fi
                fi
            fi

            if ! $has_gemini; then
                # Try to detect Gemini CLI credentials
                if [[ -f "$HOME/.gemini/oauth_creds.json" ]]; then
                    printf "  ${GREEN}✓${NC} Gemini CLI credentials detected on this system\n"
                    local add_gemini
                    add_gemini=$(prompt_with_default "Enable Gemini tracking? (Y/n)" "Y")
                    if [[ "$add_gemini" =~ ^[Yy] ]] || [[ -z "$add_gemini" ]]; then
                        append_gemini_to_env
                        ok "Added Gemini provider to .env (auto-detected)"
                    fi
                else
                    local add_gemini
                    add_gemini=$(prompt_with_default "Add Gemini CLI provider? (y/N)" "N")
                    if [[ "$add_gemini" =~ ^[Yy] ]]; then
                        append_gemini_to_env
                        ok "Added Gemini provider to .env"
                        printf "  ${DIM}Note: Install Gemini CLI and run 'gemini' to authenticate${NC}\n"
                    fi
                fi
            fi

            if ! $has_grok; then
                # Try to detect Grok credentials (~/.grok/auth.json or $GROK_HOME)
                if [[ -f "$(grok_auth_path)" ]]; then
                    printf "  ${GREEN}✓${NC} Grok credentials detected on this system\n"
                    local add_grok
                    add_grok=$(prompt_with_default "Enable Grok tracking? (Y/n)" "Y")
                    if [[ "$add_grok" =~ ^[Yy] ]] || [[ -z "$add_grok" ]]; then
                        append_grok_to_env
                        ok "Added Grok provider to .env (auto-detected)"
                    fi
                else
                    local add_grok
                    add_grok=$(prompt_with_default "Add Grok (xAI) provider? (y/N)" "N")
                    if [[ "$add_grok" =~ ^[Yy] ]]; then
                        append_grok_to_env
                        ok "Added Grok provider to .env"
                        printf "  ${DIM}Note: run 'grok login' to authenticate (or set GROK_TOKEN)${NC}\n"
                    fi
                fi
            fi

            if ! $has_ollama; then
                local add_ollama
                add_ollama=$(prompt_with_default "Add Ollama Cloud provider? (y/N)" "N")
                if [[ "$add_ollama" =~ ^[Yy] ]]; then
                    printf "\n  ${DIM}Get your key: https://ollama.com/settings/keys${NC}\n"
                    local ollama_key
                    ollama_key=$(prompt_secret "Ollama Cloud API key" validate_ollama_key) || exit 1
                    append_ollama_to_env "$ollama_key"
                    ok "Added Ollama Cloud provider to .env"
                fi
            fi

            if ! $has_muse; then
                local add_muse
                add_muse=$(prompt_with_default "Add Muse (Meta) provider? (y/N)" "N")
                if [[ "$add_muse" =~ ^[Yy] ]]; then
                    printf "  ${DIM}Leave empty to auto-detect from 'muse login'${NC}\n"
                    local muse_key
                    muse_key=$(prompt_with_default "Meta API key [Enter = auto-detect]" "")
                    append_muse_to_env "$muse_key"
                    ok "Added Muse provider to .env"
                fi
            fi

            if ! $has_commandcode; then
                local add_commandcode
                add_commandcode=$(prompt_with_default "Add Command Code provider? (y/N)" "N")
                if [[ "$add_commandcode" =~ ^[Yy] ]]; then
                    printf "  ${DIM}Leave empty to auto-detect from the 'cmd' CLI login${NC}\n"
                    local commandcode_key
                    commandcode_key=$(prompt_with_default "Command Code API key [Enter = auto-detect]" "")
                    append_commandcode_to_env "$commandcode_key"
                    ok "Added Command Code provider to .env"
                fi
            fi

            if ! $has_zenmux; then
                local add_zenmux
                add_zenmux=$(prompt_with_default "Add Zenmux provider? (y/N)" "N")
                if [[ "$add_zenmux" =~ ^[Yy] ]]; then
                    printf "  ${DIM}Create a Management API Key in the Zenmux Console${NC}\n"
                    local zenmux_key
                    zenmux_key=$(prompt_secret "Zenmux Management API Key" validate_zenmux_key) || exit 1
                    append_zenmux_to_env "$zenmux_key"
                    ok "Added Zenmux provider to .env"
                fi
            fi

            if ! $has_alibaba; then
                local add_alibaba
                add_alibaba=$(prompt_with_default "Add Alibaba Token Plan provider? (y/N)" "N")
                if [[ "$add_alibaba" =~ ^[Yy] ]]; then
                    collect_alibaba_config
                    append_alibaba_to_env "$ALIBABA_SETUP_COOKIES_FILE" "$ALIBABA_SETUP_REGION"
                    ok "Added Alibaba Token Plan provider to .env"
                fi
            fi

            $_opened_fd3 && exec 3<&- || true
            return
        fi
    fi

    # ── Fresh setup (no .env or empty keys) ──

    # Open /dev/tty for reading — works even when script is piped via curl | bash
    # Skip if fd 3 is already open (e.g., during testing)
    if ! { true <&3; } 2>/dev/null; then
        exec 3</dev/tty || fail "Cannot read from terminal. Run the script directly instead of piping."
        _opened_fd3=true
    fi

    printf "\n"
    printf "  ${BOLD}━━━ Configuration ━━━${NC}\n"

    # ── Provider Selection ──
    local provider_choice
    provider_choice=$(prompt_choice "Which providers do you want to track?" \
        "Synthetic only" \
        "Z.ai only" \
        "Anthropic (Claude Code) only" \
        "Codex only" \
        "OpenCode (opencode-codex) only" \
        "Antigravity (Windsurf) only" \
        "Gemini CLI only" \
        "Grok (xAI) only" \
        "Ollama Cloud only" \
        "Muse (Meta) only" \
        "Command Code only" \
        "Zenmux only" \
        "Alibaba Token Plan only" \
        "Multiple (choose one at a time)" \
        "All available") || exit 1

    local synthetic_key="" zai_key="" zai_base_url="" anthropic_token="" codex_token="" opencode_enabled="" antigravity_enabled="" gemini_enabled="" grok_enabled="" ollama_key="" muse_enabled="" muse_key="" commandcode_enabled="" commandcode_key="" zenmux_key="" alibaba_enabled="" alibaba_cookies_file="" alibaba_region=""

    if [[ "$provider_choice" == "14" ]]; then
        # ── Multiple: ask for each provider individually ──
        local add_it
        add_it=$(prompt_with_default "Add Synthetic provider? (y/N)" "N")
        if [[ "$add_it" =~ ^[Yy] ]]; then
            printf "\n  ${DIM}Get your key: https://synthetic.new/settings/api${NC}\n"
            synthetic_key=$(prompt_secret "Synthetic API key (syn_...)" validate_synthetic_key) || exit 1
        fi

        add_it=$(prompt_with_default "Add Z.ai provider? (y/N)" "N")
        if [[ "$add_it" =~ ^[Yy] ]]; then
            local zai_result
            zai_result=$(collect_zai_config) || exit 1
            zai_key=$(echo "$zai_result" | head -1)
            zai_base_url=$(echo "$zai_result" | tail -1)
        fi

        add_it=$(prompt_with_default "Add Anthropic (Claude Code) provider? (y/N)" "N")
        if [[ "$add_it" =~ ^[Yy] ]]; then
            anthropic_token=$(collect_anthropic_config) || exit 1
        fi

        add_it=$(prompt_with_default "Add Codex provider? (y/N)" "N")
        if [[ "$add_it" =~ ^[Yy] ]]; then
            codex_token=$(collect_codex_config) || exit 1
        fi

        add_it=$(prompt_with_default "Add OpenCode (opencode-codex) provider? (y/N)" "N")
        if [[ "$add_it" =~ ^[Yy] ]]; then
            opencode_enabled="true"
            printf "  ${DIM}OpenCode reads ~/.local/share/opencode/auth.json (feeds Codex)${NC}\n"
        fi

        add_it=$(prompt_with_default "Add Antigravity (Windsurf) provider? (y/N)" "N")
        if [[ "$add_it" =~ ^[Yy] ]]; then
            antigravity_enabled="true"
            printf "  ${DIM}Antigravity auto-detects the running Windsurf process${NC}\n"
        fi

        add_it=$(prompt_with_default "Add Gemini CLI provider? (y/N)" "N")
        if [[ "$add_it" =~ ^[Yy] ]]; then
            gemini_enabled="true"
            printf "  ${DIM}Gemini auto-detects from ~/.gemini/oauth_creds.json${NC}\n"
        fi

        add_it=$(prompt_with_default "Add Grok (xAI) provider? (y/N)" "N")
        if [[ "$add_it" =~ ^[Yy] ]]; then
            grok_enabled="true"
            printf "  ${DIM}Grok auto-detects from ~/.grok/auth.json (or \$GROK_HOME)${NC}\n"
        fi

        add_it=$(prompt_with_default "Add Ollama Cloud provider? (y/N)" "N")
        if [[ "$add_it" =~ ^[Yy] ]]; then
            printf "\n  ${DIM}Get your key: https://ollama.com/settings/keys${NC}\n"
            ollama_key=$(prompt_secret "Ollama Cloud API key" validate_ollama_key) || exit 1
        fi

        add_it=$(prompt_with_default "Add Muse (Meta) provider? (y/N)" "N")
        if [[ "$add_it" =~ ^[Yy] ]]; then
            printf "  ${DIM}Leave empty to auto-detect from 'muse login'${NC}\n"
            muse_key=$(prompt_with_default "Meta API key [Enter = auto-detect]" "")
            if [[ -z "$muse_key" ]]; then
                muse_enabled="true"
            fi
        fi

        add_it=$(prompt_with_default "Add Command Code provider? (y/N)" "N")
        if [[ "$add_it" =~ ^[Yy] ]]; then
            printf "  ${DIM}Leave empty to auto-detect from the 'cmd' CLI login${NC}\n"
            commandcode_key=$(prompt_with_default "Command Code API key [Enter = auto-detect]" "")
            if [[ -z "$commandcode_key" ]]; then
                commandcode_enabled="true"
            fi
        fi

        add_it=$(prompt_with_default "Add Zenmux provider? (y/N)" "N")
        if [[ "$add_it" =~ ^[Yy] ]]; then
            printf "  ${DIM}Create a Management API Key in the Zenmux Console${NC}\n"
            zenmux_key=$(prompt_secret "Zenmux Management API Key" validate_zenmux_key) || exit 1
        fi

        add_it=$(prompt_with_default "Add Alibaba Token Plan provider? (y/N)" "N")
        if [[ "$add_it" =~ ^[Yy] ]]; then
            collect_alibaba_config
            alibaba_enabled="$ALIBABA_SETUP_ENABLED"
            alibaba_cookies_file="$ALIBABA_SETUP_COOKIES_FILE"
            alibaba_region="$ALIBABA_SETUP_REGION"
        fi

        # Validate at least one provider selected
        if [[ -z "$synthetic_key" && -z "$zai_key" && -z "$anthropic_token" && -z "$codex_token" && -z "$opencode_enabled" && -z "$antigravity_enabled" && -z "$gemini_enabled" && -z "$grok_enabled" && -z "$ollama_key" && -z "$muse_enabled" && -z "$muse_key" && -z "$commandcode_enabled" && -z "$commandcode_key" && -z "$zenmux_key" && -z "$alibaba_enabled" ]]; then
            printf "  ${RED}No providers selected. Please select at least one.${NC}\n"
            # Re-run provider selection by recursion-safe retry
            printf "\n"
            add_it=$(prompt_with_default "Add Synthetic provider? (y/N)" "N")
            if [[ "$add_it" =~ ^[Yy] ]]; then
                printf "\n  ${DIM}Get your key: https://synthetic.new/settings/api${NC}\n"
                synthetic_key=$(prompt_secret "Synthetic API key (syn_...)" validate_synthetic_key) || exit 1
            fi
            if [[ -z "$synthetic_key" ]]; then
                add_it=$(prompt_with_default "Add Z.ai provider? (y/N)" "N")
                if [[ "$add_it" =~ ^[Yy] ]]; then
                    local zai_result
                    zai_result=$(collect_zai_config) || exit 1
                    zai_key=$(echo "$zai_result" | head -1)
                    zai_base_url=$(echo "$zai_result" | tail -1)
                fi
            fi
            if [[ -z "$synthetic_key" && -z "$zai_key" ]]; then
                add_it=$(prompt_with_default "Add Anthropic (Claude Code) provider? (y/N)" "N")
                if [[ "$add_it" =~ ^[Yy] ]]; then
                    anthropic_token=$(collect_anthropic_config) || exit 1
                fi
            fi
            if [[ -z "$synthetic_key" && -z "$zai_key" && -z "$anthropic_token" ]]; then
                add_it=$(prompt_with_default "Add Codex provider? (y/N)" "N")
                if [[ "$add_it" =~ ^[Yy] ]]; then
                    codex_token=$(collect_codex_config) || exit 1
                fi
            fi
            if [[ -z "$synthetic_key" && -z "$zai_key" && -z "$anthropic_token" && -z "$codex_token" ]]; then
                add_it=$(prompt_with_default "Add Antigravity (Windsurf) provider? (y/N)" "N")
                if [[ "$add_it" =~ ^[Yy] ]]; then
                    antigravity_enabled="true"
                fi
            fi
            if [[ -z "$synthetic_key" && -z "$zai_key" && -z "$anthropic_token" && -z "$codex_token" && -z "$antigravity_enabled" ]]; then
                add_it=$(prompt_with_default "Add Gemini CLI provider? (y/N)" "N")
                if [[ "$add_it" =~ ^[Yy] ]]; then
                    gemini_enabled="true"
                fi
            fi
            if [[ -z "$synthetic_key" && -z "$zai_key" && -z "$anthropic_token" && -z "$codex_token" && -z "$antigravity_enabled" && -z "$gemini_enabled" ]]; then
                add_it=$(prompt_with_default "Add Grok (xAI) provider? (y/N)" "N")
                if [[ "$add_it" =~ ^[Yy] ]]; then
                    grok_enabled="true"
                fi
            fi
            if [[ -z "$synthetic_key" && -z "$zai_key" && -z "$anthropic_token" && -z "$codex_token" && -z "$antigravity_enabled" && -z "$gemini_enabled" && -z "$grok_enabled" ]]; then
                add_it=$(prompt_with_default "Add Ollama Cloud provider? (y/N)" "N")
                if [[ "$add_it" =~ ^[Yy] ]]; then
                    printf "\n  ${DIM}Get your key: https://ollama.com/settings/keys${NC}\n"
                    ollama_key=$(prompt_secret "Ollama Cloud API key" validate_ollama_key) || exit 1
                fi
            fi
            if [[ -z "$synthetic_key" && -z "$zai_key" && -z "$anthropic_token" && -z "$codex_token" && -z "$antigravity_enabled" && -z "$gemini_enabled" && -z "$grok_enabled" && -z "$ollama_key" ]]; then
                fail "At least one provider is required"
            fi
        fi
    else
        # ── Single provider or All ──

        # ── Synthetic API Key ──
        if [[ "$provider_choice" == "1" || "$provider_choice" == "15" ]]; then
            printf "\n  ${DIM}Get your key: https://synthetic.new/settings/api${NC}\n"
            synthetic_key=$(prompt_secret "Synthetic API key (syn_...)" validate_synthetic_key) || exit 1
        fi

        # ── Z.ai API Key ──
        if [[ "$provider_choice" == "2" || "$provider_choice" == "15" ]]; then
            local zai_result
            zai_result=$(collect_zai_config) || exit 1
            zai_key=$(echo "$zai_result" | head -1)
            zai_base_url=$(echo "$zai_result" | tail -1)
        fi

        # ── Anthropic Token ──
        if [[ "$provider_choice" == "3" || "$provider_choice" == "15" ]]; then
            anthropic_token=$(collect_anthropic_config) || exit 1
        fi

        # ── Codex Token ──
        if [[ "$provider_choice" == "4" || "$provider_choice" == "15" ]]; then
            codex_token=$(collect_codex_config) || exit 1
        fi

        # ── OpenCode (opencode-codex) ──
        if [[ "$provider_choice" == "5" || "$provider_choice" == "15" ]]; then
            opencode_enabled="true"
            if detect_opencode_auth; then
                printf "\n  ${GREEN}✓${NC} OpenCode (opencode-codex) credentials detected (feeds Codex)\n"
            else
                printf "\n  ${GREEN}✓${NC} OpenCode enabled (run 'opencode auth login' and choose ChatGPT)\n"
            fi
        fi

        # ── Antigravity (Windsurf) ──
        if [[ "$provider_choice" == "6" || "$provider_choice" == "15" ]]; then
            antigravity_enabled="true"
            printf "\n  ${GREEN}✓${NC} Antigravity enabled (auto-detects running Windsurf process)\n"
        fi

        # ── Gemini CLI ──
        if [[ "$provider_choice" == "7" || "$provider_choice" == "15" ]]; then
            gemini_enabled="true"
            printf "\n  ${GREEN}✓${NC} Gemini enabled (auto-detects from ~/.gemini/oauth_creds.json)\n"
        fi

        # ── Grok (xAI) ──
        if [[ "$provider_choice" == "8" || "$provider_choice" == "15" ]]; then
            grok_enabled="true"
            if [[ -f "$(grok_auth_path)" ]]; then
                printf "\n  ${GREEN}✓${NC} Grok enabled (credentials detected at $(grok_auth_path))\n"
            else
                printf "\n  ${GREEN}✓${NC} Grok enabled (run 'grok login' or set GROK_TOKEN to authenticate)\n"
            fi
        fi

        # ── Ollama Cloud ──
        if [[ "$provider_choice" == "9" || "$provider_choice" == "15" ]]; then
            printf "\n  ${DIM}Get your key: https://ollama.com/settings/keys${NC}\n"
            ollama_key=$(prompt_secret "Ollama Cloud API key" validate_ollama_key) || exit 1
        fi

        # ── Muse (Meta): optional key, auto-detects `muse login` when empty ──
        if [[ "$provider_choice" == "10" || "$provider_choice" == "15" ]]; then
            printf "\n  ${DIM}Leave empty to auto-detect from 'muse login'${NC}\n"
            muse_key=$(prompt_with_default "Meta API key [Enter = auto-detect]" "")
            if [[ -z "$muse_key" ]]; then
                muse_enabled="true"
                printf "  ${GREEN}✓${NC} Muse enabled (auto-detects 'muse login' credentials)\n"
            fi
        fi

        # ── Command Code: optional key, auto-detects the `cmd` CLI login ──
        if [[ "$provider_choice" == "11" || "$provider_choice" == "15" ]]; then
            printf "\n  ${DIM}Leave empty to auto-detect from the 'cmd' CLI login${NC}\n"
            commandcode_key=$(prompt_with_default "Command Code API key [Enter = auto-detect]" "")
            if [[ -z "$commandcode_key" ]]; then
                commandcode_enabled="true"
                printf "  ${GREEN}✓${NC} Command Code enabled (auto-detects 'cmd login' credentials)\n"
            fi
        fi

        # ── Zenmux: Management API Key (no auto-detect) ──
        if [[ "$provider_choice" == "12" || "$provider_choice" == "15" ]]; then
            printf "\n  ${DIM}Create a Management API Key in the Zenmux Console${NC}\n"
            zenmux_key=$(prompt_secret "Zenmux Management API Key" validate_zenmux_key) || exit 1
        fi

        # ── Alibaba Token Plan: cookies.txt path or dashboard setup ──
        if [[ "$provider_choice" == "13" || "$provider_choice" == "15" ]]; then
            collect_alibaba_config
            alibaba_enabled="$ALIBABA_SETUP_ENABLED"
            alibaba_cookies_file="$ALIBABA_SETUP_COOKIES_FILE"
            alibaba_region="$ALIBABA_SETUP_REGION"
        fi
    fi

    # ── Dashboard Credentials ──
    printf "\n  ${BOLD}━━━ Dashboard Credentials ━━━${NC}\n\n"

    SETUP_USERNAME=$(prompt_with_default "Dashboard username" "admin")

    local generated_pass
    generated_pass=$(generate_password)
    printf "  Dashboard password ${DIM}[Enter = auto-generate]${NC}: "
    read -u 3 -rs pass_input
    echo ""
    if [[ -z "$pass_input" ]]; then
        SETUP_PASSWORD="$generated_pass"
        printf "  ${GREEN}✓${NC} Generated password: ${BOLD}${SETUP_PASSWORD}${NC}\n"
        printf "  ${YELLOW}Save this password — it won't be shown again${NC}\n"
    else
        SETUP_PASSWORD="$pass_input"
        printf "  ${GREEN}✓${NC} Password set\n"
    fi

    # ── Optional Settings ──
    printf "\n  ${BOLD}━━━ Optional Settings ━━━${NC}\n\n"

    while true; do
        SETUP_PORT=$(prompt_with_default "Dashboard port" "9211")
        if validate_port "$SETUP_PORT" 2>/dev/null; then
            break
        fi
        printf "  ${RED}Must be a number between 1 and 65535${NC}\n"
    done

    local poll_interval
    while true; do
        poll_interval=$(prompt_with_default "Polling interval in seconds" "300")
        if validate_interval "$poll_interval" 2>/dev/null; then
            break
        fi
        printf "  ${RED}Must be a number between 10 and 3600${NC}\n"
    done

    # Close the tty fd (only if we opened it)
    $_opened_fd3 && exec 3<&- || true

    # ── Write .env ──
    {
        echo "# ═══════════════════════════════════════════════════════════════"
        echo "# onWatch Configuration"
        echo "# Generated by installer on $(date -u '+%Y-%m-%d %H:%M:%S UTC')"
        echo "# ═══════════════════════════════════════════════════════════════"
        echo ""

        if [[ -n "$synthetic_key" ]]; then
            echo "# Synthetic API key (https://synthetic.new/settings/api)"
            echo "SYNTHETIC_API_KEY=${synthetic_key}"
            echo ""
        fi

        if [[ -n "$zai_key" ]]; then
            echo "# Z.ai API key (https://www.z.ai/api-keys)"
            echo "ZAI_API_KEY=${zai_key}"
            echo ""
            echo "# Z.ai base URL"
            echo "ZAI_BASE_URL=${zai_base_url}"
            echo ""
        fi

        if [[ -n "$anthropic_token" ]]; then
            echo "# Anthropic token (Claude Code)"
            echo "ANTHROPIC_TOKEN=${anthropic_token}"
            echo ""
        fi

        if [[ -n "$codex_token" ]]; then
            echo "# Codex OAuth token"
            echo "CODEX_TOKEN=${codex_token}"
            echo ""
        fi

        if [[ -n "$opencode_enabled" ]]; then
            echo "# OpenCode (opencode-codex) - reads ~/.local/share/opencode/auth.json (feeds Codex)"
            echo "OPENCODE_ENABLED=true"
            echo ""
        fi

        if [[ -n "$antigravity_enabled" ]]; then
            echo "# Antigravity (Windsurf) - auto-detected from local process"
            echo "ANTIGRAVITY_ENABLED=true"
            echo "# Data source: both | cli (agy) | ide. Change anytime in dashboard settings."
            echo "ANTIGRAVITY_SOURCE=${ANTIGRAVITY_SOURCE:-both}"
            echo ""
        fi

        if [[ -n "$gemini_enabled" ]]; then
            echo "# Gemini CLI - auto-detected from ~/.gemini/oauth_creds.json"
            echo "GEMINI_ENABLED=true"
            echo ""
        fi

        if [[ -n "$grok_enabled" ]]; then
            echo "# Grok (xAI) - auto-detected from ~/.grok/auth.json (or \$GROK_HOME)"
            echo "GROK_ENABLED=true"
            echo ""
        fi

        if [[ -n "$ollama_key" ]]; then
            echo "# Ollama Cloud API key (https://ollama.com/settings/keys)"
            echo "OLLAMA_API_KEY=${ollama_key}"
            echo ""
        fi

        if [[ -n "$muse_key" ]]; then
            echo "# Muse (Meta) API key (or leave unset to auto-detect 'muse login')"
            echo "META_API_KEY=${muse_key}"
            echo ""
        elif [[ -n "$muse_enabled" ]]; then
            echo "# Muse (Meta) - auto-detected from 'muse login'"
            echo "MUSE_ENABLED=true"
            echo ""
        fi

        if [[ -n "$commandcode_key" ]]; then
            echo "# Command Code API key (or leave unset to auto-detect the 'cmd' CLI login)"
            echo "COMMAND_CODE_API_KEY=${commandcode_key}"
            echo ""
        elif [[ -n "$commandcode_enabled" ]]; then
            echo "# Command Code - auto-detected from the 'cmd' CLI login"
            echo "COMMANDCODE_ENABLED=true"
            echo ""
        fi

        if [[ -n "$zenmux_key" ]]; then
            echo "# Zenmux Management API Key (https://zenmux.ai) - see docs/ZENMUX_SETUP.md"
            echo "ZENMUX_MANAGEMENT_API_KEY=${zenmux_key}"
            echo ""
        fi

        if [[ -n "$alibaba_enabled" ]]; then
            echo "# Alibaba Token Plan - see docs/ALIBABA_SETUP.md"
            if [[ -n "$alibaba_cookies_file" ]]; then
                echo "# Path to a cookies.txt export (cookies stay in the file, never in .env)"
                echo "ALIBABA_COOKIES_FILE=$(env_single_quote "$alibaba_cookies_file")"
            else
                echo "# No cookies file yet: add an account in Settings -> Providers after install"
                echo "ALIBABA_ENABLED=true"
            fi
            echo "ALIBABA_REGION=${alibaba_region:-ap-southeast-1}"
            echo ""
        fi

        echo "# Dashboard credentials"
        echo "ONWATCH_ADMIN_USER=${SETUP_USERNAME}"
        echo "ONWATCH_ADMIN_PASS=${SETUP_PASSWORD}"
        echo ""
        echo "# Polling interval in seconds (10-3600)"
        echo "ONWATCH_POLL_INTERVAL=${poll_interval}"
        echo ""
        echo "# Dashboard port"
        echo "ONWATCH_PORT=${SETUP_PORT}"
    } > "$env_file"

    ok "Created ${env_file}"

    # ── Summary ──
    local provider_label
    case "$provider_choice" in
        1) provider_label="Synthetic" ;;
        2) provider_label="Z.ai" ;;
        3) provider_label="Anthropic" ;;
        4) provider_label="Codex" ;;
        5) provider_label="OpenCode" ;;
        6) provider_label="Antigravity" ;;
        7) provider_label="Gemini" ;;
        8) provider_label="Grok" ;;
        9) provider_label="Ollama Cloud" ;;
        10) provider_label="Muse" ;;
        11) provider_label="Command Code" ;;
        12) provider_label="Zenmux" ;;
        13) provider_label="Alibaba Token Plan" ;;
        14)
            # Multiple — build label from selected providers
            local parts=()
            [[ -n "$synthetic_key" ]] && parts+=("Synthetic")
            [[ -n "$zai_key" ]] && parts+=("Z.ai")
            [[ -n "$anthropic_token" ]] && parts+=("Anthropic")
            [[ -n "$codex_token" ]] && parts+=("Codex")
            [[ -n "$opencode_enabled" ]] && parts+=("OpenCode")
            [[ -n "$antigravity_enabled" ]] && parts+=("Antigravity")
            [[ -n "$gemini_enabled" ]] && parts+=("Gemini")
            [[ -n "$grok_enabled" ]] && parts+=("Grok")
            [[ -n "$ollama_key" ]] && parts+=("Ollama Cloud")
            [[ -n "$muse_enabled" || -n "$muse_key" ]] && parts+=("Muse")
            [[ -n "$commandcode_enabled" || -n "$commandcode_key" ]] && parts+=("Command Code")
            [[ -n "$zenmux_key" ]] && parts+=("Zenmux")
            [[ -n "$alibaba_enabled" ]] && parts+=("Alibaba Token Plan")
            provider_label=$(IFS=", "; echo "${parts[*]}")
            ;;
        15) provider_label="All providers" ;;
    esac

    local masked_pass
    masked_pass=$(printf '%*s' ${#SETUP_PASSWORD} '' | tr ' ' '•')

    printf "\n"
    printf "  ${BOLD}┌─ Configuration Summary ──────────────────┐${NC}\n"
    printf "  ${BOLD}│${NC}  Provider:  %-29s${BOLD}│${NC}\n" "$provider_label"
    printf "  ${BOLD}│${NC}  Dashboard: %-29s${BOLD}│${NC}\n" "http://localhost:${SETUP_PORT}"
    printf "  ${BOLD}│${NC}  Username:  %-29s${BOLD}│${NC}\n" "$SETUP_USERNAME"
    printf "  ${BOLD}│${NC}  Password:  %-29s${BOLD}│${NC}\n" "$masked_pass"
    printf "  ${BOLD}│${NC}  Interval:  %-29s${BOLD}│${NC}\n" "${poll_interval}s"
    printf "  ${BOLD}└───────────────────────────────────────────┘${NC}\n"
}

# ─── systemd Service (Linux) ─────────────────────────────────────────
setup_systemd() {
    if [[ "$OS" != "linux" ]]; then return 1; fi
    if ! command -v systemctl &>/dev/null; then
        warn "systemd not found — skipping service setup"
        return 1
    fi

    local svc_dir svc_file

    if [[ "$SYSTEMD_MODE" == "system" ]]; then
        # ── System-wide service (running as root/sudo) ──
        svc_dir="/etc/systemd/system"
        svc_file="${svc_dir}/${SERVICE_NAME}.service"

        cat > "$svc_file" <<EOF
[Unit]
Description=onWatch - AI API Quota Tracker
Documentation=https://github.com/${REPO}
After=network-online.target
Wants=network-online.target
StartLimitBurst=3
StartLimitIntervalSec=120

[Service]
Type=simple
WorkingDirectory=${INSTALL_DIR}
ExecStart=${BIN_DIR}/onwatch --debug
Restart=always
RestartSec=5
StandardOutput=journal
StandardError=journal
SyslogIdentifier=onwatch

[Install]
WantedBy=multi-user.target
EOF

        systemctl daemon-reload 2>/dev/null || true
        systemctl enable onwatch 2>/dev/null || true

        ok "Created system-wide systemd service"
    else
        # ── User service (running without root) ──
        svc_dir="$HOME/.config/systemd/user"
        svc_file="${svc_dir}/${SERVICE_NAME}.service"

        mkdir -p "$svc_dir"

        # Enable lingering so user services persist after logout
        if command -v loginctl &>/dev/null; then
            loginctl enable-linger "$(whoami)" 2>/dev/null || true
        fi

        cat > "$svc_file" <<EOF
[Unit]
Description=onWatch - AI API Quota Tracker
Documentation=https://github.com/${REPO}
After=network-online.target
Wants=network-online.target
StartLimitBurst=3
StartLimitIntervalSec=120

[Service]
Type=simple
WorkingDirectory=${INSTALL_DIR}
ExecStart=${BIN_DIR}/onwatch --debug
Restart=always
RestartSec=5
StandardOutput=journal
StandardError=journal
SyslogIdentifier=onwatch

[Install]
WantedBy=default.target
EOF

        systemctl --user daemon-reload 2>/dev/null || true
        systemctl --user enable onwatch 2>/dev/null || true

        ok "Created systemd user service"
    fi

    local sctl jctl
    sctl="$(_sctl_cmd)"
    jctl="$(_jctl_cmd)"

    echo ""
    printf "  ${DIM}Manage with:${NC}\n"
    printf "    ${CYAN}${sctl} start onwatch${NC}    # Start\n"
    printf "    ${CYAN}${sctl} stop onwatch${NC}     # Stop\n"
    printf "    ${CYAN}${sctl} status onwatch${NC}   # Status\n"
    printf "    ${CYAN}${sctl} restart onwatch${NC}  # Restart\n"
    printf "    ${CYAN}${jctl} -f${NC}   # Logs\n"
    return 0
}

# ─── launchd (macOS) ─────────────────────────────────────────────────
# Without a LaunchAgent nothing brings onWatch back after a reboot or logout,
# so this is offered on every install. The plist itself is written by the
# binary (`onwatch service install`) to keep one source of truth.
LAUNCHD_ENABLED=false

setup_launchd() {
    if [[ "$OS" != "darwin" ]]; then return 1; fi

    local plist="$HOME/Library/LaunchAgents/dev.onllm.onwatch.plist"

    echo ""
    if [[ -f "$plist" ]]; then
        # Reload through launchd after replacement. This also refreshes the
        # plist to point at the newly downloaded binary.
        if "${BIN_DIR}/onwatch" service install; then
            LAUNCHD_ENABLED=true
            ok "Auto-start refreshed and onWatch restarted"
        else
            warn "Auto-start is enabled but could not be reloaded - run 'onwatch service install'"
        fi
        print_macos_hints
        return 0
    fi

    local answer=""
    case "${ONWATCH_AUTOSTART:-}" in
        y|yes|1|true)  answer="y" ;;
        n|no|0|false)  answer="n" ;;
        *)
            if [[ -r /dev/tty ]]; then
                printf "  ${BOLD}Start onWatch automatically at login?${NC} ${DIM}(Y/n)${NC}: "
                if read -r answer < /dev/tty; then
                    # A bare Enter accepts the (Y/n) default.
                    answer="${answer:-y}"
                else
                    # EOF instead of an answer is not consent.
                    answer="n"
                    echo ""
                    info "No answer - auto-start not enabled"
                fi
            else
                # Piped install with no terminal - never block, never assume.
                answer="n"
                info "No terminal for prompts - auto-start not enabled"
            fi
            ;;
    esac

    if [[ "$answer" =~ ^[Yy] ]]; then
        if "${BIN_DIR}/onwatch" service install; then
            LAUNCHD_ENABLED=true
            ok "onWatch will start automatically at login"
        else
            warn "Could not enable auto-start - run 'onwatch service install' later"
        fi
    else
        # Record the decline where the CLI looks for it, so `onwatch setup` and
        # `onwatch update` do not ask again.
        mkdir -p "${INSTALL_DIR}"
        printf 'onwatch service install\n' > "${INSTALL_DIR}/.autostart-declined"
        info "Auto-start skipped - enable later with: onwatch service install"
    fi

    print_macos_hints
    return 0
}

print_macos_hints() {
    printf "  ${DIM}Manage with:${NC}\n"
    printf "    ${CYAN}onwatch${NC}                    # Start (runs in background)\n"
    printf "    ${CYAN}onwatch stop${NC}               # Stop\n"
    printf "    ${CYAN}onwatch status${NC}             # Status\n"
    printf "    ${CYAN}onwatch service status${NC}     # Auto-start state\n"
    printf "    ${CYAN}onwatch service uninstall${NC}  # Disable auto-start\n"
    printf "    ${CYAN}onwatch --debug${NC}            # Run in foreground (logs to stdout)\n"
}

# ─── PATH Setup ──────────────────────────────────────────────────────
setup_path() {
    local path_line="export PATH=\"\$HOME/.onwatch:\$PATH\""
    local shell_rc=""

    # Already in PATH?
    if command -v onwatch &>/dev/null 2>&1; then
        return
    fi

    case "${SHELL:-}" in
        */zsh)  shell_rc="$HOME/.zshrc" ;;
        */bash)
            if [[ -f "$HOME/.bash_profile" ]]; then
                shell_rc="$HOME/.bash_profile"
            else
                shell_rc="$HOME/.bashrc"
            fi
            ;;
    esac

    if [[ -n "$shell_rc" && -f "$shell_rc" ]]; then
        if ! grep -q '\.onwatch' "$shell_rc" 2>/dev/null; then
            printf '\n# onWatch\n%s\n' "$path_line" >> "$shell_rc"
            ok "Added to PATH in ${shell_rc}"
        fi
    else
        warn "Add to your shell profile:"
        printf "    ${CYAN}%s${NC}\n" "$path_line"
    fi

    export PATH="${INSTALL_DIR}:$PATH"
}

# ─── Start Service ───────────────────────────────────────────────────
start_service() {
    local port="${SETUP_PORT:-9211}"
    local username="${SETUP_USERNAME:-admin}"
    local password="${SETUP_PASSWORD}"

    info "Starting onWatch..."

    if [[ "$OS" == "linux" ]] && command -v systemctl &>/dev/null; then
        # ── systemd start ──
        if ! _systemctl start onwatch 2>/dev/null; then
            print_errors "$port"
            return 1
        fi

        sleep 2

        if _systemctl is-active --quiet onwatch 2>/dev/null; then
            ok "onWatch is running"
        else
            print_errors "$port"
            return 1
        fi
    elif [[ "$LAUNCHD_ENABLED" == true ]]; then
        # ── launchd start (macOS) ──
        # Service install already verified startup after bootstrap; starting a
        # second copy here could compete with the managed job.
        ok "onWatch is running (managed by launchd)"
    elif [[ "$OS" == "darwin" && -f "$HOME/Library/LaunchAgents/dev.onllm.onwatch.plist" ]]; then
        # A failed bootstrap or verification must not race a pending launchd retry.
        warn "Could not verify launchd startup - run 'onwatch service install'"
        return 1
    else
        # ── Direct start (macOS without auto-start / Linux without systemd) ──
        cd "$INSTALL_DIR"
        if "${BIN_DIR}/onwatch" 2>&1; then
            sleep 1
            ok "onWatch is running in background"
        else
            print_errors "$port"
            return 1
        fi
    fi

    echo ""
    printf "  ${GREEN}${BOLD}Dashboard: http://localhost:${port}${NC}\n"
    if [[ -n "$password" ]]; then
        printf "  ${DIM}Login with: ${username} / ${password}${NC}\n"
    else
        printf "  ${DIM}Login with: ${username} / <your configured password>${NC}\n"
    fi
    return 0
}

# ─── Print Errors ────────────────────────────────────────────────────
print_errors() {
    local port="${1:-9211}"

    echo ""
    printf "  ${RED}${BOLD}onWatch failed to start${NC}\n"

    # Show systemd status/logs on Linux
    if [[ "$OS" == "linux" ]] && command -v systemctl &>/dev/null; then
        echo ""
        printf "  ${DIM}Service status:${NC}\n"
        _systemctl status onwatch --no-pager 2>&1 | head -12 | sed 's/^/    /' || true
        echo ""
        printf "  ${DIM}Recent logs:${NC}\n"
        _journalctl -n 10 --no-pager 2>&1 | sed 's/^/    /' || true
    fi

    echo ""
    printf "  ${BOLD}Common issues:${NC}\n\n"

    printf "  ${YELLOW}1.${NC} Port ${port} already in use\n"
    printf "     Change ONWATCH_PORT in ${CYAN}${INSTALL_DIR}/.env${NC}\n"
    printf "     Check what's using it: ${CYAN}lsof -i :${port}${NC}\n\n"

    printf "  ${YELLOW}2.${NC} Invalid API key\n"
    printf "     Synthetic: ${CYAN}https://synthetic.new/settings/api${NC}\n"
    printf "     Z.ai:      ${CYAN}https://www.z.ai/api-keys${NC}\n\n"

    printf "  ${YELLOW}3.${NC} Network error\n"
    printf "     Verify you can reach the API endpoints\n\n"

    if [[ "$OS" == "linux" ]] && command -v systemctl &>/dev/null; then
        printf "  ${DIM}Full logs: $(_jctl_cmd) -f${NC}\n"
    else
        printf "  ${DIM}Debug mode: onwatch --debug${NC}\n"
    fi
}

# ─── Main ─────────────────────────────────────────────────────────────
# ─── GitHub star ────────────────────────────────────────────────────
# Offered once (remembered in .star-prompted, shared with `onwatch setup`)
# when the gh CLI is logged in and the repo is not starred yet. Yes is the
# default, also for unattended installs with no terminal. ONWATCH_STAR=no
# is the opt-out.
offer_github_star() {
    case "${ONWATCH_STAR:-}" in n|no|0|false) return 0 ;; esac
    local marker="${INSTALL_DIR}/.star-prompted"
    [[ -f "$marker" ]] && return 0
    command -v gh >/dev/null 2>&1 || return 0
    gh auth status >/dev/null 2>&1 || return 0
    gh api "user/starred/${REPO}" >/dev/null 2>&1 && return 0   # already starred

    local answer="y"
    if [[ -r /dev/tty ]]; then
        echo ""
        printf "  ${BOLD}Star onWatch on GitHub to support the project?${NC} ${DIM}(Y/n)${NC}: "
        if ! read -r answer < /dev/tty; then
            echo ""
            answer="y"   # EOF: the default applies
        fi
        answer="${answer:-y}"
    else
        info "No terminal - starring ${REPO} (set ONWATCH_STAR=no to skip)"
    fi
    echo "asked" > "$marker" 2>/dev/null || true
    if [[ "$answer" =~ ^[Yy] ]]; then
        if gh repo star "${REPO}" >/dev/null 2>&1; then
            ok "Thanks for the star!"
        else
            warn "Could not star the repo - try: gh repo star ${REPO}"
        fi
    fi
}

main() {
    parse_args "$@"

    printf "\n"
    printf "  ${BOLD}onWatch Installer${NC}\n"
    printf "  ${DIM}https://github.com/${REPO}${NC}\n"
    printf "\n"

    # Detect platform
    detect_platform
    info "Platform: ${BOLD}${PLATFORM}${NC}"

    # Migrate from SynTrack if old installation exists
    migrate_from_syntrack

    # Detect root/sudo — determines system-wide vs user systemd service
    if [[ "${EUID:-$(id -u)}" -eq 0 ]]; then
        SYSTEMD_MODE="system"
        info "Running as root — will create system-wide service"
    fi

    # Create directories
    mkdir -p "${INSTALL_DIR}" "${BIN_DIR}" "${INSTALL_DIR}/data"

    # Stop existing instance if upgrading
    stop_existing

    # Download binary
    download

    # Create wrapper (so .env is always found)
    create_wrapper

    # Interactive .env configuration (skipped if .env already exists)
    interactive_setup

    # Set up service management
    echo ""
    if [[ "$OS" == "linux" ]]; then
        setup_systemd || true
    elif [[ "$OS" == "darwin" ]]; then
        setup_launchd || true
    fi

    # Add to PATH
    setup_path

    # Start the service
    echo ""
    start_service || true

    offer_github_star

    printf "\n  ${GREEN}${BOLD}Installation complete${NC}\n\n"
}

main "$@"
