#!/usr/bin/env bash
# Skadia — Initial Setup Script
#
# Run before first `podman compose up -d`.
# Safe to re-run — skips already-configured steps.
#
# Usage:
#   ./scripts/setup.sh              # interactive
#   ./scripts/setup.sh --quiet      # non-interactive (CI/automation)
#   ./scripts/setup.sh --reconfigure  # re-ask all questions (secrets are never overwritten)
#   ./scripts/setup.sh --quiet --init-garage  # also initialize local Garage S3 without prompting

set -euo pipefail

# Bash 5.2 and later replace an "&" in ${text//old/new} with the matched text.
# Passwords and tokens have to go in as they are.
shopt -u patsub_replacement 2>/dev/null || true

QUIET=false
RECONFIG=false
INIT_GARAGE_FLAG=false
CLI_TARGET=""
CLI_RUNTIME=""
while [ "$#" -gt 0 ]; do
    arg="$1"
    case "$arg" in
        --quiet)       QUIET=true ;;
        --reconfigure) RECONFIG=true ;;
        --init-garage) INIT_GARAGE_FLAG=true ;;
        --target)
            shift
            CLI_TARGET="${1:-}"
            ;;
        --target=*)    CLI_TARGET="${arg#--target=}" ;;
        --runtime)
            shift
            CLI_RUNTIME="${1:-}"
            ;;
        --runtime=*)   CLI_RUNTIME="${arg#--runtime=}" ;;
        *)
            echo "ERROR: unknown argument: $arg" >&2
            exit 1
            ;;
    esac
    shift
done

# Optional environment override for quiet server installs.
SKADIA_SERVER_TLS_MODE_FROM_ENV="${SKADIA_SERVER_TLS_MODE:-}"

PROJECT_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$PROJECT_ROOT"

# shellcheck source=scripts/lib/secure_env.sh
source "$PROJECT_ROOT/scripts/lib/secure_env.sh"
# shellcheck source=scripts/lib/runtime.sh
source "$PROJECT_ROOT/scripts/lib/runtime.sh"
# shellcheck source=scripts/lib/secret_gen.sh
source "$PROJECT_ROOT/scripts/lib/secret_gen.sh"

# ─── Colors ───────────────────────────────────────────────────────────────────

RED='\033[0;31m'
GREEN='\033[0;32m'
YELLOW='\033[1;33m'
BLUE='\033[0;34m'
CYAN='\033[0;36m'
BOLD='\033[1m'
NC='\033[0m'

info()    { echo -e "${BLUE}[INFO]${NC}  $*"; }
ok()      { echo -e "${GREEN}[OK]${NC}    $*"; }
warn()    { echo -e "${YELLOW}[WARN]${NC}  $*"; }
error()   { echo -e "${RED}[ERROR]${NC} $*"; }
step()    { echo -e "\n${BOLD}${CYAN}══ $* ${NC}"; }
skipped() { echo -e "${GREEN}[OK]${NC}    $* — already configured, skipping."; }

# Setup collects all values in a draft and replaces .env once, after the last
# check (install_setup_files). SETUP_ENV is the file values are read from and
# written to. The private draft directory is removed however the run ends.
SETUP_ENV=".env"
SETUP_DRAFT_DIR=""

# When Git Bash was launched from Explorer or PowerShell, its window closes as
# soon as the script ends, including after an error, and the output would never
# be seen. Pause on exit in interactive Windows sessions.
finish_setup() {
    local status=$?
    [ -z "$SETUP_DRAFT_DIR" ] || rm -rf "$SETUP_DRAFT_DIR" || true
    if [ "$SETUP_ENV" != ".env" ]; then
        warn "Setup did not finish. .env, garage/garage.toml and the HTTPS redirect were not changed." || true
    fi
    if ! $QUIET && secure_env_is_windows_bash && [ -t 0 ]; then
        echo ""
        read -rp "Press Enter to close this window..." _close_window || true
    fi
    return "$status"
}
trap finish_setup EXIT

# ─── Intro ────────────────────────────────────────────────────────────────────

echo ""
echo -e "${BOLD}Skadia Initial Setup${NC}"
echo "───────────────────────────────────────────────────────────────────────────"
echo "Experienced users: You can skip this wizard and configure .env directly."
echo "See .env.example for all available options."
echo "This script is safe to re-run — it skips already-configured steps."
if $RECONFIG; then
    echo -e "${YELLOW}--reconfigure: all prompts will be re-asked (secrets are never overwritten).${NC}"
fi
echo "───────────────────────────────────────────────────────────────────────────"
echo ""

# ─── Helper: set or update a key in .env ─────────────────────────────────────

# ascii_matches VALUE REGEX — bash regex match in the C locale, so ranges such
# as [A-Za-z] never accept non-ASCII letters (the API checks ASCII only).
ascii_matches() (
    LC_ALL=C
    [[ "$1" =~ $2 ]]
)

# byte_length VALUE — length in bytes, matching Go's len() in the API checks.
byte_length() (
    LC_ALL=C
    printf '%s\n' "${#1}"
)

# env_value_safe VALUE — false when Compose would change the value while
# reading .env: "$" starts variable interpolation, "#" can start a comment,
# quotes and backslashes change quoting, and outer whitespace is trimmed.
env_value_safe() {
    local value="$1"
    case "$value" in
        *'$'*|*'#'*|*"'"*|*'"'*|*'`'*|*'\'*) return 1 ;;
        [[:space:]]*|*[[:space:]]) return 1 ;;
    esac
    return 0
}
ENV_VALUE_SAFE_HINT='Do not use $ # quotes backticks or backslashes, or leading/trailing spaces: .env values are read by Docker/Podman Compose, which would change them.'

# env_set KEY VALUE — sets or replaces KEY=VALUE in .env (also handles commented-out lines)
env_set() {
    local key="$1"
    local value="$2"
    SECURE_ENV_LABEL=".env" secure_env_set "$SETUP_ENV" "$key" "$value" "$QUIET"
}

# env_get KEY — prints current value (empty string if not set or commented out)
env_get() {
    local key="$1"
    secure_env_get "$SETUP_ENV" "$key"
}

# env_get_raw KEY — prints the text as written, to copy it to another key or edit it
env_get_raw() {
    local key="$1"
    secure_env_get_raw "$SETUP_ENV" "$key"
}

# env_replace_password URL_KEY OLD NEW — replaces a password inside a database URL
env_replace_password() {
    local url
    url="$(env_get_raw "$1")"
    url="${url//"$2"/$3}"
    if [[ "$url" != *"$3"* ]]; then
        error "Could not replace the placeholder password in $1. Set your own password there, then re-run setup."
        exit 1
    fi
    env_set "$1" "$url"
}

# env_is_set KEY — returns 0 if key exists with a non-empty value
env_is_set() {
    local key="$1"
    secure_env_is_set "$SETUP_ENV" "$key"
}

env_is_set_or_file() {
    local key="$1"
    env_is_set "$key" || env_is_set "${key}_FILE"
}

# env_get_secret_or_file KEY [READER] — READER is env_get (default) or env_get_raw
env_get_secret_or_file() {
    local key="$1"
    local reader="${2:-env_get}"
    local file
    file="$(env_get "${key}_FILE")"
    if [ -n "$file" ]; then
        if [ ! -r "$file" ]; then
            error "${key}_FILE points to an unreadable file: $file"
            exit 1
        fi
        sed -n '1p' "$file"
        return 0
    fi
    "$reader" "$key"
}

env_key_exists() {
    local key="$1"
    grep -q "^${key}=" "$SETUP_ENV" 2>/dev/null
}

path_contains_parent_traversal() {
    local path="$1"
    case "$path" in
        ".."|"../"*|*/".."|*/"../"*) return 0 ;;
        *) return 1 ;;
    esac
}

canonicalize_path() {
    local raw="$1"
    local path
    local probe
    local suffix=""
    local base

    case "$raw" in
        /*) path="$raw" ;;
        *) path="$PROJECT_ROOT/$raw" ;;
    esac

    if command -v realpath >/dev/null 2>&1; then
        realpath -m "$path" 2>/dev/null && return 0
    fi

    probe="$path"
    while [ ! -e "$probe" ] && [ "$probe" != "/" ]; do
        suffix="/$(basename "$probe")$suffix"
        probe="$(dirname "$probe")"
    done

    if [ -d "$probe" ]; then
        base="$(cd "$probe" && pwd -P)"
    else
        base="$(cd "$(dirname "$probe")" && pwd -P)/$(basename "$probe")"
    fi
    printf '%s%s\n' "$base" "$suffix"
}

# The state all decisions are based on, to notice a change by someone else.
SETUP_DRAFT_DIR="$(umask 077 && mktemp -d .env.setup.XXXXXXXXXX)"
if [ -f .env ]; then
    secure_env_install_from_example .env "$SETUP_DRAFT_DIR/before"
    SETUP_ENV="$SETUP_DRAFT_DIR/before"
fi

SECURE_ENV_LABEL=".env" secure_env_require_unique_keys "$SETUP_ENV"

DEPLOYMENT_TARGET="${CLI_TARGET:-${SKADIA_DEPLOYMENT_TARGET:-}}"
if [ -z "$DEPLOYMENT_TARGET" ]; then
    DEPLOYMENT_TARGET="$(env_get "SKADIA_DEPLOYMENT_TARGET")"
fi
DEPLOYMENT_TARGET="${DEPLOYMENT_TARGET:-compose}"

case "$DEPLOYMENT_TARGET" in
    compose) ;;
    kubernetes)
        echo "Kubernetes deployment is planned but not supported by scripts/setup.sh yet."
        echo "This target requires separate manifests, persistent-volume sizing, ingress, and secret management."
        exit 1
        ;;
    *)
        error "SKADIA_DEPLOYMENT_TARGET must be compose or kubernetes; got '$DEPLOYMENT_TARGET'"
        exit 1
        ;;
esac

SKADIA_DATA_ROOT_VALUE=""
if [ "${SKADIA_DATA_ROOT+x}" = "x" ]; then
    SKADIA_DATA_ROOT_VALUE="$SKADIA_DATA_ROOT"
elif env_key_exists "SKADIA_DATA_ROOT"; then
    SKADIA_DATA_ROOT_VALUE="$(env_get "SKADIA_DATA_ROOT")"
else
    SKADIA_DATA_ROOT_VALUE="./data"
fi
if [ -z "$SKADIA_DATA_ROOT_VALUE" ]; then
    error "SKADIA_DATA_ROOT must not be empty."
    exit 1
fi
if path_contains_parent_traversal "$SKADIA_DATA_ROOT_VALUE"; then
    error "SKADIA_DATA_ROOT must not contain parent-directory traversal: $SKADIA_DATA_ROOT_VALUE"
    exit 1
fi
DATA_ROOT="${SKADIA_DATA_ROOT_VALUE%/}"
if [ -z "$DATA_ROOT" ]; then
    DATA_ROOT="/"
fi
DATA_ROOT_CANONICAL="$(canonicalize_path "$SKADIA_DATA_ROOT_VALUE")"
PROJECT_ROOT_CANONICAL="$(canonicalize_path "$PROJECT_ROOT")"
case "$DATA_ROOT_CANONICAL" in
    "/")
        error "SKADIA_DATA_ROOT must not point at the filesystem root."
        exit 1
        ;;
esac
if [ "$DATA_ROOT_CANONICAL" = "$PROJECT_ROOT_CANONICAL" ]; then
    error "SKADIA_DATA_ROOT must not point at the repository root."
    exit 1
fi

# require_secret VALUE NAME — aborts when secret generation produced nothing.
require_secret() {
    local value="$1"
    local name="$2"
    if [ -z "$value" ]; then
        error "Could not generate $name: no working random generator (openssl, xxd, or od)."
        exit 1
    fi
}

profile_list_contains() {
    local list="$1"
    local needle="$2"
    local item
    IFS=',' read -ra _profile_items <<< "$list"
    for item in "${_profile_items[@]}"; do
        item="${item//[[:space:]]/}"
        if [ "$item" = "$needle" ]; then
            return 0
        fi
    done
    return 1
}

profile_list_remove() {
    local list="$1"
    local remove="$2"
    local item
    local result=""
    IFS=',' read -ra _profile_items <<< "$list"
    for item in "${_profile_items[@]}"; do
        item="${item//[[:space:]]/}"
        if [ -z "$item" ] || [ "$item" = "$remove" ]; then
            continue
        fi
        result="${result:+$result,}$item"
    done
    printf '%s\n' "$result"
}

profile_list_prepend_missing() {
    local list="$1"
    local add="$2"
    if profile_list_contains "$list" "$add"; then
        printf '%s\n' "$list"
    elif [ -n "$list" ]; then
        printf '%s,%s\n' "$add" "$list"
    else
        printf '%s\n' "$add"
    fi
}

profile_list_append_missing() {
    local list="$1"
    local add="$2"
    if profile_list_contains "$list" "$add"; then
        printf '%s\n' "$list"
    elif [ -n "$list" ]; then
        printf '%s,%s\n' "$list" "$add"
    else
        printf '%s\n' "$add"
    fi
}

is_local_garage_endpoint() {
    local endpoint="${1%/}"
    case "$endpoint" in
        "http://garage:3900"|"https://garage:3900"|"http://localhost:3900"|"http://127.0.0.1:3900") return 0 ;;
        *) return 1 ;;
    esac
}

storage_effective_backend_from_values() {
    local mode="$1"
    local backend="$2"
    local provider="$3"
    case "$mode" in
        local) printf 'local\n'; return 0 ;;
        s3|s3-*) printf 's3\n'; return 0 ;;
    esac
    case "$backend" in
        local|s3) printf '%s\n' "$backend"; return 0 ;;
    esac
    case "$provider" in
        local-garage|external) printf 's3\n'; return 0 ;;
    esac
    printf '\n'
}

storage_effective_backend() {
    storage_effective_backend_from_values \
        "$(env_get "SKADIA_STORAGE_MODE")" \
        "$(env_get "STORAGE_BACKEND")" \
        "$(env_get "SKADIA_S3_PROVIDER")"
}

render_garage_config() {
    local template="$1"
    local target="$2"
    local content
    local rpc_secret
    local admin_token
    local tmpdir
    local tmp

    rpc_secret="$(env_get "GARAGE_RPC_SECRET")"
    admin_token="$(env_get "GARAGE_ADMIN_TOKEN")"
    content="$(< "$template")"
    content="${content//\$\{GARAGE_RPC_SECRET\}/$rpc_secret}"
    content="${content//\$\{GARAGE_ADMIN_TOKEN\}/$admin_token}"
    tmpdir="$(secure_env_tmp_dir_for_file "$target")"
    tmp="$tmpdir/garage.toml"
    printf '%s\n' "$content" > "$tmp"
    chmod 0600 "$tmp"
    mv "$tmp" "$target"
    rmdir "$tmpdir" 2>/dev/null || rm -rf "$tmpdir"
    chmod 0600 "$target"
}

# garage_toml_value FILE KEY — prints the quoted value of KEY = "..." in FILE.
garage_toml_value() {
    awk -v key="$2" '$0 ~ "^" key "[[:space:]]*=" { sub(/^[^=]*=[[:space:]]*"/, ""); sub(/"[[:space:]]*$/, ""); print; exit }' "$1"
}

# render_garage_template TEMPLATE RPC_SECRET ADMIN_TOKEN — prints the rendered config.
render_garage_template() {
    local content
    content="$(< "$1")"
    content="${content//\$\{GARAGE_RPC_SECRET\}/$2}"
    content="${content//\$\{GARAGE_ADMIN_TOKEN\}/$3}"
    printf '%s\n' "$content"
}

# check_private_file FILE — stops a quiet run when others can read FILE, but does
# not change the mode yet. A link would be replaced by a file, so it is refused.
check_private_file() {
    if $QUIET || [ -L "$1" ]; then
        secure_env_ensure_private "$1" true
    fi
}

# ensure_garage_config — renders a missing or outdated garage.toml into the draft
ensure_garage_config() {
    local file_rpc
    local file_token
    if [ -f garage/garage.toml ]; then
        check_private_file garage/garage.toml
        file_rpc="$(garage_toml_value garage/garage.toml rpc_secret)"
        file_token="$(garage_toml_value garage/garage.toml admin_token)"
        if [ -f garage/garage.toml.template ] \
            && { [ "$file_rpc" != "$(env_get "GARAGE_RPC_SECRET")" ] || [ "$file_token" != "$(env_get "GARAGE_ADMIN_TOKEN")" ]; }; then
            # Only an unmodified copy of the template is rewritten; hand-edited
            # configs are left alone.
            if [ "$(render_garage_template garage/garage.toml.template "$file_rpc" "$file_token")" = "$(< garage/garage.toml)" ]; then
                render_garage_config garage/garage.toml.template "$SETUP_DRAFT_DIR/garage.toml"
                ok "Regenerated garage/garage.toml with GARAGE_RPC_SECRET / GARAGE_ADMIN_TOKEN from .env."
                info "Restart Garage if it is running: ./scripts/compose.sh restart garage"
            else
                warn "garage/garage.toml was edited and does not use GARAGE_RPC_SECRET / GARAGE_ADMIN_TOKEN from .env; leaving it unchanged."
            fi
            return
        fi
        ok "garage/garage.toml already exists."
        return
    fi

    if [ -f garage/garage.toml.template ]; then
        render_garage_config garage/garage.toml.template "$SETUP_DRAFT_DIR/garage.toml"
        ok "Generated garage/garage.toml from template."
    else
        warn "garage/garage.toml.template not found — configure Garage manually."
    fi
}

render_https_redirect_config() {
    cat > "$SETUP_DRAFT_DIR/redirect.yml" <<'TRAEFIK_EOF'
# Generated by scripts/setup.sh. The setup script may replace or remove this file.
http:
  middlewares:
    https-redirect:
      redirectScheme:
        scheme: https
        permanent: true
  routers:
    http-catchall:
      entryPoints:
        - web
      rule: HostRegexp(`.+`)
      middlewares:
        - https-redirect
      service: dummy
      priority: 1
  services:
    dummy:
      loadBalancer:
        servers:
          - url: "http://localhost:1"
TRAEFIK_EOF
}

remove_generated_redirect_config() {
    if [ ! -f traefik/dynamic/redirect.yml ]; then
        return
    fi
    if grep -q "Generated by scripts/setup.sh" traefik/dynamic/redirect.yml; then
        rm -f traefik/dynamic/redirect.yml
    else
        warn "traefik/dynamic/redirect.yml exists and was not generated by setup.sh; leaving it unchanged."
    fi
}

stop_after_env_update() {
    error ".env is already updated, but $1 could not be brought up to date. Fix the cause, then re-run setup."
    exit 1
}

# install_setup_files — replaces .env with the draft, then puts the files that
# depend on it in place. Nothing before this call changes any of them.
install_setup_files() {
    local toml="garage/garage.toml"
    local redirect="traefik/dynamic/redirect.yml"
    local blocked=""

    if $GARAGE_INIT_REQUIRED; then
        ensure_garage_config
    fi
    mkdir -p traefik/dynamic
    [ ! -f "$SETUP_DRAFT_DIR/garage.toml" ] || [ -w garage ] || blocked="$toml"
    [ ! -f "$SETUP_DRAFT_DIR/redirect.yml" ] || [ -w "$redirect" ] || { [ ! -e "$redirect" ] && [ -w traefik/dynamic ]; } || blocked="$redirect"
    [ -f "$SETUP_DRAFT_DIR/redirect.yml" ] || [ -w traefik/dynamic ] \
        || ! grep -q "Generated by scripts/setup.sh" "$redirect" 2>/dev/null || blocked="$redirect"
    if [ -n "$blocked" ]; then
        error "Cannot write $blocked. .env was not changed; fix the permissions, then re-run setup."
        exit 1
    fi
    if [ -d .env ] || [ "$(cat .env 2>/dev/null; echo "$?")" != "$(cat "$SETUP_DRAFT_DIR/before" 2>/dev/null; echo "$?")" ]; then
        error ".env was changed while setup was running and was not overwritten. Re-run setup."
        exit 1
    fi

    mv -f "$SETUP_ENV" .env
    SETUP_ENV=".env"
    if [ -f "$SETUP_DRAFT_DIR/garage.toml" ]; then
        mv -f "$SETUP_DRAFT_DIR/garage.toml" "$toml" || stop_after_env_update "$toml"
    fi
    if $GARAGE_INIT_REQUIRED && [ -f "$toml" ]; then
        secure_env_ensure_private "$toml" "$QUIET" || stop_after_env_update "$toml"
    fi
    if [ -f "$SETUP_DRAFT_DIR/redirect.yml" ]; then
        cat "$SETUP_DRAFT_DIR/redirect.yml" > "$redirect" || stop_after_env_update "$redirect"
    else
        remove_generated_redirect_config || stop_after_env_update "$redirect"
    fi
}

# ─── Step 0: OS Detection ─────────────────────────────────────────────────────

step "Step 0: OS Detection"

OS="$(uname -s)"

case "$OS" in
    Linux)
        if grep -qi microsoft /proc/version 2>/dev/null; then
            info "WSL2 detected."
            if grep -qE '^/mnt/[A-Za-z]/' <<<"$PROJECT_ROOT"; then
                warn "Your project is on the Windows filesystem (/mnt/<drive>/)."
                warn "Move your project to the Linux filesystem for acceptable I/O performance."
                warn "Recommended: mv '$PROJECT_ROOT' ~/skadia && cd ~/skadia"
                if ! $QUIET; then
                    read -rp "Continue anyway? (y/N) " _choice
                    [[ "$_choice" =~ ^[Yy] ]] || exit 1
                fi
            else
                ok "Project is on Linux filesystem — WSL2 performance is acceptable."
            fi
        else
            ok "Linux detected."
        fi
        ;;
    Darwin)
        warn "macOS detected. The standard compose workflow is supported on Linux; macOS should be treated as experimental."
        ;;
    MINGW*|MSYS*|CYGWIN*)
        info "Windows ($OS / Git Bash) detected."
        warn "Running directly on Windows host drives uses Docker Desktop bind mounts (slower I/O and no POSIX file modes)."
        warn "For best PostgreSQL durability and I/O performance, consider cloning into a native WSL2 Linux filesystem (e.g. ~/skadia)."
        ;;
    *)
        warn "Unknown OS: $OS — proceeding anyway."
        ;;
esac

# ─── Step 1: Prerequisites ────────────────────────────────────────────────────

step "Step 1: Prerequisites"

RUNTIME=""
REQUESTED_RUNTIME="${CLI_RUNTIME:-${SKADIA_CONTAINER_RUNTIME:-}}"
if [ -z "$REQUESTED_RUNTIME" ]; then
    REQUESTED_RUNTIME="$(env_get "SKADIA_CONTAINER_RUNTIME")"
fi
REQUESTED_RUNTIME="${REQUESTED_RUNTIME:-auto}"
case "$REQUESTED_RUNTIME" in
    auto|"") ;;
    docker|podman) ;;
    *)
        error "SKADIA_CONTAINER_RUNTIME must be auto, docker, or podman; got '$REQUESTED_RUNTIME'"
        exit 1
        ;;
esac

_existing_socket_hint="$(env_get "DOCKER_SOCKET")"
RUNTIME="$(skadia_resolve_runtime "$REQUESTED_RUNTIME" "$_existing_socket_hint" || true)"

if [ -z "$RUNTIME" ]; then
    error "$(skadia_runtime_unavailable_message "$REQUESTED_RUNTIME")"
    exit 1
fi
ok "Using: $RUNTIME compose ($($RUNTIME compose version --short 2>/dev/null || echo 'unknown'))"

if ! skadia_secret_generator_available; then
    error "No random generator found. Install OpenSSL (recommended) or xxd/coreutils od, then re-run setup."
    exit 1
fi
if ! command -v openssl >/dev/null 2>&1; then
    warn "openssl not found — using a /dev/urandom fallback for secret generation."
fi

SKADIA_SELECTED_CONTAINER_RUNTIME="$RUNTIME"
SKADIA_SELECTED_CONTAINER_USER="$(id -u):$(id -g)"
if secure_env_is_windows_bash && [ "$RUNTIME" = "docker" ]; then
    SKADIA_SELECTED_CONTAINER_USER="0:0"
fi
SKADIA_SELECTED_DOCKER_SOCKET=""
SKADIA_SELECTED_API_USERNS_MODE=""
SKADIA_SELECTED_ML_USERNS_MODE=""
SKADIA_SELECTED_VOLUME_OPTS_RW_PRIVATE=""
SKADIA_SELECTED_VOLUME_OPTS_RW_SHARED=""
SKADIA_SELECTED_VOLUME_OPTS_RO_PRIVATE=":ro"
SKADIA_SELECTED_VOLUME_OPTS_RO_SHARED=":ro"
if command -v getenforce >/dev/null 2>&1; then
    _selinux_state="$(getenforce 2>/dev/null || true)"
    if [ "$_selinux_state" = "Enforcing" ] || [ "$_selinux_state" = "Permissive" ]; then
        SKADIA_SELECTED_VOLUME_OPTS_RW_PRIVATE=":Z"
        SKADIA_SELECTED_VOLUME_OPTS_RW_SHARED=":z"
        SKADIA_SELECTED_VOLUME_OPTS_RO_PRIVATE=":ro,Z"
        SKADIA_SELECTED_VOLUME_OPTS_RO_SHARED=":ro,z"
    fi
fi
case "$RUNTIME" in
    docker)
        _existing_docker_socket="$(env_get "DOCKER_SOCKET")"
        if [[ "${DOCKER_HOST:-}" == unix://* ]]; then
            SKADIA_SELECTED_DOCKER_SOCKET="${DOCKER_HOST#unix://}"
        elif [ -n "$_existing_docker_socket" ]; then
            SKADIA_SELECTED_DOCKER_SOCKET="$_existing_docker_socket"
        else
            SKADIA_SELECTED_DOCKER_SOCKET="/var/run/docker.sock"
        fi
        ;;
    podman)
        _podman_socket="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}/podman/podman.sock"
        SKADIA_SELECTED_DOCKER_SOCKET="$_podman_socket"
        if [ "$(id -u)" != "0" ]; then
            SKADIA_SELECTED_API_USERNS_MODE="keep-id"
            SKADIA_SELECTED_ML_USERNS_MODE="keep-id"
        fi
        ;;
esac

prepare_private_runtime_dir() {
    local dir="$1"
    prepare_api_writable_runtime_path "$dir" 0700
}

prepare_optional_runtime_dirs() {
    local d
    local optional_dirs=()

    if [ "$DEPLOYMENT_PROFILE" = "full" ]; then
        optional_dirs+=(
            "$DATA_ROOT/routing"
            "$DATA_ROOT/osm"
            "$DATA_ROOT/dem"
            "$DATA_ROOT/ml"
            "$DATA_ROOT/ollama"
            "$DATA_ROOT/models"
            "$DATA_ROOT/tiles"
            "$DATA_ROOT/offline-map"
            "$DATA_ROOT/profiles/badrouter"
        )
    fi
    if $GARAGE_INIT_REQUIRED; then
        optional_dirs+=(
            "$DATA_ROOT/garage/meta"
            "$DATA_ROOT/garage/data"
        )
    fi

    for d in "${optional_dirs[@]}"; do
        mkdir -p "$d"
    done

    if [ "$DEPLOYMENT_PROFILE" = "full" ]; then
        prepare_api_writable_runtime_path "$DATA_ROOT/ml" 0755
        prepare_api_writable_runtime_path "$DATA_ROOT/offline-map" 0755
    fi

    if [ -f "$DATA_ROOT/litellm/config.yaml" ]; then
        warn "Legacy $DATA_ROOT/litellm/config.yaml detected — LiteLLM has been removed and this file may contain old plaintext LLM API keys."
        warn "Remove it and any orphaned container with: rm -rf \"$DATA_ROOT/litellm\" (or: podman unshare rm -rf \"$DATA_ROOT/litellm\" if owned by a rootless sub-UID) && podman compose up -d --remove-orphans (rotate exposed provider keys)."
    fi

    if $GARAGE_INIT_REQUIRED && [ "${FS_TYPE:-}" = "btrfs" ]; then
        if check_nocow "$DATA_ROOT/garage/meta"; then
            ok "$DATA_ROOT/garage/meta — nocow already set."
        elif set_nocow "$DATA_ROOT/garage/meta"; then
            ok "$DATA_ROOT/garage/meta — nocow set."
        else
            error "$DATA_ROOT/garage/meta — failed to set nocow. Run manually:"
            error "  sudo chattr +C $(canonicalize_path "$DATA_ROOT/garage/meta")"
            exit 1
        fi
    fi
}

prepare_api_writable_runtime_path() {
    local path="$1"
    local mode="$2"
    if skadia_make_api_writable "$path" "$mode" "$RUNTIME"; then
        return
    fi

    error "Cannot make $path writable for the host user and API/ML keep-id containers."
    error "Check ownership manually, then re-run setup. With rootless Podman, this usually repairs it:"
    error "  podman unshare chown 0:0 $path && chmod $mode $path"
    exit 1
}

seed_brouter_profiles() {
    local src="$PROJECT_ROOT/config/brouter/profiles"
    local dest="$DATA_ROOT/brouter/profiles"

    [ -d "$src" ] || return 0
    [ "$(canonicalize_path "$src")" != "$(canonicalize_path "$dest")" ] || return 0
    # An existing lookups.dat stays: the router of the previous release may
    # still use it. The brouter-profile-init container replaces it.
    if ! sh "$PROJECT_ROOT/config/brouter/install-profiles.sh" --missing-only "$src" "$dest" "$DATA_ROOT/brouter/segments"; then
        warn "The BRouter files in $dest are not complete. The brouter-profile-init container tries again at the next start; if the error above remains, the API and BRouter do not start."
    fi
}

# Activate local git hooks (.githooks/pre-commit + helper hooks). Catches
# secrets, personal fitness tracks, public-surface privacy slips, and internal
# workflow wording before they reach the remote. CI runs the generic rules from
# .github/workflows/pre-commit-guard.yml; per-clone private patterns stay local.
# A repository where scripts/dev/install-guard.sh installed the guard (it
# records skadia.guard.installRecord in the repository's own config file)
# keeps core.hooksPath unset: git runs the guard's hook stubs only then.
activate_git_hooks() {
    (
        unset GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR GIT_INDEX_FILE GIT_OBJECT_DIRECTORY \
            GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CONFIG GIT_NAMESPACE GIT_REPLACE_REF_BASE GIT_PREFIX
        local root=$1 common_dir top current scope installed=0 effective
        if ! top=$(git -C "$root" rev-parse --show-toplevel 2>/dev/null); then
            info "Not a git checkout — skipping git hook activation."
            return 0
        fi
        if [[ ! $top -ef $root ]]; then
            warn "git hooks: run setup from the intended checkout root."
            return 1
        fi
        if [[ ! -x $root/.githooks/pre-commit || ! -x $root/.githooks/public-content-guard || ! -x $root/.githooks/commit-msg ]]; then
            warn ".githooks/pre-commit, .githooks/public-content-guard, or .githooks/commit-msg not found or not executable — git hooks NOT activated."
            return 0
        fi
        if ! common_dir=$(git -C "$root" rev-parse --path-format=absolute --git-common-dir) ||
            [[ $common_dir != /* || ! -f $common_dir/config || ! -r $common_dir/config ]]; then
            warn "git hooks: cannot read common git directory or configuration for $root. Check the checkout and retry."
            return 1
        fi
        # Share the installer's directory lock through the config write.
        local guard_lock
        if ! exec {guard_lock}<"$common_dir" || ! flock -n "$guard_lock"; then
            warn "git hooks: cannot lock $common_dir. Check flock and retry after other hook changes finish."
            return 1
        fi
        # Any value, including an empty one, reserves the installed route.
        if git config --file "$common_dir/config" --get skadia.guard.installRecord >/dev/null; then
            installed=1
        elif [[ $? != 1 ]]; then
            warn "git hooks: cannot read record skadia.guard.installRecord in $common_dir/config. Check the configuration and retry."
            return 1
        fi
        if current=$(git -C "$root" config --show-scope --get core.hooksPath); then
            scope=${current%%$'\t'*}
            current=${current#*$'\t'}
        elif [[ $? == 1 ]]; then
            scope=''
        else
            warn "git hooks: cannot read path core.hooksPath for $root. Check the configuration and retry."
            return 1
        fi
        if ((installed)); then
            effective=$(git -C "$root" rev-parse --path-format=absolute --git-path hooks) || effective=''
            if [[ ! $effective -ef $common_dir/hooks ]]; then
                warn "git hooks: git runs the hooks in ${effective:-an unknown directory}, so git ignores the hooks scripts/dev/install-guard.sh installed; left as it is."
            elif [[ -n $scope ]]; then
                warn "git hooks: strict mode rejects core.hooksPath even when it points at $effective."
            else
                skipped "git hooks (installed by scripts/dev/install-guard.sh; core.hooksPath stays unset)"
                return 0
            fi
            warn "Inspect the hook settings with scripts/dev/install-guard.sh --doctor from the checkout root."
            return 0
        fi
        if [[ $scope == worktree || $scope == command ]]; then
            warn "git hooks: $scope setting core.hooksPath=$current overrides repository settings. Check that setting and retry."
            return 0
        fi
        unset GIT_CONFIG_PARAMETERS GIT_CONFIG_COUNT
        if [[ $current != .githooks ]]; then
            git config --file "$common_dir/config" core.hooksPath .githooks || {
                warn "git hooks: cannot write $common_dir/config. Check permissions and retry."
                return 1
            }
        fi
        if ! effective=$(git -C "$root" rev-parse --path-format=absolute --git-path hooks) ||
            [[ ! $effective -ef $root/.githooks ]]; then
            warn "git hooks: cannot verify activation in $root/.githooks. Check core.hooksPath and retry."
            return 1
        fi
        if [[ $current == .githooks ]]; then
            skipped "git hooks (core.hooksPath=.githooks)"
        else
            ok "git hooks activated (core.hooksPath=.githooks)"
        fi
    )
}
activate_git_hooks "$PROJECT_ROOT"

# ─── Step 2: Data Directories ─────────────────────────────────────────────────

step "Step 2: Data directories"

dirs=(
    "$DATA_ROOT/postgres"
    "$DATA_ROOT/brouter/segments"
    "$DATA_ROOT/brouter/profiles"
    "$DATA_ROOT/shadow-fs"
    "$DATA_ROOT/hotfolder"
    "$DATA_ROOT/library"
    "$DATA_ROOT/exports"
    "$DATA_ROOT/imports"
    "$DATA_ROOT/nats"
    "$DATA_ROOT/disabled/osm"
    "$DATA_ROOT/disabled/dem"
    "$DATA_ROOT/disabled/routing"
    "$DATA_ROOT/disabled/tiles"
    "$DATA_ROOT/disabled/offline-map"
    "$DATA_ROOT/disabled/badrouter"
)
for d in "${dirs[@]}"; do
    mkdir -p "$d"
done
prepare_api_writable_runtime_path "$DATA_ROOT/library" 0755
prepare_private_runtime_dir "$DATA_ROOT/exports"
prepare_private_runtime_dir "$DATA_ROOT/imports"
seed_brouter_profiles
ok "Data directories ready."

# ─── Step 3: Filesystem checks ────────────────────────────────────────────────

step "Step 3: Filesystem checks"

DB_DIRS=("$DATA_ROOT/postgres" "$DATA_ROOT/nats")

detect_fs_type() {
    local path="$1"
    local fs_type=""
    if command -v stat &>/dev/null; then
        fs_type="$(stat -f -c %T "$path" 2>/dev/null || echo "")"
    fi
    if [ -z "$fs_type" ] || [[ "$fs_type" == UNKNOWN* ]] || [ "$fs_type" = "unknown" ]; then
        if secure_env_is_windows_bash && command -v df &>/dev/null; then
            fs_type="$(df -PT "$path" 2>/dev/null | awk 'NR==2 {print tolower($2)}' || echo "")"
        fi
    fi
    echo "${fs_type:-unknown}"
}

check_nocow() {
    local path="$1"
    if ! command -v lsattr &>/dev/null; then return 2; fi
    local attrs
    attrs=$(lsattr -d "$path" 2>/dev/null) || return 2
    # Match only the attribute field; the path after it may contain a "C".
    [[ "${attrs%%[[:space:]]*}" == *C* ]] && return 0 || return 1
}

set_nocow() {
    local path="$1"
    chattr +C "$path" 2>/dev/null && return 0
    sudo chattr +C "$path" 2>/dev/null && return 0
    return 1
}

db_dir_has_existing_files() {
    local path="$1"
    local entries
    entries="$(find "$path" -mindepth 1 -maxdepth 3 2>/dev/null || true)"
    [[ -n "$entries" ]]
}

print_btrfs_existing_data_migration_hint() {
    local dir="$1"
    error "$dir already contains database files without nocow."
    error "chattr +C only affects new files; migrate the existing database files into a nocow directory before continuing."
    error "Stop Skadia, create a new directory with chattr +C, copy the database files there, then swap it into place."
}

FS_TYPE=$(detect_fs_type "$DATA_ROOT/")

case "$FS_TYPE" in
    btrfs)
        info "Filesystem: btrfs detected."
        info "PostgreSQL on btrfs requires nocow (Copy-on-Write disabled) to prevent"
        info "data corruption on crash or OOM. See: https://wiki.postgresql.org/wiki/Btrfs"

        NOCOW_NEEDED=false
        EXISTING_DB_WITHOUT_NOCOW=false
        for dir in "${DB_DIRS[@]}"; do
            if check_nocow "$dir"; then
                ok "$dir — nocow already set."
            elif db_dir_has_existing_files "$dir"; then
                print_btrfs_existing_data_migration_hint "$dir"
                EXISTING_DB_WITHOUT_NOCOW=true
            else
                NOCOW_NEEDED=true
                warn "$dir — nocow NOT set."
            fi
        done

        if $EXISTING_DB_WITHOUT_NOCOW; then
            exit 1
        fi

        if $NOCOW_NEEDED; then
            info "Setting nocow on database directories..."
            FAILED=false
            for dir in "${DB_DIRS[@]}"; do
                if ! check_nocow "$dir" 2>/dev/null; then
                    if set_nocow "$dir"; then
                        ok "$dir — nocow set."
                    else
                        error "$dir — failed to set nocow. Run manually:"
                        error "  sudo chattr +C $(canonicalize_path "$dir")"
                        FAILED=true
                    fi
                fi
            done

            if $FAILED; then
                echo ""
                error "Some directories could not be configured."
                error "PostgreSQL on btrfs WITHOUT nocow WILL corrupt data on OOM or crash."
                if [ -d "$DATA_ROOT/postgres/data" ]; then
                    warn "$DATA_ROOT/postgres/ already contains data. chattr +C only affects NEW files."
                    warn "To fix existing data:"
                    warn "  1. podman compose stop postgres"
                    warn "  2. sudo mkdir $DATA_ROOT/postgres-new && sudo chattr +C $DATA_ROOT/postgres-new"
                    warn "  3. sudo cp -a $DATA_ROOT/postgres/. $DATA_ROOT/postgres-new/"
                    warn "  4. sudo mv $DATA_ROOT/postgres $DATA_ROOT/postgres-old && sudo mv $DATA_ROOT/postgres-new $DATA_ROOT/postgres"
                    warn "  5. podman compose start postgres"
                    warn "  6. After verification: sudo rm -rf $DATA_ROOT/postgres-old"
                fi
                if $QUIET; then
                    exit 1
                fi
                if ! $QUIET; then
                    read -rp "Continue anyway? (y/N) " _choice
                    [[ "$_choice" =~ ^[Yy] ]] || exit 1
                fi
            fi
        else
            ok "All database directories have nocow set."
        fi
        ;;
    ext*|xfs|tmpfs)
        ok "Filesystem: $FS_TYPE — no special configuration needed."
        ;;
    zfs)
        warn "Filesystem: ZFS detected."
        warn "For PostgreSQL on ZFS, set recordsize=8K on the dataset:"
        warn "  zfs set recordsize=8K <pool>/skadia/postgres"
        warn "See: https://wiki.postgresql.org/wiki/ZFS"
        ;;
    ntfs|ntfs3|refs)
        if secure_env_is_windows_bash; then
            warn "Filesystem: Windows $FS_TYPE detected for SKADIA_DATA_ROOT."
            warn "Docker Desktop bind mounts on Windows drives work, but a native WSL2 Linux filesystem (ext4) offers better I/O performance and PostgreSQL crash durability."
        elif [ "${SKADIA_ALLOW_UNSAFE_DATA_ROOT:-false}" = "true" ]; then
            warn "Unsafe database filesystem override accepted for SKADIA_DATA_ROOT on $FS_TYPE."
        else
            error "SKADIA_DATA_ROOT is on unsafe filesystem $FS_TYPE for database storage."
            error "Use a native Linux filesystem (ext4, xfs, or btrfs with nocow), or set SKADIA_ALLOW_UNSAFE_DATA_ROOT=true after accepting the durability risk."
            exit 1
        fi
        ;;
    msdos|vfat|fat|fat32|exfat|fuseblk|nfs|nfs4|cifs|smb2|9p|fuse.sshfs|sshfs)
        if [ "${SKADIA_ALLOW_UNSAFE_DATA_ROOT:-false}" = "true" ]; then
            warn "Unsafe database filesystem override accepted for SKADIA_DATA_ROOT on $FS_TYPE."
        else
            error "SKADIA_DATA_ROOT is on unsafe filesystem $FS_TYPE for database storage."
            error "Use a native Linux filesystem (ext4, xfs, or btrfs with nocow), or set SKADIA_ALLOW_UNSAFE_DATA_ROOT=true after accepting the durability risk."
            exit 1
        fi
        ;;
    *)
        if [[ "$(uname -s)" == "Darwin" ]]; then
            ok "macOS/APFS — no special configuration needed."
        else
            info "Filesystem: $FS_TYPE — skipping filesystem checks."
        fi
        ;;
esac

# ─── Step 4: Environment file & secrets ───────────────────────────────────────

step "Step 4: Environment file & secrets"

postgres_cluster_initialized() {
    [ -d "$DATA_ROOT/postgres/data" ] \
        || [ -d "$DATA_ROOT/postgres/base" ] \
        || [ -d "$DATA_ROOT/postgres/global" ]
}

_env_created_now=false
SETUP_ENV="$SETUP_DRAFT_DIR/env"
if [ ! -f "$SETUP_DRAFT_DIR/before" ]; then
    _env_created_now=true
    if [ -f .env.example ]; then
        secure_env_install_from_example .env.example "$SETUP_ENV"
        info "Created .env from .env.example."
    else
        warn ".env.example not found — create .env manually."
        secure_env_install_from_example /dev/null "$SETUP_ENV"
    fi
else
    check_private_file .env
    secure_env_install_from_example "$SETUP_DRAFT_DIR/before" "$SETUP_ENV"
    ok ".env already exists."
fi

# Empty for installs set up before SKADIA_SETUP_STATE existed, "incomplete" when
# a run of an earlier version, which wrote .env step by step, was aborted.
_setup_state_before="$(env_get "SKADIA_SETUP_STATE")"
$_env_created_now && _setup_state_before="new"
SETUP_RESUMED_INCOMPLETE=false
if { [ "$_setup_state_before" = "incomplete" ] || [ "$_setup_state_before" = "new" ]; } && ! $QUIET && ! $RECONFIG; then
    SETUP_RESUMED_INCOMPLETE=true
    if ! $_env_created_now; then
        warn "The previous setup run did not finish — all install decisions will be asked again (existing secrets are kept)."
    fi
fi

env_matches_example_value() {
    local key="$1"
    [ -f .env.example ] || return 1
    [ "$(env_get "$key")" = "$(secure_env_get ".env.example" "$key")" ]
}

_env_looks_like_fresh_example=false
if ! $QUIET && ! $RECONFIG \
    && env_matches_example_value "SKADIA_DEPLOYMENT_MODE" \
    && env_matches_example_value "SKADIA_DEPLOYMENT_PROFILE" \
    && env_matches_example_value "SKADIA_STORAGE_MODE" \
    && env_matches_example_value "STORAGE_BACKEND" \
    && env_matches_example_value "COMPOSE_PROFILES" \
    && { [ "$(env_get "POSTGRES_PASSWORD")" = "skadia_dev_password" ] || [ -z "$(env_get "POSTGRES_PASSWORD")" ]; } \
    && { [ "$(env_get "READONLY_PASSWORD")" = "skadia_readonly_password" ] || [ -z "$(env_get "READONLY_PASSWORD")" ]; } \
    && ! env_is_set_or_file "JWT_SECRET" \
    && ! env_is_set_or_file "OAUTH_ENCRYPTION_KEY"; then
    _env_looks_like_fresh_example=true
fi

should_prompt_fresh_example_decision() {
    local key="$1"
    ! $QUIET && ! $RECONFIG && $_env_looks_like_fresh_example && env_matches_example_value "$key"
}

# A new install has no stored files yet, so a storage choice never needs a
# migration: either .env still holds the template defaults, or a previous run
# was aborted before any database was initialized.
_new_install=false
if $_env_looks_like_fresh_example || { $SETUP_RESUMED_INCOMPLETE && ! postgres_cluster_initialized; }; then
    _new_install=true
fi
if $SETUP_RESUMED_INCOMPLETE; then
    RECONFIG=true
fi

STORAGE_BACKEND_BEFORE="$(storage_effective_backend)"
if [ -z "$STORAGE_BACKEND_BEFORE" ] && ! $_new_install; then
    STORAGE_BACKEND_BEFORE="local"
fi
STORAGE_MIGRATION_REQUIRED=false
STORAGE_MIGRATION_TARGET=""

COMPOSE_FILE_WITH_OVERRIDE="docker-compose.yml:docker-compose.override.yml"
_existing_compose_file="$(env_get "COMPOSE_FILE")"
case "$_existing_compose_file" in
    ""|"docker-compose.yml"|"docker-compose.yml:docker-compose.core.yml"|"$COMPOSE_FILE_WITH_OVERRIDE") ;;
    *)
        error "Custom COMPOSE_FILE is set to '$_existing_compose_file'."
        error "Move custom overrides into a reviewed deployment plan before re-running setup."
        exit 1
        ;;
esac
# setup.sh always writes COMPOSE_FILE, which disables Compose's implicit loading of
# docker-compose.override.yml. An override is therefore added to COMPOSE_FILE
# explicitly, but only after the operator opted in once.
COMPOSE_FILE_VALUE="docker-compose.yml"
if [ -f docker-compose.override.yml ]; then
    if [ "${SKADIA_ALLOW_COMPOSE_OVERRIDE:-false}" = "true" ] || [ "$_existing_compose_file" = "$COMPOSE_FILE_WITH_OVERRIDE" ]; then
        COMPOSE_FILE_VALUE="$COMPOSE_FILE_WITH_OVERRIDE"
        env_set "COMPOSE_PATH_SEPARATOR" ":"
        info "docker-compose.override.yml will be loaded via COMPOSE_FILE."
    else
        error "docker-compose.override.yml is present but not enabled."
        error "Review it, then re-run with SKADIA_ALLOW_COMPOSE_OVERRIDE=true ./scripts/setup.sh to load it, or remove it."
        exit 1
    fi
fi

env_set "SKADIA_DEPLOYMENT_TARGET" "$DEPLOYMENT_TARGET"
env_set "SKADIA_DATA_ROOT" "$SKADIA_DATA_ROOT_VALUE"
env_set "SKADIA_CONTAINER_RUNTIME" "$SKADIA_SELECTED_CONTAINER_RUNTIME"
env_set "SKADIA_CONTAINER_USER" "$SKADIA_SELECTED_CONTAINER_USER"
env_set "DOCKER_SOCKET" "$SKADIA_SELECTED_DOCKER_SOCKET"
env_set "SKADIA_API_USERNS_MODE" "$SKADIA_SELECTED_API_USERNS_MODE"
env_set "SKADIA_ML_USERNS_MODE" "$SKADIA_SELECTED_ML_USERNS_MODE"
env_set "SKADIA_VOLUME_OPTS_RW_PRIVATE" "$SKADIA_SELECTED_VOLUME_OPTS_RW_PRIVATE"
env_set "SKADIA_VOLUME_OPTS_RW_SHARED" "$SKADIA_SELECTED_VOLUME_OPTS_RW_SHARED"
env_set "SKADIA_VOLUME_OPTS_RO_PRIVATE" "$SKADIA_SELECTED_VOLUME_OPTS_RO_PRIVATE"
env_set "SKADIA_VOLUME_OPTS_RO_SHARED" "$SKADIA_SELECTED_VOLUME_OPTS_RO_SHARED"

if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
    SKADIA_GIT_COMMIT_VALUE="$(git rev-parse --short=12 HEAD 2>/dev/null || printf unknown)"
    SKADIA_GIT_COMMIT_TIME_VALUE="$(git show -s --format=%cI HEAD 2>/dev/null || printf unknown)"
else
    SKADIA_GIT_COMMIT_VALUE="unknown"
    SKADIA_GIT_COMMIT_TIME_VALUE="unknown"
fi
SKADIA_BUILD_TIME_VALUE="$(date -u +%Y-%m-%dT%H:%M:%SZ)"
env_set "SKADIA_GIT_COMMIT" "$SKADIA_GIT_COMMIT_VALUE"
env_set "SKADIA_GIT_COMMIT_TIME" "$SKADIA_GIT_COMMIT_TIME_VALUE"
env_set "SKADIA_BUILD_TIME" "$SKADIA_BUILD_TIME_VALUE"
if ! env_is_set "SKADIA_CONFIG_VERSION"; then
    env_set "SKADIA_CONFIG_VERSION" "1"
fi

# Track which secrets were freshly generated (for summary display)
declare -A GENERATED_SECRETS=()

# POSTGRES_PASSWORD — generate if still set to hardcoded default or empty
_pg_val=$(env_get "POSTGRES_PASSWORD")
if [[ "$_pg_val" == "skadia_dev_password" || -z "$_pg_val" ]]; then
    if postgres_cluster_initialized; then
        warn "POSTGRES_PASSWORD still uses the setup placeholder, but an existing PostgreSQL data directory is present."
        warn "Leaving POSTGRES_PASSWORD and DATABASE_URL unchanged; rotate the database password explicitly instead."
    else
        _pg_new="$(gen_hex_bytes 16)"
        require_secret "$_pg_new" "POSTGRES_PASSWORD"
        _db_url=$(env_get "DATABASE_URL")
        if [[ "$_db_url" == *"skadia_dev_password"* ]]; then
            env_replace_password "DATABASE_URL" "skadia_dev_password" "$_pg_new"
        fi
        env_set "POSTGRES_PASSWORD" "$_pg_new"
        GENERATED_SECRETS["POSTGRES_PASSWORD"]="$_pg_new"
        ok "POSTGRES_PASSWORD generated."
    fi
else
    ok "POSTGRES_PASSWORD already set."
fi

# READONLY_PASSWORD intentionally has no postgres_cluster_initialized() guard:
# the API refuses the placeholder, and when its read-only connection fails
# authentication it resets the database-specific role password from .env and
# retries, so rotating it here cannot leave the DB permanently out of sync.
_readonly_val=$(env_get "READONLY_PASSWORD")
if [[ "$_readonly_val" == "skadia_readonly_password" || -z "$_readonly_val" || "$_readonly_val" == "$(env_get "POSTGRES_PASSWORD")" ]]; then
    _readonly_new="$(gen_hex_bytes 16)"
    require_secret "$_readonly_new" "READONLY_PASSWORD"
    _readonly_url=$(env_get "READONLY_DATABASE_URL")
    if [[ "$_readonly_url" == *"skadia_readonly_password"* ]]; then
        env_replace_password "READONLY_DATABASE_URL" "skadia_readonly_password" "$_readonly_new"
    fi
    env_set "READONLY_PASSWORD" "$_readonly_new"
    GENERATED_SECRETS["READONLY_PASSWORD"]="$_readonly_new"
    if [[ -n "$_readonly_url" && "$_readonly_url" != *"skadia_readonly_password"* ]]; then
        warn "Update READONLY_DATABASE_URL for direct runs with the new READONLY_PASSWORD before starting the API."
    fi
    ok "READONLY_PASSWORD generated."
else
    ok "READONLY_PASSWORD already set."
fi

# Upgrades from shared credentials need a dedicated secret before Compose
# starts the tile server. The API applies it to this database's role.
_tiles_val=$(env_get "TILES_DB_PASSWORD")
if [[ -z "$_tiles_val" || "$_tiles_val" == "$(env_get "POSTGRES_PASSWORD")" ]]; then
    _tiles_new="$(gen_hex_bytes 16)"
    require_secret "$_tiles_new" "TILES_DB_PASSWORD"
    env_set "TILES_DB_PASSWORD" "$_tiles_new"
    GENERATED_SECRETS["TILES_DB_PASSWORD"]="$_tiles_new"
    if [[ -n "$(env_get "TILES_DATABASE_URL")" ]]; then
        warn "Update TILES_DATABASE_URL and the external tile service with the new TILES_DB_PASSWORD before starting the API."
    fi
    ok "TILES_DB_PASSWORD generated."
else
    ok "TILES_DB_PASSWORD already set."
fi

# Secrets that are never overwritten
for key in JWT_SECRET OAUTH_ENCRYPTION_KEY LLM_ENCRYPTION_KEY KOMOOT_ENCRYPTION_KEY SETTINGS_ENCRYPTION_KEY ML_CALLBACK_SECRET GARAGE_RPC_SECRET GARAGE_ADMIN_TOKEN; do
    if [[ "$key" == "GARAGE_RPC_SECRET" || "$key" == "GARAGE_ADMIN_TOKEN" ]]; then
        _secret_present=false
        env_is_set "$key" && _secret_present=true
    else
        _secret_present=false
        env_is_set_or_file "$key" && _secret_present=true
    fi
    if ! $_secret_present; then
        _val=$(gen_secret)
        require_secret "$_val" "$key"
        env_set "$key" "$_val"
        GENERATED_SECRETS["$key"]="$_val"
        ok "$key generated."
    else
        ok "$key already set."
    fi
done

ensure_local_garage_s3_credentials() {
    local _access
    local _secret
    local _garage_access
    local _garage_secret
    local _access_source=""
    local _secret_source=""

    _garage_access=$(env_get_secret_or_file "GARAGE_ACCESS_KEY")
    _garage_secret=$(env_get_secret_or_file "GARAGE_SECRET_KEY")

    _access=$(env_get_secret_or_file "S3_ACCESS_KEY")
    if [ -z "$_access" ] || [ "$_access" = "skadia-dev-key" ]; then
        if [ -n "$_garage_access" ] && [ "$_garage_access" != "skadia-dev-key" ]; then
            _access=$(env_get_secret_or_file "GARAGE_ACCESS_KEY" env_get_raw)
            if env_is_set "GARAGE_ACCESS_KEY"; then
                _access_source="garage-inline"
            else
                _access_source="garage-file"
            fi
        else
            _access=$(gen_garage_access_key)
            require_secret "$_access" "S3_ACCESS_KEY"
            _access_source="generated"
        fi
        if [ "$_access_source" != "garage-file" ]; then
            env_set "S3_ACCESS_KEY" "$_access"
        fi
        ok "S3_ACCESS_KEY set for local Garage."
    elif env_is_set "S3_ACCESS_KEY"; then
        _access_source="s3-inline"
        _access=$(env_get_secret_or_file "S3_ACCESS_KEY" env_get_raw)
    else
        _access_source="s3-file"
    fi
    if { [ -z "$_garage_access" ] || [ "$_garage_access" = "skadia-dev-key" ]; } \
        && { [ "$_access_source" = "generated" ] || [ "$_access_source" = "s3-inline" ]; }; then
        env_set "GARAGE_ACCESS_KEY" "$_access"
    fi

    _secret=$(env_get_secret_or_file "S3_SECRET_KEY")
    if [ -z "$_secret" ] || [ "$_secret" = "skadia-dev-secret" ]; then
        if [ -n "$_garage_secret" ] && [ "$_garage_secret" != "skadia-dev-secret" ]; then
            _secret=$(env_get_secret_or_file "GARAGE_SECRET_KEY" env_get_raw)
            if env_is_set "GARAGE_SECRET_KEY"; then
                _secret_source="garage-inline"
            else
                _secret_source="garage-file"
            fi
        else
            _secret=$(gen_secret)
            require_secret "$_secret" "S3_SECRET_KEY"
            _secret_source="generated"
        fi
        if [ -n "$_secret" ]; then
            if [ "$_secret_source" != "garage-file" ]; then
                env_set "S3_SECRET_KEY" "$_secret"
                GENERATED_SECRETS["S3_SECRET_KEY"]="$(env_get "S3_SECRET_KEY")"
            fi
            ok "S3_SECRET_KEY generated for local Garage."
        else
            warn "Could not generate S3_SECRET_KEY — set it manually in .env"
        fi
    elif env_is_set "S3_SECRET_KEY"; then
        _secret_source="s3-inline"
    else
        _secret_source="s3-file"
    fi
    if { [ -z "$_garage_secret" ] || [ "$_garage_secret" = "skadia-dev-secret" ]; } \
        && { [ "$_secret_source" = "generated" ] || [ "$_secret_source" = "s3-inline" ]; }; then
        env_set "GARAGE_SECRET_KEY" "$(env_get_raw "S3_SECRET_KEY")"
    fi
}

# ─── Step 5: Deployment mode ──────────────────────────────────────────────────

step "Step 5: Deployment mode"

_previous_deployment_mode="$(env_get "SKADIA_DEPLOYMENT_MODE")"
_mode_already_set=false
if ! $RECONFIG && env_is_set "SKADIA_DEPLOYMENT_MODE" && ! should_prompt_fresh_example_decision "SKADIA_DEPLOYMENT_MODE"; then
    DEPLOYMENT_MODE=$(env_get "SKADIA_DEPLOYMENT_MODE")
    skipped "Deployment mode ($DEPLOYMENT_MODE)"
    _mode_already_set=true
fi

if ! $_mode_already_set; then
    DEPLOYMENT_MODE="compose-local"
    case "$_previous_deployment_mode" in
        compose-server) _mode_default="2" ;;
        development) _mode_default="3" ;;
        *) _mode_default="1" ;;
    esac
    if ! $QUIET; then
        echo ""
        echo "Deployment mode:"
        echo "  1) Private/local Compose install (localhost, built app container)"
        echo "  2) Server Compose install reachable from other machines (public HTTPS domain, LAN, or your own reverse proxy)"
        echo "  3) Development (Vite frontend on :5173)"
        echo ""
        read -rp "Deployment mode [$_mode_default]: " _deployment_choice
        case "${_deployment_choice:-$_mode_default}" in
            2) DEPLOYMENT_MODE="compose-server" ;;
            3) DEPLOYMENT_MODE="development" ;;
            *) DEPLOYMENT_MODE="compose-local" ;;
        esac
    fi
    env_set "SKADIA_DEPLOYMENT_MODE" "$DEPLOYMENT_MODE"
    ok "Deployment mode: $DEPLOYMENT_MODE"
fi

case "$DEPLOYMENT_MODE" in
    compose-local|compose-server|development) ;;
    *)
        error "SKADIA_DEPLOYMENT_MODE must be compose-local, compose-server, or development; got '$DEPLOYMENT_MODE'"
        exit 1
        ;;
esac

# ─── Step 6: Domain & URLs ────────────────────────────────────────────────────

step "Step 6: Domain & URLs"

if ! env_is_set "SKADIA_APP_PORT"; then
    env_set "SKADIA_APP_PORT" "8080"
fi
_configured_app_port="$(env_get "SKADIA_APP_PORT")"
_configured_app_port="${_configured_app_port:-8080}"

is_ipv4_address() {
    local value="$1"
    local IFS=.
    local -a parts
    [[ "$value" =~ ^[0-9]{1,3}(\.[0-9]{1,3}){3}$ ]] || return 1
    read -ra parts <<< "$value"
    for part in "${parts[@]}"; do
        [ "$part" -le 255 ] || return 1
    done
}

# trusted_proxy_cidrs_valid VALUE — empty, or comma-separated IPv4/IPv6
# addresses or prefixes without /0. The API performs the authoritative check.
trusted_proxy_cidrs_valid() {
    local raw="$1"
    local entry
    local addr
    local bits
    local -a entries
    [ -n "${raw//[[:space:],]/}" ] || return 0
    IFS=',' read -ra entries <<< "$raw"
    for entry in "${entries[@]}"; do
        entry="${entry//[[:space:]]/}"
        [ -n "$entry" ] || continue
        addr="${entry%%/*}"
        bits=""
        [ "$addr" = "$entry" ] || bits="${entry#*/}"
        if [ -n "$bits" ]; then
            [[ "$bits" =~ ^[0-9]{1,3}$ ]] && [ "$bits" -ge 1 ] || return 1
        fi
        if is_ipv4_address "$addr"; then
            [ -z "$bits" ] || [ "$bits" -le 32 ] || return 1
        elif [[ "$addr" == *:* ]] && ascii_matches "$addr" '^[0-9A-Fa-f:.]+$'; then
            [ -z "$bits" ] || [ "$bits" -le 128 ] || return 1
        else
            return 1
        fi
    done
}

# SERVER_TLS_MODE (compose-server only):
#   letsencrypt     public domain, HTTPS via the bundled Traefik proxy + Let's Encrypt
#   lan-http        local network, plain HTTP via the bundled Traefik proxy on port 80
#   external-proxy  operator-managed reverse proxy/TLS terminator, bundled proxy disabled
# infer_server_tls_mode — derives the access mode of a compose-server install
# created before SKADIA_SERVER_TLS_MODE existed. Earlier setup runs always added
# the proxy profile, so configured profiles without it mean an external proxy;
# a disabled TLS flag means plain HTTP; otherwise Let's Encrypt.
infer_server_tls_mode() {
    local profiles
    profiles="$(env_get "COMPOSE_PROFILES")"
    if [ -n "$profiles" ] && ! profile_list_contains "$profiles" "proxy"; then
        printf 'external-proxy\n'
    elif [ "$(env_get "TRAEFIK_TLS_ENABLED")" = "false" ]; then
        printf 'lan-http\n'
    else
        printf 'letsencrypt\n'
    fi
}

SERVER_TLS_MODE=""
_tls_mode_prompted=false
if [ "$DEPLOYMENT_MODE" = "compose-server" ]; then
    _existing_tls_mode="${SKADIA_SERVER_TLS_MODE_FROM_ENV:-$(env_get "SKADIA_SERVER_TLS_MODE")}"
    if [ -z "$_existing_tls_mode" ] && [ "$_previous_deployment_mode" = "compose-server" ] && [ -z "$_setup_state_before" ]; then
        _existing_tls_mode="$(infer_server_tls_mode)"
        info "Existing server install without SKADIA_SERVER_TLS_MODE: detected '$_existing_tls_mode' from the current configuration."
    fi
    if [ -n "$SKADIA_SERVER_TLS_MODE_FROM_ENV" ] || { ! $RECONFIG && env_is_set "SKADIA_SERVER_TLS_MODE"; }; then
        SERVER_TLS_MODE="$_existing_tls_mode"
        skipped "Server access mode ($SERVER_TLS_MODE)"
    elif $QUIET; then
        SERVER_TLS_MODE="${_existing_tls_mode:-letsencrypt}"
    else
        _tls_mode_prompted=true
        case "$_existing_tls_mode" in
            lan-http) _tls_default="2" ;;
            external-proxy) _tls_default="3" ;;
            *) _tls_default="1" ;;
        esac
        echo ""
        echo "How will users reach this server?"
        echo "  1) Public domain with HTTPS via Let's Encrypt"
        echo "     Needs a public DNS name pointing at this host and ports 80/443 reachable from the internet."
        echo "  2) Local network only, plain HTTP on port 80 (bundled proxy, no TLS)"
        echo "     Passwords and sessions travel unencrypted — use only in trusted home/office networks."
        echo "  3) Behind my own reverse proxy / TLS terminator (bundled proxy disabled)"
        echo "     Skadia listens on SKADIA_APP_PORT; your proxy forwards requests to it."
        echo ""
        read -rp "Server access mode [$_tls_default]: " _tls_choice
        case "${_tls_choice:-$_tls_default}" in
            2) SERVER_TLS_MODE="lan-http" ;;
            3) SERVER_TLS_MODE="external-proxy" ;;
            *) SERVER_TLS_MODE="letsencrypt" ;;
        esac
    fi
    case "$SERVER_TLS_MODE" in
        letsencrypt|lan-http|external-proxy) ;;
        *)
            error "SKADIA_SERVER_TLS_MODE must be letsencrypt, lan-http, or external-proxy; got '$SERVER_TLS_MODE'"
            exit 1
            ;;
    esac
    env_set "SKADIA_SERVER_TLS_MODE" "$SERVER_TLS_MODE"
fi

_domain_already_set=false
if [ "$DEPLOYMENT_MODE" = "compose-server" ] && ! $RECONFIG && env_is_set "DOMAIN"; then
    _existing_domain=$(env_get "DOMAIN")
    if [[ "$_existing_domain" != "localhost" ]]; then
        skipped "Domain ($_existing_domain)"
        _domain_already_set=true
        DOMAIN="$_existing_domain"
    fi
fi

if [ "$DEPLOYMENT_MODE" = "development" ]; then
    DOMAIN="localhost"
    env_set "DOMAIN" "$DOMAIN"
    env_set "TRAEFIK_ENTRYPOINT" "web"
    env_set "TRAEFIK_TLS_ENABLED" "false"
    env_set "TRAEFIK_CERTRESOLVER" ""
    env_set "SKADIA_APP_BIND" "127.0.0.1"
    env_set "APP_URL" "http://localhost:5173"
    env_set "FRONTEND_URL" "http://localhost:5173"
    if ! env_is_set "DEV_AUTH"; then
        env_set "DEV_AUTH" "false"
    fi
    ok "Development mode: Vite frontend URL configured, DEV_AUTH unchanged unless absent."
elif [ "$DEPLOYMENT_MODE" = "compose-local" ]; then
    DOMAIN="localhost"
    env_set "DOMAIN" "$DOMAIN"
    env_set "TRAEFIK_ENTRYPOINT" "web"
    env_set "TRAEFIK_TLS_ENABLED" "false"
    env_set "TRAEFIK_CERTRESOLVER" ""
    env_set "SKADIA_APP_BIND" "127.0.0.1"
    env_set "APP_URL" "http://localhost:${_configured_app_port}"
    env_set "FRONTEND_URL" "http://localhost:${_configured_app_port}"
    env_set "DEV_AUTH" "false"
    ok "Local Compose mode: HTTP only, built app container, DEV_AUTH disabled."
elif ! $_domain_already_set; then
    CURRENT_DOMAIN=$(env_get "DOMAIN")
    DEFAULT_DOMAIN=${CURRENT_DOMAIN:-}
    if [ "$DEFAULT_DOMAIN" = "localhost" ]; then
        DEFAULT_DOMAIN=""
    fi
    case "$SERVER_TLS_MODE" in
        lan-http) _domain_prompt="Host name or IP address clients use on your network (e.g. 192.168.1.20 or skadia.lan)" ;;
        external-proxy) _domain_prompt="Host name your reverse proxy serves Skadia on (e.g. skadia.example.org)" ;;
        *) _domain_prompt="Public domain for Skadia (e.g. skadia.example.org)" ;;
    esac

    if $QUIET; then
        if [ -z "$DEFAULT_DOMAIN" ]; then
            error "compose-server requires a non-localhost DOMAIN"
            exit 1
        fi
        DOMAIN=$DEFAULT_DOMAIN
    else
        if [ -n "$DEFAULT_DOMAIN" ]; then
            read -rp "$_domain_prompt [$DEFAULT_DOMAIN]: " DOMAIN
            DOMAIN=${DOMAIN:-$DEFAULT_DOMAIN}
        else
            read -rp "$_domain_prompt: " DOMAIN
        fi
    fi

    if [ -z "$DOMAIN" ] || [ "$DOMAIN" = "localhost" ]; then
        error "compose-server requires a non-localhost DOMAIN"
        exit 1
    fi
    env_set "DOMAIN" "$DOMAIN"
fi

if [ "$DEPLOYMENT_MODE" = "compose-server" ]; then
    env_set "DEV_AUTH" "false"
    case "$SERVER_TLS_MODE" in
        letsencrypt)
            ACME_EMAIL="${ACME_EMAIL:-$(env_get "ACME_EMAIL")}"
            if ! $QUIET && { $RECONFIG || [ -z "$ACME_EMAIL" ]; }; then
                if [ -n "$ACME_EMAIL" ]; then
                    read -rp "ACME email for Let's Encrypt [$ACME_EMAIL]: " _acme_input
                    ACME_EMAIL="${_acme_input:-$ACME_EMAIL}"
                else
                    read -rp "ACME email for Let's Encrypt: " ACME_EMAIL
                fi
            fi
            if [ -n "$ACME_EMAIL" ]; then
                env_set "ACME_EMAIL" "$ACME_EMAIL"
                ok "ACME_EMAIL set."
            else
                warn "No ACME_EMAIL provided — set it manually in .env for TLS."
            fi
            env_set "TRAEFIK_ENTRYPOINT" "websecure"
            env_set "TRAEFIK_TLS_ENABLED" "true"
            env_set "TRAEFIK_CERTRESOLVER" "letsencrypt"
            env_set "SKADIA_APP_BIND" "127.0.0.1"
            env_set "APP_URL" "https://$DOMAIN"
            env_set "FRONTEND_URL" "https://$DOMAIN"
            render_https_redirect_config
            ok "Server Compose mode: domain=$DOMAIN, HTTPS via Let's Encrypt, DEV_AUTH disabled."
            ;;
        lan-http)
            env_set "TRAEFIK_ENTRYPOINT" "web"
            env_set "TRAEFIK_TLS_ENABLED" "false"
            env_set "TRAEFIK_CERTRESOLVER" ""
            env_set "SKADIA_APP_BIND" "127.0.0.1"
            env_set "APP_URL" "http://$DOMAIN"
            env_set "FRONTEND_URL" "http://$DOMAIN"
            ok "Server Compose mode: http://$DOMAIN on port 80 via the bundled proxy, no TLS, DEV_AUTH disabled."
            warn "Plain HTTP: logins and sessions are not encrypted. Do not expose port 80 to the internet."
            ;;
        external-proxy)
            env_set "TRAEFIK_ENTRYPOINT" "web"
            env_set "TRAEFIK_TLS_ENABLED" "false"
            env_set "TRAEFIK_CERTRESOLVER" ""

            _existing_app_url="$(env_get "APP_URL")"
            _proxy_scheme="https"
            if [[ "$_existing_app_url" == http://* ]] && [ "$_existing_app_url" != "http://localhost:${_configured_app_port}" ]; then
                _proxy_scheme="http"
            fi
            _app_bind="$(env_get "SKADIA_APP_BIND")"
            _app_bind="${_app_bind:-127.0.0.1}"
            _trusted_proxies="$(env_get "TRUSTED_PROXY_CIDRS")"
            if ! $QUIET && { $RECONFIG || $_tls_mode_prompted || ! env_is_set "SKADIA_APP_BIND"; }; then
                _scheme_default="Y"
                [ "$_proxy_scheme" = "http" ] && _scheme_default="n"
                read -rp "Does your reverse proxy serve Skadia over HTTPS? [${_scheme_default}]: " _https_choice
                case "${_https_choice:-$_scheme_default}" in
                    [Nn]*) _proxy_scheme="http" ;;
                    *) _proxy_scheme="https" ;;
                esac
                echo "Address the Skadia app port binds to on this host:"
                echo "  127.0.0.1    — reverse proxy runs on this host (recommended)"
                echo "  <LAN IP>     — reverse proxy runs on another host; use this host's address on that network"
                echo "  0.0.0.0      — all interfaces (port ${_configured_app_port} serves plain HTTP on every network)"
                while true; do
                    read -rp "Bind address [$_app_bind]: " _bind_input
                    _bind_input="${_bind_input:-$_app_bind}"
                    if is_ipv4_address "$_bind_input"; then
                        _app_bind="$_bind_input"
                        break
                    fi
                    warn "Enter an IPv4 address such as 127.0.0.1, 192.168.1.20, or 0.0.0.0."
                done
                echo "Optional: IP addresses/CIDRs of your reverse proxy as seen by Skadia (comma-separated)."
                echo "Needed so login rate limits and audit logs see real client IPs. Leave empty to skip, '-' to clear."
                while true; do
                    read -rp "Trusted proxy CIDRs [${_trusted_proxies}]: " _proxy_input
                    case "$_proxy_input" in
                        "") _proxy_input="$_trusted_proxies" ;;
                        -) _proxy_input="" ;;
                    esac
                    if trusted_proxy_cidrs_valid "$_proxy_input"; then
                        _trusted_proxies="$_proxy_input"
                        break
                    fi
                    warn "Enter IPs or CIDRs such as 172.16.0.0/12 or 10.0.0.5, separated by commas (no /0)."
                done
            fi
            if ! trusted_proxy_cidrs_valid "$_trusted_proxies"; then
                error "TRUSTED_PROXY_CIDRS contains an invalid entry: '$_trusted_proxies'"
                exit 1
            fi
            if ! is_ipv4_address "$_app_bind"; then
                error "SKADIA_APP_BIND must be an IPv4 address; got '$_app_bind'"
                exit 1
            fi
            env_set "SKADIA_APP_BIND" "$_app_bind"
            env_set "TRUSTED_PROXY_CIDRS" "$_trusted_proxies"
            env_set "APP_URL" "${_proxy_scheme}://$DOMAIN"
            env_set "FRONTEND_URL" "${_proxy_scheme}://$DOMAIN"
            ok "Server Compose mode: ${_proxy_scheme}://$DOMAIN via your reverse proxy → ${_app_bind}:${_configured_app_port}, DEV_AUTH disabled."
            if [ "$_app_bind" != "127.0.0.1" ]; then
                warn "Port ${_configured_app_port} on ${_app_bind} serves plain HTTP. Ports published by the container runtime usually bypass host firewall rules — allow only your reverse proxy to reach it."
            fi
            if [ "$_proxy_scheme" = "http" ]; then
                warn "Plain HTTP: logins and sessions are not encrypted."
            fi
            ;;
    esac
fi

# ─── Step 7: Database tuning ──────────────────────────────────────────────────

step "Step 7: Database tuning"

_db_tuning_done=false
if [ -f docker-compose.override.yml ] && grep -q "random_page_cost" docker-compose.override.yml 2>/dev/null; then
    warn "docker-compose.override.yml contains legacy PostgreSQL command tuning."
    warn "Compose replaces the whole postgres command when command is overridden;"
    warn "move these settings to POSTGRES_* variables in .env to keep the base safety flags."
fi

if ! $RECONFIG \
    && env_is_set "POSTGRES_RANDOM_PAGE_COST" \
    && env_is_set "POSTGRES_EFFECTIVE_IO_CONCURRENCY" \
    && env_is_set "POSTGRES_EFFECTIVE_CACHE_SIZE" \
    && env_is_set "POSTGRES_MAINTENANCE_WORK_MEM"; then
    skipped "Database tuning ($(env_get POSTGRES_RANDOM_PAGE_COST), $(env_get POSTGRES_EFFECTIVE_CACHE_SIZE))"
    _db_tuning_done=true
fi

if ! $_db_tuning_done; then
    DB_STORAGE_TYPE="nvme"
    if ! $QUIET; then
        echo ""
        echo "What type of storage does your database use?"
        echo "  1) NVMe/SSD (recommended)"
        echo "  2) HDD"
        echo ""
        echo "Note: SSD/NVMe is strongly recommended. HDD could experience significant"
        echo "performance issues with OSM import and routing features."
        echo ""
        read -rp "Storage type [1]: " _db_choice
        case "${_db_choice:-1}" in
            2) DB_STORAGE_TYPE="hdd" ;;
            *) DB_STORAGE_TYPE="nvme" ;;
        esac
    fi

    if [ "$DB_STORAGE_TYPE" = "hdd" ]; then
        _rpc=4.0; _eic=2; _ecs="2GB"; _mwm="256MB"
        _label="HDD"
    else
        _rpc=1.1; _eic=200; _ecs="4GB"; _mwm="512MB"
        _label="NVMe/SSD"
    fi

    env_set "POSTGRES_RANDOM_PAGE_COST" "$_rpc"
    env_set "POSTGRES_EFFECTIVE_IO_CONCURRENCY" "$_eic"
    env_set "POSTGRES_EFFECTIVE_CACHE_SIZE" "$_ecs"
    env_set "POSTGRES_MAINTENANCE_WORK_MEM" "$_mwm"
    ok "Database tuning written to .env ($_label profile)."
    DB_TUNING_LABEL="$_label optimized"
else
    DB_TUNING_LABEL="already configured"
fi

# ─── Step 8: Deployment profile ───────────────────────────────────────────────

step "Step 8: Deployment profile"

profile_summary() {
    local profile="$1"
    case "$profile" in
        core)
            echo "Core includes: uploads/imports, media, GDPR, BRouter/RD5, heuristic lifts, AI agent"
            echo "Core excludes: local OSM import, BadRouter, DEM, Coverage, offline maps, ML pipelines"
            ;;
        *)
            echo "Full includes: Core plus local OSM import, BadRouter, DEM, Coverage, offline maps, and optional ML pipelines"
            echo "Full excludes: local LLM containers unless the llm profile is enabled; storage-specific local path actions on S3"
            ;;
    esac
}

_deployment_profile_already_set=false
if ! $RECONFIG && env_is_set "SKADIA_DEPLOYMENT_PROFILE" && ! should_prompt_fresh_example_decision "SKADIA_DEPLOYMENT_PROFILE"; then
    skipped "Deployment profile ($(env_get SKADIA_DEPLOYMENT_PROFILE))"
    _deployment_profile_already_set=true
    DEPLOYMENT_PROFILE="$(env_get "SKADIA_DEPLOYMENT_PROFILE")"
fi

if ! $_deployment_profile_already_set; then
    DEPLOYMENT_PROFILE="full"
    if ! $QUIET; then
        echo ""
        echo "Deployment profile:"
        echo "  1) Full (default) — all local geodata/routing features when data is present"
        echo "  2) Core — reduced install without local OSM, BadRouter, DEM, Coverage, offline maps, or ML pipelines"
        echo ""
        profile_summary "full"
        echo ""
        profile_summary "core"
        echo ""
        _profile_default="1"
        [ "$(env_get "SKADIA_DEPLOYMENT_PROFILE")" = "core" ] && _profile_default="2"
        read -rp "Deployment profile [$_profile_default]: " _profile_choice
        case "${_profile_choice:-$_profile_default}" in
            2) DEPLOYMENT_PROFILE="core" ;;
            *) DEPLOYMENT_PROFILE="full" ;;
        esac
    fi
    env_set "SKADIA_DEPLOYMENT_PROFILE" "$DEPLOYMENT_PROFILE"
fi

case "$DEPLOYMENT_PROFILE" in
    core)
        env_set "COMPOSE_FILE" "$COMPOSE_FILE_VALUE"
        env_set "OSM_DATA_DIR" "/data/disabled/osm"
        env_set "DEM_DATA_DIR" "/data/disabled/dem"
        env_set "ROUTING_GRAPH_PATH" "/data/disabled/routing/graph.bin"
        env_set "TILES_DIR" "/data/disabled/tiles"
        env_set "OFFLINE_MAP_DIR" "/data/disabled/offline-map"
        env_set "BADROUTER_PROFILE_DIR" "/data/disabled/badrouter"
        env_set "OSM_HOST_PATH" "$DATA_ROOT/disabled/osm"
        env_set "DEM_HOST_PATH" "$DATA_ROOT/disabled/dem"
        env_set "ROUTING_HOST_PATH" "$DATA_ROOT/disabled/routing"
        env_set "TILES_HOST_PATH" "$DATA_ROOT/disabled/tiles"
        env_set "OFFLINE_MAP_HOST_PATH" "$DATA_ROOT/disabled/offline-map"
        env_set "BADROUTER_CONFIG_HOST_PATH" "$DATA_ROOT/disabled/badrouter"
        DEPLOYMENT_PROFILE_LABEL="Core"
        ;;
    full|"")
        DEPLOYMENT_PROFILE="full"
        env_set "SKADIA_DEPLOYMENT_PROFILE" "full"
        env_set "COMPOSE_FILE" "$COMPOSE_FILE_VALUE"
        env_set "OSM_DATA_DIR" ""
        env_set "DEM_DATA_DIR" ""
        env_set "ROUTING_GRAPH_PATH" ""
        env_set "TILES_DIR" ""
        env_set "OFFLINE_MAP_DIR" ""
        env_set "BADROUTER_PROFILE_DIR" ""
        env_set "OSM_HOST_PATH" ""
        env_set "DEM_HOST_PATH" ""
        env_set "ROUTING_HOST_PATH" ""
        env_set "TILES_HOST_PATH" ""
        env_set "OFFLINE_MAP_HOST_PATH" ""
        env_set "BADROUTER_CONFIG_HOST_PATH" ""
        DEPLOYMENT_PROFILE_LABEL="Full"
        ;;
    *)
        error "SKADIA_DEPLOYMENT_PROFILE must be core or full, got '$DEPLOYMENT_PROFILE'"
        exit 1
        ;;
esac
profile_summary "$DEPLOYMENT_PROFILE"

detect_available_ram_mib() {
    local mem_bytes=""
    local mem_mib=""

    if [ "$RUNTIME" = "docker" ]; then
        mem_bytes="$("$RUNTIME" info --format '{{.MemTotal}}' 2>/dev/null | tr -d '\r\n ' || true)"
    elif [ "$RUNTIME" = "podman" ]; then
        mem_bytes="$("$RUNTIME" info --format '{{.Host.MemTotal}}' 2>/dev/null | tr -d '\r\n ' || true)"
    fi
    if [[ "$mem_bytes" =~ ^[0-9]+$ ]] && [ "$mem_bytes" -gt 0 ]; then
        echo $(( mem_bytes / 1048576 ))
        return 0
    fi

    if [ -r /proc/meminfo ]; then
        mem_mib="$(awk '/^MemTotal:/ { printf "%d", int($2 / 1024) }' /proc/meminfo 2>/dev/null || true)"
        if [[ "$mem_mib" =~ ^[0-9]+$ ]] && [ "$mem_mib" -gt 0 ]; then
            echo "$mem_mib"
            return 0
        fi
    fi

    if command -v free >/dev/null 2>&1; then
        mem_mib="$(free -m 2>/dev/null | awk '/^Mem:/ { print $2 }' || true)"
        if [[ "$mem_mib" =~ ^[0-9]+$ ]] && [ "$mem_mib" -gt 0 ]; then
            echo "$mem_mib"
            return 0
        fi
    fi

    if command -v sysctl >/dev/null 2>&1; then
        mem_bytes="$(sysctl -n hw.memsize 2>/dev/null | tr -d '\r\n ' || true)"
        if [[ "$mem_bytes" =~ ^[0-9]+$ ]] && [ "$mem_bytes" -gt 0 ]; then
            echo $(( mem_bytes / 1048576 ))
            return 0
        fi
    fi

    echo ""
}

_pg_ram_mib="$(detect_available_ram_mib)"
if [ "$DEPLOYMENT_PROFILE" = "core" ]; then
    if [ -n "$_pg_ram_mib" ] && [ "$_pg_ram_mib" -le 4096 ]; then
        _pg_shared_buffers_default="256MB"
        _pg_mem_limit_default="1g"
    elif [ -n "$_pg_ram_mib" ] && [ "$_pg_ram_mib" -le 8192 ]; then
        _pg_shared_buffers_default="512MB"
        _pg_mem_limit_default="2g"
    else
        _pg_shared_buffers_default="1GB"
        _pg_mem_limit_default="2g"
    fi
else
    if [ -n "$_pg_ram_mib" ] && [ "$_pg_ram_mib" -le 4096 ]; then
        _pg_shared_buffers_default="256MB"
        _pg_mem_limit_default="1536m"
    elif [ -n "$_pg_ram_mib" ] && [ "$_pg_ram_mib" -le 8192 ]; then
        _pg_shared_buffers_default="512MB"
        _pg_mem_limit_default="2g"
    elif [ -n "$_pg_ram_mib" ] && [ "$_pg_ram_mib" -le 16384 ]; then
        _pg_shared_buffers_default="2GB"
        _pg_mem_limit_default="4g"
    else
        _pg_shared_buffers_default="4GB"
        _pg_mem_limit_default="8g"
    fi
fi

_pg_mem_updated=false
if $RECONFIG || ! env_is_set "POSTGRES_SHARED_BUFFERS"; then
    env_set "POSTGRES_SHARED_BUFFERS" "$_pg_shared_buffers_default"
    _pg_mem_updated=true
fi
if $RECONFIG || ! env_is_set "POSTGRES_MEM_LIMIT"; then
    env_set "POSTGRES_MEM_LIMIT" "$_pg_mem_limit_default"
    _pg_mem_updated=true
fi
_pg_sb_effective="$(env_get "POSTGRES_SHARED_BUFFERS")"
_pg_ml_effective="$(env_get "POSTGRES_MEM_LIMIT")"
if $_pg_mem_updated && ! $_db_tuning_done; then
    # Keep Step 7 defaults within the selected container memory tier so
    # CREATE INDEX / VACUUM do not OOM-kill PostgreSQL on 4-8 GiB hosts.
    case "$_pg_ml_effective" in
        1g)
            env_set "POSTGRES_EFFECTIVE_CACHE_SIZE" "512MB"
            env_set "POSTGRES_MAINTENANCE_WORK_MEM" "128MB"
            ;;
        1536m)
            env_set "POSTGRES_EFFECTIVE_CACHE_SIZE" "768MB"
            env_set "POSTGRES_MAINTENANCE_WORK_MEM" "192MB"
            ;;
        2g)
            env_set "POSTGRES_EFFECTIVE_CACHE_SIZE" "1GB"
            env_set "POSTGRES_MAINTENANCE_WORK_MEM" "256MB"
            ;;
        4g)
            env_set "POSTGRES_EFFECTIVE_CACHE_SIZE" "2GB"
            ;;
    esac
fi
if $_pg_mem_updated; then
    if [ -n "$_pg_ram_mib" ]; then
        _pg_ram_gib=$(( (_pg_ram_mib + 512) / 1024 ))
        ok "PostgreSQL memory defaults set for ~${_pg_ram_gib} GiB RAM ($DEPLOYMENT_PROFILE profile): shared_buffers=${_pg_sb_effective}, mem_limit=${_pg_ml_effective}."
    else
        ok "PostgreSQL memory defaults set ($DEPLOYMENT_PROFILE profile): shared_buffers=${_pg_sb_effective}, mem_limit=${_pg_ml_effective}."
    fi
else
    skipped "PostgreSQL memory limits (shared_buffers=${_pg_sb_effective}, mem_limit=${_pg_ml_effective})"
fi
DB_TUNING_LABEL="${DB_TUNING_LABEL:-configured} (shared_buffers=${_pg_sb_effective}, mem_limit=${_pg_ml_effective})"

# ─── Step 9: Optional services (ML / local LLM) ──────────────────────────────

step "Step 9: Optional services"

ML_ENABLED=false
LLM_ENABLED=false
_existing_profiles="$(env_get "COMPOSE_PROFILES")"
if [ "$DEPLOYMENT_PROFILE" = "core" ]; then
    info "Core profile: the ML service and local LLM containers are not available."
elif ! $RECONFIG && env_is_set "COMPOSE_PROFILES" && ! should_prompt_fresh_example_decision "COMPOSE_PROFILES"; then
    profile_list_contains "$_existing_profiles" "ml" && ML_ENABLED=true
    profile_list_contains "$_existing_profiles" "llm" && LLM_ENABLED=true
    skipped "Optional services (ML: $($ML_ENABLED && echo yes || echo no), local LLM: $($LLM_ENABLED && echo yes || echo no))"
elif $QUIET; then
    # Non-interactive runs never enable the heavy optional services on their own;
    # they keep whatever COMPOSE_PROFILES already requests.
    profile_list_contains "$_existing_profiles" "ml" && ML_ENABLED=true
    profile_list_contains "$_existing_profiles" "llm" && LLM_ENABLED=true
else
    # Fresh installs default to yes (Full); a reconfigure keeps the current choice.
    _ml_default="Y/n"
    _llm_default="Y/n"
    if $RECONFIG && env_is_set "COMPOSE_PROFILES" && ! $_env_looks_like_fresh_example && ! $_new_install; then
        profile_list_contains "$_existing_profiles" "ml" || _ml_default="y/N"
        profile_list_contains "$_existing_profiles" "llm" || _llm_default="y/N"
    fi
    echo ""
    echo "Optional services for the Full profile:"
    echo ""
    echo "  ML service (Compose profile 'ml')"
    echo "    Daily readiness score, activity clustering, semantic photo search (describe a photo in"
    echo "    words to find it), and — once an LLM provider is configured — draft gear entries"
    echo "    extracted from uploaded PDF receipts. Runs on the CPU; no GPU needed. Works with local"
    echo "    file storage and S3. The first build downloads PyTorch and takes noticeably longer."
    read -rp "  Enable ML service? [$_ml_default]: " _enable_ml
    case "${_enable_ml:-$([ "$_ml_default" = "Y/n" ] && echo y || echo n)}" in
        [Nn]*) ML_ENABLED=false ;;
        *) ML_ENABLED=true ;;
    esac
    echo ""
    echo "  Local LLM containers (Compose profile 'llm')"
    echo "    Runs a local language-model server and broker on this machine for the experimental"
    echo "    AI chat assistant and document extraction, without an external provider. Local"
    echo "    models need several GB of disk space and RAM; CPU-only inference is slow."
    echo "    Not needed if you connect an external compatible LLM endpoint in the Admin UI."
    echo "    No model is included: after the first start, download one with"
    echo "    ./scripts/compose.sh exec ollama ollama pull <model> and select it in the Admin UI."
    echo "    Uses host port 127.0.0.1:11434 — stop any other local language-model server on that port."
    read -rp "  Enable local LLM containers? [$_llm_default]: " _enable_llm
    case "${_enable_llm:-$([ "$_llm_default" = "Y/n" ] && echo y || echo n)}" in
        [Nn]*) LLM_ENABLED=false ;;
        *) LLM_ENABLED=true ;;
    esac
fi
if [ "$DEPLOYMENT_PROFILE" = "full" ]; then
    ok "Optional services: ML $($ML_ENABLED && echo enabled || echo disabled), local LLM $($LLM_ENABLED && echo enabled || echo disabled)."
fi

# prompt_value KEY LABEL DEFAULT [required] — asks for a .env value, keeping the
# current value (or DEFAULT) on Enter. Required values are re-asked until non-empty.
prompt_value() {
    local key="$1"
    local label="$2"
    local default="$3"
    local required="${4:-}"
    local current
    local input
    current="$(env_get "$key")"
    current="${current:-$default}"
    while true; do
        if [ -n "$current" ]; then
            read -rp "  $label [$current]: " input
            input="${input:-$current}"
        else
            read -rp "  $label: " input
        fi
        if [ -n "$input" ] || [ "$required" != "required" ]; then
            env_set "$key" "$input"
            return 0
        fi
        warn "$label is required."
    done
}

# prompt_secret_value KEY LABEL — asks for a secret without echo. Keeps an
# existing value (or a KEY_FILE reference) on Enter.
prompt_secret_value() {
    local key="$1"
    local label="$2"
    local input
    while true; do
        if env_is_set_or_file "$key"; then
            read -rsp "  $label [keep current]: " input; echo ""
            [ -z "$input" ] && return 0
        else
            read -rsp "  $label: " input; echo ""
        fi
        if [ -z "$input" ]; then
            warn "$label is required."
        elif ! env_value_safe "$input"; then
            warn "$ENV_VALUE_SAFE_HINT"
            warn "Store it in a file and set ${key}_FILE in .env instead."
        else
            env_set "$key" "$input"
            return 0
        fi
    done
}

prompt_external_s3_endpoint() {
    local current
    local input
    current="$(env_get "S3_ENDPOINT")"
    while true; do
        if [ -n "$current" ]; then
            read -rp "  Endpoint URL (e.g. https://s3.example.org) [$current]: " input
            input="${input:-$current}"
        else
            read -rp "  Endpoint URL (e.g. https://s3.example.org): " input
        fi
        if ! ascii_matches "$input" '^https?://[^[:space:]/]+'; then
            warn "Enter a URL starting with https:// or http://."
        elif is_local_garage_endpoint "$input"; then
            warn "The bundled Garage endpoint is not an external S3 endpoint. Enter your provider's endpoint, or re-run setup and choose 'Local S3 via Garage'."
        else
            env_set "S3_ENDPOINT" "$input"
            return 0
        fi
        current=""
    done
}

prompt_external_s3_path_style() {
    local current
    local input
    current="$(env_get "S3_FORCE_PATH_STYLE")"
    current="${current:-true}"
    while true; do
        read -rp "  Use path-style URLs? true for most self-hosted S3 servers (true/false) [$current]: " input
        input="$(printf '%s' "${input:-$current}" | tr '[:upper:]' '[:lower:]')"
        case "$input" in
            true|false)
                env_set "S3_FORCE_PATH_STYLE" "$input"
                return 0
                ;;
        esac
        warn "Enter true or false."
    done
}

prompt_external_s3_settings() {
    echo ""
    echo "External S3 settings (buckets must already exist on the endpoint):"
    prompt_external_s3_endpoint
    prompt_value "S3_REGION" "Region" "us-east-1" required
    prompt_value "S3_BUCKET" "Bucket for originals and media" "skadia-originals" required
    prompt_value "S3_BUCKET_EXPORTS" "Bucket for account exports" "skadia-exports" required
    prompt_value "S3_BUCKET_IMPORTS" "Bucket for account imports" "skadia-imports" required
    prompt_value "S3_BUCKET_OFFLINE_MAP" "Bucket for the offline map (used only with OFFLINE_MAP_STORE=s3)" "skadia-offline-map"
    prompt_external_s3_path_style
    prompt_secret_value "S3_ACCESS_KEY" "Access key"
    prompt_secret_value "S3_SECRET_KEY" "Secret key"
    ok "External S3 settings saved to .env."
}

# ─── Step 10: Storage backend ─────────────────────────────────────────────────

step "Step 10: Storage backend"

GARAGE_INIT_REQUIRED=false
_storage_already_set=false
if [ "$DEPLOYMENT_PROFILE" = "core" ]; then
    _existing_storage_mode="$(env_get "SKADIA_STORAGE_MODE")"
    _existing_storage_backend="$(env_get "STORAGE_BACKEND")"
    _existing_s3_provider="$(env_get "SKADIA_S3_PROVIDER")"
    if ! $RECONFIG && { [ "$_existing_storage_backend" = "s3" ] || [[ "$_existing_storage_mode" == s3-* ]] || [ "$_existing_s3_provider" = "local-garage" ]; }; then
        error "Core profile cannot silently switch an existing S3/Garage storage configuration to local."
        error "Choose Full, or run --reconfigure and deliberately migrate storage before selecting Core."
        exit 1
    fi
    _storage_already_set=true
    STORAGE="local"
    env_set "SKADIA_STORAGE_MODE" "local"
    env_set "STORAGE_BACKEND" "local"
    env_set "SKADIA_S3_PROVIDER" ""
    env_set "GDPR_ARTIFACT_BACKEND" "auto"
    ok "Core profile uses local filesystem storage."
fi
if ! $_storage_already_set && ! $RECONFIG && { env_is_set "SKADIA_STORAGE_MODE" || env_is_set "STORAGE_BACKEND"; } \
    && ! should_prompt_fresh_example_decision "SKADIA_STORAGE_MODE"; then
    skipped "Storage ($(env_get SKADIA_STORAGE_MODE) / backend $(env_get STORAGE_BACKEND))"
    _storage_already_set=true
    STORAGE=$(env_get "SKADIA_STORAGE_MODE")
    if [ -z "$STORAGE" ]; then
        STORAGE=$(env_get "STORAGE_BACKEND")
    fi
fi

if ! $_storage_already_set; then
    STORAGE="local"
    if ! $QUIET; then
        echo ""
        echo "What storage backend do you want to use for uploaded files, photos, and exports?"
        echo "  1) Local filesystem (simplest, recommended for a single server; all features incl. ML work)"
        echo "  2) Local S3 via Garage (S3 API on this machine, included in Skadia; initialized at the end of setup)"
        echo "  3) External S3-compatible endpoint (you provide endpoint, buckets, and credentials)"
        echo ""
        case "$(storage_effective_backend):$(env_get "SKADIA_S3_PROVIDER"):$(env_get "SKADIA_STORAGE_MODE")" in
            *:*:s3-local-garage|s3:local-garage:*) _storage_default="2" ;;
            *:*:s3-external|s3:external:*) _storage_default="3" ;;
            *) _storage_default="1" ;;
        esac
        $_new_install && _storage_default="1"
        read -rp "Storage backend [$_storage_default]: " _storage_choice
        case "${_storage_choice:-$_storage_default}" in
            2) STORAGE="s3-garage" ;;
            3) STORAGE="s3-external" ;;
            *) STORAGE="local" ;;
        esac
    fi

    case "$STORAGE" in
        s3-garage)
            env_set "SKADIA_STORAGE_MODE" "s3-local-garage"
            env_set "STORAGE_BACKEND" "s3"
            env_set "SKADIA_S3_PROVIDER" "local-garage"
            env_set "GDPR_ARTIFACT_BACKEND" "auto"
            if ! env_is_set "S3_ENDPOINT"; then env_set "S3_ENDPOINT" "http://garage:3900"; fi
            if ! env_is_set "S3_BUCKET"; then env_set "S3_BUCKET" "skadia-originals"; fi
            if ! env_is_set "S3_BUCKET_EXPORTS"; then env_set "S3_BUCKET_EXPORTS" "skadia-exports"; fi
            if ! env_is_set "S3_BUCKET_IMPORTS"; then env_set "S3_BUCKET_IMPORTS" "skadia-imports"; fi
            if ! env_is_set "S3_BUCKET_OFFLINE_MAP"; then env_set "S3_BUCKET_OFFLINE_MAP" "skadia-offline-map"; fi
            if ! env_is_set "S3_EXPORTS_PREFIX"; then env_set "S3_EXPORTS_PREFIX" "gdpr/exports"; fi
            if ! env_is_set "S3_IMPORTS_PREFIX"; then env_set "S3_IMPORTS_PREFIX" "gdpr/imports"; fi
            if ! env_is_set "S3_REGION"; then env_set "S3_REGION" "us-east-1"; fi
            if ! env_is_set "S3_FORCE_PATH_STYLE"; then env_set "S3_FORCE_PATH_STYLE" "true"; fi
            ensure_local_garage_s3_credentials
            ok "Storage: Local Garage S3 selected."
            STORAGE_LABEL="Garage (local S3)"
            GARAGE_INIT_REQUIRED=true
            ;;
        s3-external)
            env_set "SKADIA_STORAGE_MODE" "s3-external"
            env_set "STORAGE_BACKEND" "s3"
            env_set "SKADIA_S3_PROVIDER" "external"
            env_set "GDPR_ARTIFACT_BACKEND" "auto"
            if is_local_garage_endpoint "$(env_get "S3_ENDPOINT")"; then
                env_set "S3_ENDPOINT" ""
            fi
            if ! env_is_set "S3_BUCKET_EXPORTS"; then env_set "S3_BUCKET_EXPORTS" "skadia-exports"; fi
            if ! env_is_set "S3_BUCKET_IMPORTS"; then env_set "S3_BUCKET_IMPORTS" "skadia-imports"; fi
            if ! env_is_set "S3_BUCKET_OFFLINE_MAP"; then env_set "S3_BUCKET_OFFLINE_MAP" "skadia-offline-map"; fi
            if ! env_is_set "S3_EXPORTS_PREFIX"; then env_set "S3_EXPORTS_PREFIX" "gdpr/exports"; fi
            if ! env_is_set "S3_IMPORTS_PREFIX"; then env_set "S3_IMPORTS_PREFIX" "gdpr/imports"; fi
            if ! $QUIET; then
                prompt_external_s3_settings
            fi
            STORAGE_LABEL="External S3"
            ;;
        *)
            env_set "SKADIA_STORAGE_MODE" "local"
            env_set "STORAGE_BACKEND" "local"
            env_set "SKADIA_S3_PROVIDER" ""
            env_set "GDPR_ARTIFACT_BACKEND" "auto"
            ok "Storage: local filesystem selected."
            STORAGE_LABEL="Local filesystem"
            ;;
    esac
else
    case "$STORAGE" in
        s3-local-garage)
            env_set "STORAGE_BACKEND" "s3"
            env_set "SKADIA_S3_PROVIDER" "local-garage"
            GARAGE_INIT_REQUIRED=true
            if ! env_is_set "S3_ENDPOINT"; then env_set "S3_ENDPOINT" "http://garage:3900"; fi
            if ! env_is_set "S3_REGION"; then env_set "S3_REGION" "us-east-1"; fi
            if ! env_is_set "S3_FORCE_PATH_STYLE"; then env_set "S3_FORCE_PATH_STYLE" "true"; fi
            ensure_local_garage_s3_credentials
            STORAGE_LABEL="Garage (local S3)"
            ;;
        s3-external)
            env_set "STORAGE_BACKEND" "s3"
            env_set "SKADIA_S3_PROVIDER" "external"
            if is_local_garage_endpoint "$(env_get "S3_ENDPOINT")"; then
                env_set "S3_ENDPOINT" ""
            fi
            STORAGE_LABEL="External S3"
            ;;
        s3)
            STORAGE_LABEL="S3"
            _endpoint=$(env_get "S3_ENDPOINT")
            _provider=$(env_get "SKADIA_S3_PROVIDER")
            if [ "$_provider" = "local-garage" ] || { [ -z "$_provider" ] && is_local_garage_endpoint "$_endpoint"; }; then
                GARAGE_INIT_REQUIRED=true
                env_set "SKADIA_STORAGE_MODE" "s3-local-garage"
                if [ -z "$_provider" ]; then env_set "SKADIA_S3_PROVIDER" "local-garage"; fi
                if ! env_is_set "S3_REGION"; then env_set "S3_REGION" "us-east-1"; fi
                if ! env_is_set "S3_FORCE_PATH_STYLE"; then env_set "S3_FORCE_PATH_STYLE" "true"; fi
                ensure_local_garage_s3_credentials
                STORAGE_LABEL="Garage (local S3)"
            else
                env_set "SKADIA_STORAGE_MODE" "s3-external"
                if [ -z "$_provider" ]; then env_set "SKADIA_S3_PROVIDER" "external"; fi
                if is_local_garage_endpoint "$(env_get "S3_ENDPOINT")"; then
                    env_set "S3_ENDPOINT" ""
                fi
                STORAGE_LABEL="External S3"
            fi
            ;;
        *)
            env_set "SKADIA_STORAGE_MODE" "local"
            env_set "STORAGE_BACKEND" "local"
            env_set "SKADIA_S3_PROVIDER" ""
            STORAGE_LABEL="Local filesystem"
            ;;
    esac
fi

external_s3_missing_settings() {
    local key
    missing_s3=()
    for key in S3_ENDPOINT S3_ACCESS_KEY S3_SECRET_KEY S3_BUCKET S3_BUCKET_EXPORTS S3_BUCKET_IMPORTS S3_REGION; do
        if [[ "$key" == "S3_ACCESS_KEY" || "$key" == "S3_SECRET_KEY" ]]; then
            env_is_set_or_file "$key" || missing_s3+=("$key")
        elif ! env_is_set "$key"; then
            missing_s3+=("$key")
        fi
    done
    [ "${#missing_s3[@]}" -gt 0 ]
}

if [ "$(env_get "STORAGE_BACKEND")" = "s3" ] && ! $GARAGE_INIT_REQUIRED; then
    if external_s3_missing_settings && ! $QUIET; then
        warn "External S3 is missing: ${missing_s3[*]}"
        prompt_external_s3_settings
    fi
    if external_s3_missing_settings; then
        error "External S3 requires ${missing_s3[*]}"
        error "Set these values in .env (or re-run setup interactively) before starting Skadia."
        exit 1
    fi
fi

STORAGE_BACKEND_AFTER="$(storage_effective_backend)"
if ! $_new_install \
    && [ -n "$STORAGE_BACKEND_BEFORE" ] \
    && [ -n "$STORAGE_BACKEND_AFTER" ] \
    && [ "$STORAGE_BACKEND_BEFORE" != "$STORAGE_BACKEND_AFTER" ]; then
    STORAGE_MIGRATION_REQUIRED=true
    STORAGE_MIGRATION_TARGET="$STORAGE_BACKEND_AFTER"
    warn "Storage backend changed from $STORAGE_BACKEND_BEFORE to $STORAGE_BACKEND_AFTER."
    warn "setup.sh updated .env only; it did not migrate existing files."
    warn "Keep the API stopped, back up the database and storage, then run migrate-storage before the next start."
fi

# ─── Compose profiles (derived from Steps 6, 8, 9, and 10) ───────────────────
# Setup-managed profiles: full-local-data, s3, ml, llm, proxy. Any other profile
# an operator added to COMPOSE_PROFILES is preserved unchanged.

_profiles="$(env_get "COMPOSE_PROFILES")"
if [ "$DEPLOYMENT_PROFILE" = "core" ]; then
    for _blocked_profile in full-local-data s3 ml llm; do
        _profiles="$(profile_list_remove "$_profiles" "$_blocked_profile")"
    done
else
    _profiles="$(profile_list_prepend_missing "$_profiles" "full-local-data")"
    if $GARAGE_INIT_REQUIRED; then
        _profiles="$(profile_list_append_missing "$_profiles" "s3")"
    else
        _profiles="$(profile_list_remove "$_profiles" "s3")"
    fi
    if $ML_ENABLED; then
        _profiles="$(profile_list_append_missing "$_profiles" "ml")"
    else
        _profiles="$(profile_list_remove "$_profiles" "ml")"
    fi
    if $LLM_ENABLED; then
        _profiles="$(profile_list_append_missing "$_profiles" "llm")"
    else
        _profiles="$(profile_list_remove "$_profiles" "llm")"
    fi
fi
if [ "$DEPLOYMENT_MODE" = "compose-server" ] && [ "$SERVER_TLS_MODE" != "external-proxy" ]; then
    _profiles="$(profile_list_append_missing "$_profiles" "proxy")"
else
    _profiles="$(profile_list_remove "$_profiles" "proxy")"
fi
# Leave COMPOSE_PROFILES absent when nothing is enabled and it was never set.
if [ -n "$_profiles" ] || env_key_exists "COMPOSE_PROFILES"; then
    env_set "COMPOSE_PROFILES" "$_profiles"
fi
PROFILES_LABEL="${_profiles:-none (core only)}"
ok "Compose profiles: ${PROFILES_LABEL}."

prepare_optional_runtime_dirs
ok "Profile-specific data directories ready."

# ─── Step 11: SMTP ────────────────────────────────────────────────────────────

step "Step 11: SMTP (optional)"

SMTP_CONFIGURED=false
if ! $RECONFIG && env_is_set "SMTP_HOST"; then
    skipped "SMTP ($(env_get SMTP_HOST))"
    SMTP_CONFIGURED=true
fi

SMTP_LABEL="not configured — use Admin UI"

if ! $SMTP_CONFIGURED; then
    if ! $QUIET; then
        echo ""
        echo "Configure SMTP for email notifications?"
        echo "You can also configure this later in the Admin UI under System > Email."
        echo "  1) Configure now"
        echo "  2) Skip (configure later)"
        echo ""
        read -rp "SMTP [2]: " _smtp_choice
        if [[ "${_smtp_choice:-2}" == "1" ]]; then
            read -rp "SMTP host: " _smtp_host
            read -rp "SMTP port [587]: " _smtp_port
            _smtp_port=${_smtp_port:-587}
            read -rp "SMTP username: " _smtp_user
            while true; do
                read -rsp "SMTP password: " _smtp_pass; echo ""
                env_value_safe "$_smtp_pass" && break
                warn "$ENV_VALUE_SAFE_HINT"
                warn "Leave it empty and set the password in Admin UI > System > Email if it needs these characters."
                _smtp_pass=""
                read -rp "Leave SMTP password empty? [y/N]: " _smtp_pass_empty
                case "$_smtp_pass_empty" in [Yy]*) break ;; esac
            done
            read -rp "SMTP from address: " _smtp_from
            echo "TLS mode:"
            echo "  1) starttls (default, port 587)"
            echo "  2) ssl (port 465)"
            echo "  3) none"
            read -rp "TLS mode [1]: " _smtp_tls_choice
            case "${_smtp_tls_choice:-1}" in
                2) _smtp_tls="ssl" ;;
                3) _smtp_tls="none" ;;
                *) _smtp_tls="starttls" ;;
            esac

            if [ -n "$_smtp_host" ]; then
                env_set "SMTP_HOST"     "$_smtp_host"
                env_set "SMTP_PORT"     "$_smtp_port"
                env_set "SMTP_USERNAME" "$_smtp_user"
                env_set "SMTP_PASSWORD" "$_smtp_pass"
                env_set "SMTP_FROM"     "$_smtp_from"
                env_set "SMTP_TLS"      "$_smtp_tls"
                ok "SMTP configured (host: $_smtp_host, port: $_smtp_port, tls: $_smtp_tls)."
                SMTP_LABEL="$_smtp_host:$_smtp_port ($_smtp_tls)"
            else
                warn "No SMTP host entered — skipping."
            fi
        else
            info "SMTP skipped — configure later in Admin UI > System > Email."
        fi
    else
        info "SMTP skipped in quiet mode — configure in .env or Admin UI."
    fi
fi

# ─── Step 12: Registration mode ───────────────────────────────────────────────

step "Step 12: Registration mode"

_reg_already_set=false
if ! $RECONFIG && env_is_set "REGISTRATION_MODE"; then
    skipped "Registration mode ($(env_get REGISTRATION_MODE))"
    _reg_already_set=true
    REG_LABEL=$(env_get "REGISTRATION_MODE")
fi

if ! $_reg_already_set; then
    REG_MODE="invite"
    if ! $QUIET; then
        echo ""
        echo "Registration mode:"
        echo "  1) Invite-only (default — admin creates accounts)"
        echo "  2) Open (anyone can register, email verification required)"
        echo "  3) Approval (anyone can register, admin must approve)"
        echo ""
        read -rp "Registration mode [1]: " _reg_choice
        case "${_reg_choice:-1}" in
            2) REG_MODE="open" ;;
            3) REG_MODE="approval" ;;
            *) REG_MODE="invite" ;;
        esac
        if [ "$REG_MODE" = "open" ] && ! env_is_set "SMTP_HOST"; then
            echo ""
            warn "Open registration sends verification emails, but SMTP is not configured."
            warn "Sign-ups are rejected until SMTP is set up in .env or in Admin UI > System > Email."
            read -rp "Use approval mode instead (admin approves new accounts, no email needed)? [Y/n]: " _reg_switch
            case "${_reg_switch:-y}" in
                [Nn]*) warn "Keeping open registration — configure SMTP before inviting users." ;;
                *) REG_MODE="approval" ;;
            esac
        fi
    fi
    env_set "REGISTRATION_MODE" "$REG_MODE"
    ok "Registration mode: $REG_MODE"
    REG_LABEL="$REG_MODE"
fi
if { $_reg_already_set || $QUIET; } && [ "$(env_get "REGISTRATION_MODE")" = "open" ] && ! env_is_set "SMTP_HOST"; then
    warn "REGISTRATION_MODE=open without SMTP in .env: sign-ups fail until SMTP is configured (Admin UI > System > Email)."
fi

# ─── Step 13: TimescaleDB compression ─────────────────────────────────────────

step "Step 13: TimescaleDB compression"

skipped "TimescaleDB compression is enabled by database migrations and can be changed later in Admin settings."
TS_LABEL="managed in Admin settings"

# ─── Step 14: Admin account ───────────────────────────────────────────────────

step "Step 14: Admin account"

ADMIN_LABEL="create in browser (first user becomes admin)"

# Mirrors the API rules (services/api/internal/auth/validation.go and the
# bootstrap checks in services/api/cmd/api/bootstrap_admin.go). The API refuses
# to start with a bootstrap admin it cannot create, so setup rejects early.
admin_username_valid() {
    local name="$1"
    local len
    len="$(byte_length "$name")"
    [ "$len" -ge 3 ] && [ "$len" -le 30 ] && ascii_matches "$name" '^[A-Za-z0-9][A-Za-z0-9_]*$'
}

# A conservative subset of the addresses the API accepts (net/mail dot-atoms).
admin_email_valid() {
    local email="$1"
    ascii_matches "$email" '^[A-Za-z0-9_%+-]+(\.[A-Za-z0-9_%+-]+)*@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*$'
}

admin_password_problem() {
    local password="$1"
    local len
    len="$(byte_length "$password")"
    if [ "$len" -lt 10 ]; then
        echo "Password must be at least 10 characters."
    elif [ "$len" -gt 1000 ]; then
        echo "Password must be at most 1000 bytes."
    elif ! env_value_safe "$password"; then
        echo "$ENV_VALUE_SAFE_HINT"
    fi
}

_admin_already_set=false
if ! $RECONFIG && { env_is_set "BOOTSTRAP_ADMIN_USER" || env_is_set "BOOTSTRAP_ADMIN_EMAIL"; }; then
    _admin_already_set=true
    _existing_admin_email="$(env_get "BOOTSTRAP_ADMIN_EMAIL")"
    _existing_admin_user="$(env_get "BOOTSTRAP_ADMIN_USER")"
    if [ -z "$_existing_admin_email" ] && [[ "$_existing_admin_user" == *@* ]]; then
        _existing_admin_email="$_existing_admin_user"
    fi
    if [ -n "$_existing_admin_email" ]; then
        skipped "Admin account (${_existing_admin_user:-derived from email}, login: $_existing_admin_email)"
        ADMIN_LABEL="login with $_existing_admin_email${_existing_admin_user:+ (username $_existing_admin_user)}"
    elif postgres_cluster_initialized; then
        info "BOOTSTRAP_ADMIN_* only applies while no user exists and is ignored afterwards."
        info "An admin created from BOOTSTRAP_ADMIN_USER by an earlier version signs in with ${_existing_admin_user}@localhost."
        ADMIN_LABEL="existing install — an earlier bootstrap admin signs in with ${_existing_admin_user}@localhost"
    else
        warn "BOOTSTRAP_ADMIN_USER is set without BOOTSTRAP_ADMIN_EMAIL — the API will refuse to start until this is fixed."
        warn "Add BOOTSTRAP_ADMIN_EMAIL to .env (the admin signs in with this address), remove BOOTSTRAP_ADMIN_USER, or re-run with --reconfigure."
        ADMIN_LABEL="incomplete: BOOTSTRAP_ADMIN_EMAIL missing"
    fi
    if [ -n "$_existing_admin_email" ] && ! postgres_cluster_initialized; then
        _bootstrap_password="$(env_get_secret_or_file "BOOTSTRAP_ADMIN_PASSWORD")"
        _bootstrap_problem=""
        if [ -n "$_existing_admin_user" ] && [[ "$_existing_admin_user" != *@* ]] && ! admin_username_valid "$_existing_admin_user"; then
            _bootstrap_problem="BOOTSTRAP_ADMIN_USER must be 3-30 letters, digits, or underscores."
        elif ! admin_email_valid "$(printf '%s' "$_existing_admin_email" | tr '[:upper:]' '[:lower:]')"; then
            _bootstrap_problem="BOOTSTRAP_ADMIN_EMAIL is not a valid email address."
        elif [ -z "$_bootstrap_password" ]; then
            _bootstrap_problem="BOOTSTRAP_ADMIN_PASSWORD is empty."
        else
            _bootstrap_problem="$(admin_password_problem "$_bootstrap_password")"
        fi
        if [ -n "$_bootstrap_problem" ]; then
            warn "Bootstrap admin settings are invalid: $_bootstrap_problem"
            warn "The API refuses to start until BOOTSTRAP_ADMIN_* is fixed or removed (or re-run with --reconfigure)."
            ADMIN_LABEL="invalid: fix BOOTSTRAP_ADMIN_* in .env"
        fi
    fi
fi

if ! $_admin_already_set; then
    if ! $QUIET; then
        echo ""
        echo "Create initial admin account?"
        echo "Alternatively, the first user created in the browser becomes admin."
        echo "  1) Create now"
        echo "  2) Skip (create in browser)"
        echo ""
        read -rp "Admin account [2]: " _admin_choice
        if [[ "${_admin_choice:-2}" == "1" ]]; then
            echo "Username: 3-30 characters, letters, digits, and underscores; must start with a letter or digit."
            while true; do
                read -rp "Admin username: " _admin_user
                admin_username_valid "$_admin_user" && break
                warn "Invalid username — use 3-30 letters, digits, or underscores."
            done
            echo "You sign in with this email address (not the username)."
            while true; do
                read -rp "Admin email (used for login): " _admin_email
                _admin_email="$(printf '%s' "$_admin_email" | tr '[:upper:]' '[:lower:]')"
                admin_email_valid "$_admin_email" && break
                warn "Enter a valid email address such as admin@example.org."
            done
            echo "Password: at least 10 characters; no \$ # quotes, backticks, or backslashes."
            while true; do
                read -rsp "Admin password: " _admin_pass; echo ""
                _pw_problem="$(admin_password_problem "$_admin_pass")"
                if [ -n "$_pw_problem" ]; then
                    warn "$_pw_problem Try again."
                    continue
                fi
                read -rsp "Confirm password: " _admin_pass2; echo ""
                if [ "$_admin_pass" = "$_admin_pass2" ]; then
                    break
                fi
                warn "Passwords do not match — try again."
            done

            # Ensure the block is present in .env
            if ! grep -q "^# Bootstrap admin" "$SETUP_ENV" 2>/dev/null && \
               ! grep -q "BOOTSTRAP_ADMIN_USER" "$SETUP_ENV" 2>/dev/null; then
                echo "" >> "$SETUP_ENV"
                echo "# Bootstrap admin (optional, consumed on first start when no users exist)" >> "$SETUP_ENV"
                echo "# SECURITY: Remove BOOTSTRAP_ADMIN_PASSWORD after first start" >> "$SETUP_ENV"
            fi
            env_set "BOOTSTRAP_ADMIN_USER"     "$_admin_user"
            env_set "BOOTSTRAP_ADMIN_EMAIL"    "$_admin_email"
            env_set "BOOTSTRAP_ADMIN_PASSWORD" "$_admin_pass"
            ok "Admin account set: $_admin_user — sign in with $_admin_email."
            warn "SECURITY: Remove BOOTSTRAP_ADMIN_PASSWORD from .env after first start."
            ADMIN_LABEL="login with $_admin_email (username $_admin_user)"
        else
            info "Admin account skipped — first user registered in browser becomes admin."
        fi
    else
        info "Admin account skipped in quiet mode."
    fi
fi

# ─── Step 15: Port collision check ────────────────────────────────────────────

step "Step 15: Port collision check"

port_is_in_use() {
    local port="$1"
    local listeners
    case "$(uname -s 2>/dev/null || echo "")" in
        MINGW*|MSYS*|CYGWIN*)
            if command -v netstat >/dev/null 2>&1; then
                # Capture output before awk (avoids pipefail SIGPIPE on early exit)
                # and omit `-p tcp` so Windows IPv6 TCP listeners ([::]:port) are included.
                listeners="$(netstat -ano 2>/dev/null || true)"
                awk -v p=":${port}" '
                    { sub(/\r$/, "") }
                    $1 == "TCP" && length($2) >= length(p) && substr($2, length($2) - length(p) + 1) == p && ($3 == "0.0.0.0:0" || $3 == "[::]:0") {
                        found = 1
                        exit
                    }
                    END { exit found ? 0 : 1 }
                ' <<<"$listeners"
                return $?
            fi
            return 1
            ;;
        *)
            # Capture listener tables before matching: piping into grep -q under
            # pipefail can report a false "free" when the producer gets SIGPIPE.
            listeners="$(ss -tlnp 2>/dev/null || true)"
            grep -qE ":${port}([[:space:]]|$)" <<<"$listeners" && return 0
            listeners="$(netstat -tlnp 2>/dev/null || true)"
            grep -qE ":${port}([[:space:]]|$)" <<<"$listeners"
            return $?
            ;;
    esac
}

find_free_app_port() {
    local busy_port="$1"
    local candidate
    for candidate in 8088 8480 8081 8082 8083 8084 8085 8086 8087 8089 8090 8091 8092 8093 8094 8095 8096 8097 8098 8099; do
        [ "$candidate" = "$busy_port" ] && continue
        if ! port_is_in_use "$candidate"; then
            echo "$candidate"
            return 0
        fi
    done
    echo "8088"
}

_app_port="$(env_get "SKADIA_APP_PORT")"
_app_port="${_app_port:-8080}"
case "$_app_port" in
    ''|*[!0-9]*)
        warn "SKADIA_APP_PORT is not numeric ($_app_port); skipping app port collision check."
        _ports_to_check=()
        ;;
    *)
        if ! $QUIET && port_is_in_use "$_app_port"; then
            warn "Port $_app_port is already in use — Skadia may not start correctly."
            _suggested_port="$(find_free_app_port "$_app_port")"
            read -rp "Use alternative host port for Skadia [$_suggested_port] (Enter to accept, enter a port, or 'keep'): " _port_choice
            _port_choice="${_port_choice:-$_suggested_port}"
            case "$_port_choice" in
                keep|KEEP|Keep)
                    warn "Keeping occupied port $_app_port."
                    ;;
                ''|*[!0-9]*)
                    warn "Invalid port '$_port_choice' — keeping $_app_port."
                    ;;
                *)
                    if [ "$_port_choice" -ge 1 ] && [ "$_port_choice" -le 65535 ]; then
                        _old_app_port="$_app_port"
                        _app_port="$_port_choice"
                        env_set "SKADIA_APP_PORT" "$_app_port"
                        if [ "$(env_get "APP_URL")" = "http://localhost:${_old_app_port}" ]; then
                            env_set "APP_URL" "http://localhost:${_app_port}"
                        fi
                        if [ "$(env_get "FRONTEND_URL")" = "http://localhost:${_old_app_port}" ]; then
                            env_set "FRONTEND_URL" "http://localhost:${_app_port}"
                        fi
                        ok "Updated SKADIA_APP_PORT to $_app_port."
                    else
                        warn "Port '$_port_choice' out of range (1-65535) — keeping $_app_port."
                    fi
                    ;;
            esac
        fi
        case "$DEPLOYMENT_MODE" in
            compose-server)
                case "$SERVER_TLS_MODE" in
                    lan-http) _ports_to_check=(80 "$_app_port") ;;
                    external-proxy) _ports_to_check=("$_app_port") ;;
                    *) _ports_to_check=(80 443 "$_app_port") ;;
                esac
                ;;
            development)
                _ports_to_check=(5173 "$_app_port")
                ;;
            *)
                _ports_to_check=("$_app_port")
                ;;
        esac
        ;;
esac

if $LLM_ENABLED; then
    _ports_to_check+=(11434)
fi

# Rootless Podman can only publish ports at or above
# net.ipv4.ip_unprivileged_port_start; the bundled proxy needs 80 (and 443).
if [ "$RUNTIME" = "podman" ] && [ "$(id -u)" != "0" ] && [ -r /proc/sys/net/ipv4/ip_unprivileged_port_start ]; then
    _unpriv_start="$(tr -d '[:space:]' < /proc/sys/net/ipv4/ip_unprivileged_port_start)"
    for port in "${_ports_to_check[@]}"; do
        if [[ "$_unpriv_start" =~ ^[0-9]+$ ]] && [ "$port" -lt "$_unpriv_start" ]; then
            warn "Rootless Podman cannot publish port $port (unprivileged ports start at $_unpriv_start)."
            warn "Allow it with: sudo sysctl net.ipv4.ip_unprivileged_port_start=80 (persist it in /etc/sysctl.d/)."
            break
        fi
    done
fi

_port_ok=true
for port in "${_ports_to_check[@]}"; do
    if port_is_in_use "$port"; then
        warn "Port $port is already in use — Skadia may not start correctly."
        _port_ok=false
    fi
done
if $_port_ok && [ "${#_ports_to_check[@]}" -gt 0 ]; then
    _ports_label=""
    for port in "${_ports_to_check[@]}"; do
        if [ -z "$_ports_label" ]; then
            _ports_label="$port"
        else
            _ports_label="$_ports_label, $port"
        fi
    done
    ok "Ports $_ports_label are free."
fi

# ─── Step 16: Compose render check ────────────────────────────────────────────

step "Step 16: Compose render check"

# Compose checks exactly the file that is installed afterwards.
env_set "SKADIA_SETUP_STATE" "complete"
_compose_file_for_check="$(env_get "COMPOSE_FILE")"
_compose_profiles_for_check="$(env_get "COMPOSE_PROFILES")"
_compose_separator_for_check="$(env_get "COMPOSE_PATH_SEPARATOR")"
if COMPOSE_FILE="${_compose_file_for_check:-docker-compose.yml}" \
   COMPOSE_PROFILES="${_compose_profiles_for_check:-}" \
   COMPOSE_PATH_SEPARATOR="${_compose_separator_for_check:-:}" \
   "$RUNTIME" compose --env-file "$SETUP_ENV" config >/dev/null; then
    ok "Compose configuration renders successfully."
else
    error "Compose configuration did not render. Review .env and docker-compose.yml."
    exit 1
fi
install_setup_files

# ─── Step 17: Local Garage initialization ─────────────────────────────────────

step "Step 17: Local Garage initialization"

GARAGE_INIT_DONE=false
if ! $GARAGE_INIT_REQUIRED; then
    skipped "Garage initialization (local Garage S3 not selected)"
else
    _run_garage_init=false
    if $QUIET; then
        if $INIT_GARAGE_FLAG; then
            _run_garage_init=true
        else
            info "Quiet mode: run ./scripts/init-garage.sh --start (or pass --init-garage) before starting Skadia."
        fi
    else
        echo ""
        if [ -f "$DATA_ROOT/garage/meta/cluster_layout" ]; then
            echo "Local Garage already has data. Initialization is safe to repeat (completed steps are skipped);"
            echo "run it again only if buckets or the access key changed."
            _garage_default="n"
            _garage_hint="[y/N]"
        else
            echo "Local Garage S3 needs a one-time initialization (node layout, buckets, access key)."
            echo "This starts only the garage container; the API will fail to start until this is done."
            _garage_default="y"
            _garage_hint="[Y/n]"
        fi
        read -rp "Initialize Garage now? $_garage_hint: " _garage_choice
        case "${_garage_choice:-$_garage_default}" in
            [Yy]*) _run_garage_init=true ;;
            *)
                if [ "$_garage_default" = "y" ]; then
                    info "Skipped — run ./scripts/init-garage.sh --start before starting Skadia."
                else
                    GARAGE_INIT_DONE=true
                    info "Skipped — Garage was initialized before."
                fi
                ;;
        esac
    fi
    if $_run_garage_init; then
        if SKADIA_CONTAINER_RUNTIME="$RUNTIME" "$PROJECT_ROOT/scripts/init-garage.sh" --start; then
            GARAGE_INIT_DONE=true
            ok "Garage initialized."
        elif $QUIET; then
            error "Garage initialization failed — fix the error above, then run ./scripts/init-garage.sh --start."
            exit 1
        else
            warn "Garage initialization failed — fix the error above, then run ./scripts/init-garage.sh --start."
        fi
    fi
fi

# ─── Step 18: Summary ─────────────────────────────────────────────────────────

step "Step 18: Summary"

DOMAIN_DISPLAY=$(env_get "DOMAIN")
DOMAIN_URL=$(env_get "APP_URL")
if [ -z "$DOMAIN_URL" ]; then
    [[ "$DOMAIN_DISPLAY" == "localhost" ]] && DOMAIN_URL="http://localhost:${_app_port:-8080}" || DOMAIN_URL="https://$DOMAIN_DISPLAY"
fi

echo ""
echo -e "${BOLD}${CYAN}===============================================================${NC}"
echo -e "${BOLD}  Skadia Setup Complete${NC}"
echo -e "${BOLD}${CYAN}===============================================================${NC}"
echo ""
printf "  %-25s %s\n" "Domain:"           "$DOMAIN_URL"
printf "  %-25s %s\n" "Deployment profile:" "${DEPLOYMENT_PROFILE_LABEL:-Full}"
printf "  %-25s %s\n" "Storage:"          "${STORAGE_LABEL:-local filesystem}"
printf "  %-25s %s\n" "Database:"         "${DB_TUNING_LABEL:-configured}"
printf "  %-25s %s\n" "SMTP:"             "${SMTP_LABEL:-not configured — use Admin UI}"
printf "  %-25s %s\n" "Registration:"     "${REG_LABEL:-invite}"
printf "  %-25s %s\n" "Profiles:"         "${PROFILES_LABEL:-none (core only)}"
printf "  %-25s %s\n" "Compression:"      "${TS_LABEL:-true}"
printf "  %-25s %s\n" "Admin account:"    "${ADMIN_LABEL:-create in browser}"

if [ ${#GENERATED_SECRETS[@]} -gt 0 ]; then
    echo ""
    if $QUIET; then
        echo -e "  ${YELLOW}Generated secrets saved in .env; values suppressed in quiet mode.${NC}"
        for key in "${!GENERATED_SECRETS[@]}"; do
            printf "    %-30s = %s\n" "$key" "<saved in .env>"
        done
    else
        echo -e "  ${YELLOW}Generated secrets (shown only once — saved in .env):${NC}"
        for key in "${!GENERATED_SECRETS[@]}"; do
            printf "    %-30s = %s\n" "$key" "${GENERATED_SECRETS[$key]}"
        done
    fi
fi

echo ""
echo "  Next steps:"
echo "    1. Review .env for additional settings"
if $STORAGE_MIGRATION_REQUIRED; then
    _next_step=2
    if $GARAGE_INIT_REQUIRED && ! $GARAGE_INIT_DONE; then
        echo "    $_next_step. Initialize Garage:      ./scripts/init-garage.sh --start"
        _next_step=$((_next_step + 1))
    fi
    echo "    $_next_step. Keep API stopped:       ./scripts/compose.sh stop api ml"
    _next_step=$((_next_step + 1))
    echo "    $_next_step. Run storage dry-run:    ./scripts/compose.sh run --rm api /api migrate-storage -target=$STORAGE_MIGRATION_TARGET --dry-run"
    _next_step=$((_next_step + 1))
    echo "    $_next_step. Run storage migration: ./scripts/compose.sh run --rm api /api migrate-storage -target=$STORAGE_MIGRATION_TARGET"
    _next_step=$((_next_step + 1))
    echo "    $_next_step. Start services:         ./scripts/compose.sh up -d --build --remove-orphans"
    _next_step=$((_next_step + 1))
    echo "    $_next_step. Open in browser:        $DOMAIN_URL"
    _next_step=$((_next_step + 1))
    echo "    $_next_step. Verify SMTP:            Admin UI > System > Email > Send Test Email"
elif $GARAGE_INIT_REQUIRED && ! $GARAGE_INIT_DONE; then
    echo "    2. Initialize Garage: ./scripts/init-garage.sh --start"
    echo "    3. Start services:    ./scripts/compose.sh up -d --build --remove-orphans"
    echo "    4. Open in browser:   $DOMAIN_URL"
    echo "    5. Verify SMTP:       Admin UI > System > Email > Send Test Email"
else
    echo "    2. Start services:  ./scripts/compose.sh up -d --build --remove-orphans"
    echo "    3. Open in browser: $DOMAIN_URL"
    echo "    4. Verify SMTP:     Admin UI > System > Email > Send Test Email"
fi
if $LLM_ENABLED; then
    echo ""
    echo "  Local LLM: no model is included. After the first start, download one with"
    echo "    ./scripts/compose.sh exec ollama ollama pull <model>"
    echo "  and select it in the Admin UI."
fi
if profile_list_contains "$_existing_profiles" "proxy" && ! profile_list_contains "$(env_get "COMPOSE_PROFILES")" "proxy"; then
    echo ""
    echo "  The bundled proxy is no longer used. Stop a running proxy container so it frees ports 80/443:"
    echo "    ./scripts/compose.sh stop proxy"
fi
echo ""
echo -e "${BOLD}${CYAN}===============================================================${NC}"
echo ""
