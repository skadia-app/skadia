#!/usr/bin/env bash
# Skadia — Initial Setup Script
#
# Run before first `podman compose up -d`.
# Safe to re-run — skips already-configured steps.
#
# Usage:
#   ./scripts/setup.sh              # interactive
#   ./scripts/setup.sh --quiet      # non-interactive (CI/automation)
#   ./scripts/setup.sh --reconfigure  # re-ask all questions (generated secrets are kept; no effect with --quiet)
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

# A quiet run asks nothing, so there is nothing to decide again. It keeps every
# decision in .env and only fills in what is missing.
RECONFIG_IGNORED=false
if $QUIET && $RECONFIG; then
    RECONFIG=false
    RECONFIG_IGNORED=true
fi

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
# shellcheck source=scripts/lib/storage_config.sh
source "$PROJECT_ROOT/scripts/lib/storage_config.sh"
# shellcheck source=scripts/lib/prompts.sh
source "$PROJECT_ROOT/scripts/lib/prompts.sh"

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
SUMMARY_PENDING=false

# When Git Bash was launched from Explorer or PowerShell, its window closes as
# soon as the script ends, including after an error, and the output would never
# be seen. Pause on exit in interactive Windows sessions.
finish_setup() {
    local status=$?
    [ -z "$SETUP_DRAFT_DIR" ] || rm -rf "$SETUP_DRAFT_DIR" || true
    if [ "$SETUP_ENV" != ".env" ]; then
        warn "Setup did not finish. .env, garage/garage.toml and the HTTPS redirect were not changed." || true
    elif $SUMMARY_PENDING; then
        echo ""
        warn "Setup stopped before Garage was initialized. The configuration is saved." || true
        print_summary "Skadia Configuration Saved" || true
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
    echo -e "${YELLOW}--reconfigure: all prompts will be re-asked (generated secrets are kept).${NC}"
elif $RECONFIG_IGNORED; then
    echo "--reconfigure has no effect with --quiet: no questions are asked, your previous choices stay."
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

# encryption_key_variable — prints which variable holds the key the API encrypts
# with, empty if none does. Same order as services/api/internal/secretstore/ring.go.
encryption_key_variable() {
    local key
    for key in ENCRYPTION_KEY {SETTINGS,OAUTH,LLM,KOMOOT}_ENCRYPTION_KEY; do
        if env_is_set_or_file "$key"; then
            printf '%s\n' "$key"
            return 0
        fi
    done
}

# env_set_secret KEY VALUE — also removes a KEY_FILE reference, which the API
# would prefer to the new value.
env_set_secret() {
    env_set "$1" "$2"
    if env_is_set "$1_FILE"; then env_set "$1_FILE" ""; fi
}

env_get_secret_or_file() {
    local key="$1"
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
    env_get "$key"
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
SECURE_ENV_LABEL=".env" secure_env_require_readable_secrets "$SETUP_ENV"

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
                    ask_yes_no "Continue anyway?" n
                    [ "$ANSWER" = "y" ] || exit 1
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
                    ask_yes_no "Continue anyway?" n
                    [ "$ANSWER" = "y" ] || exit 1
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
    && ! env_is_set_or_file "JWT_SECRET"; then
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
if { $_env_looks_like_fresh_example || $SETUP_RESUMED_INCOMPLETE; } && ! postgres_cluster_initialized; then
    _new_install=true
fi
if $SETUP_RESUMED_INCOMPLETE; then
    RECONFIG=true
fi

storage_resolve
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
# .env.example used to set the torch version of the ML image, so setup copied it
# into .env, where it outlives every update. Empty, it follows the default of
# docker-compose.yml. Any other build is the operator's choice.
if [ "$(env_get "ML_TORCH_PACKAGE")" = "torch==2.10.0+cpu" ]; then
    env_set "ML_TORCH_PACKAGE" ""
    info "Cleared the outdated ML_TORCH_PACKAGE in .env; the ML image uses the default torch version."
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

generate_secret() {
    local value
    value="$(gen_secret)"
    require_secret "$value" "$1"
    env_set "$1" "$value"
    GENERATED_SECRETS["$1"]="$value"
    ok "$1 generated."
}

# encryption_key_outside_env — prints an encryption key variable that this shell
# sets and .env does not set to the same value. Compose prefers the shell.
encryption_key_outside_env() {
    local key
    for key in {,SETTINGS_,OAUTH_,LLM_,KOMOOT_}ENCRYPTION_KEY{,_FILE}; do
        if [ -n "${!key:-}" ] && [ "${!key}" != "$(env_get "$key")" ]; then
            printf '%s\n' "$key"
            return 0
        fi
    done
}

# An installation from before there was one key keeps encrypting with the same key.
# The older variables stay: values can still depend on each of them. Without
# ENCRYPTION_KEY the API uses them, so an unclear case is left to the administrator.
ensure_encryption_key() {
    local from outside
    from="$(encryption_key_variable)"
    outside="$(encryption_key_outside_env)"
    if [ -n "$outside" ]; then
        warn "$outside is set in this shell, but not with the same value in .env. The encryption keys in .env were not changed."
        warn "Enter the key Skadia uses as ENCRYPTION_KEY in .env."
        return 0
    fi
    if [ "$from" = "ENCRYPTION_KEY" ]; then
        ok "ENCRYPTION_KEY already set."
        return 0
    fi
    if [ -z "$from" ]; then
        if postgres_cluster_initialized && ! env_is_set_or_file "ENCRYPTION_KEY_PREVIOUS"; then
            warn "There is a database, but no encryption key in .env. If Skadia has stored passwords or API keys, it needs the earlier key to read them: add it as ENCRYPTION_KEY_PREVIOUS."
        fi
        generate_secret ENCRYPTION_KEY
        return 0
    fi
    # The API prefers the file as well.
    if env_is_set "${from}_FILE"; then from="${from}_FILE"; fi
    # A reference depends on its place in .env and on the variable it names.
    if [[ "$(env_get "$from")" == *'$'* ]]; then
        warn "$from refers to another variable. ENCRYPTION_KEY was not written, so nothing changes for Skadia."
        warn "Enter the key itself as ENCRYPTION_KEY in .env, or the path of its file as ENCRYPTION_KEY_FILE."
        return 0
    fi
    env_set "ENCRYPTION_KEY${from#*ENCRYPTION_KEY}" "$(env_get_raw "$from")"
    ok "ENCRYPTION_KEY${from#*ENCRYPTION_KEY} taken over from $from."
    info "Keep the older encryption keys in .env until the system settings show that no value needs them."
}
ensure_encryption_key

# Secrets that are never overwritten
for key in JWT_SECRET ML_CALLBACK_SECRET GARAGE_RPC_SECRET GARAGE_ADMIN_TOKEN; do
    if [[ "$key" == "GARAGE_RPC_SECRET" || "$key" == "GARAGE_ADMIN_TOKEN" ]]; then
        _secret_present=false
        env_is_set "$key" && _secret_present=true
    else
        _secret_present=false
        env_is_set_or_file "$key" && _secret_present=true
    fi
    if ! $_secret_present; then
        generate_secret "$key"
    else
        ok "$key already set."
    fi
done

ensure_local_garage_s3_credentials() {
    GARAGE_KEYS_NEW=false
    storage_apply_garage_credential ACCESS_KEY gen_garage_access_key
    require_secret "$STORAGE_CREDENTIAL" "S3_ACCESS_KEY"
    case "$STORAGE_CREDENTIAL_SOURCE" in
        generated|GARAGE_*) ok "S3_ACCESS_KEY set for local Garage." ;;
    esac
    [ "$STORAGE_CREDENTIAL_SOURCE" != "generated" ] || GARAGE_KEYS_NEW=true

    storage_apply_garage_credential SECRET_KEY gen_secret
    require_secret "$STORAGE_CREDENTIAL" "S3_SECRET_KEY"
    case "$STORAGE_CREDENTIAL_SOURCE" in
        generated)
            GARAGE_KEYS_NEW=true
            GENERATED_SECRETS["S3_SECRET_KEY"]="$STORAGE_CREDENTIAL"
            ok "S3_SECRET_KEY generated for local Garage."
            ;;
        GARAGE_*) ok "S3_SECRET_KEY set for local Garage." ;;
    esac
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
    if ! $QUIET; then
        echo ""
        echo "Deployment mode:"
        echo "  1) Private/local Compose install (localhost, built app container)"
        echo "  2) Server Compose install reachable from other machines (public HTTPS domain, LAN, or your own reverse proxy)"
        echo "  3) Development (Vite frontend on :5173)"
        echo ""
        ask_choice "Deployment mode" "$_previous_deployment_mode" compose-local compose-server development
        DEPLOYMENT_MODE="$ANSWER"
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

trusted_proxy_answer_valid() { [ "$1" = "-" ] || trusted_proxy_cidrs_valid "$1"; }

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

server_domain_valid() { [ -n "$1" ] && [ "$1" != "localhost" ]; }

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
        echo ""
        echo "How will users reach this server?"
        echo "  1) Public domain with HTTPS via Let's Encrypt"
        echo "     Needs a public DNS name pointing at this host and ports 80/443 reachable from the internet."
        echo "  2) Local network only, plain HTTP on port 80 (bundled proxy, no TLS)"
        echo "     Passwords and sessions travel unencrypted — use only in trusted home/office networks."
        echo "  3) Behind my own reverse proxy / TLS terminator (bundled proxy disabled)"
        echo "     Skadia listens on SKADIA_APP_PORT; your proxy forwards requests to it."
        echo ""
        ask_choice "Server access mode" "$_existing_tls_mode" letsencrypt lan-http external-proxy
        SERVER_TLS_MODE="$ANSWER"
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
    DOMAIN="$(env_get "DOMAIN")"
    if [ "$DOMAIN" = "localhost" ]; then
        DOMAIN=""
    fi
    case "$SERVER_TLS_MODE" in
        lan-http) _domain_prompt="Host name or IP address clients use on your network (e.g. 192.168.1.20 or skadia.lan)" ;;
        external-proxy) _domain_prompt="Host name your reverse proxy serves Skadia on (e.g. skadia.example.org)" ;;
        *) _domain_prompt="Public domain for Skadia (e.g. skadia.example.org)" ;;
    esac

    if ! $QUIET; then
        ask_value "$_domain_prompt" "$DOMAIN" server_domain_valid "Enter a host name or address other than localhost."
        DOMAIN="$ANSWER"
    fi
    if ! server_domain_valid "$DOMAIN"; then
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
                ask_value "ACME email for Let's Encrypt" "$ACME_EMAIL"
                ACME_EMAIL="$ANSWER"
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
            warn "Making Skadia reachable from the internet is not recommended at this stage, see SECURITY.md."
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
                ask_yes_no "Does your reverse proxy serve Skadia over HTTPS?" "$([ "$_proxy_scheme" = "http" ] && echo n || echo y)"
                _proxy_scheme="$([ "$ANSWER" = "y" ] && echo https || echo http)"
                echo "Address the Skadia app port binds to on this host:"
                echo "  127.0.0.1    — reverse proxy runs on this host (recommended)"
                echo "  <LAN IP>     — reverse proxy runs on another host; use this host's address on that network"
                echo "  0.0.0.0      — all interfaces (port ${_configured_app_port} serves plain HTTP on every network)"
                ask_value "Bind address" "$_app_bind" is_ipv4_address "Enter an IPv4 address such as 127.0.0.1, 192.168.1.20, or 0.0.0.0."
                _app_bind="$ANSWER"
                echo "Optional: IP addresses/CIDRs of your reverse proxy as seen by Skadia (comma-separated)."
                echo "Needed so login rate limits and audit logs see real client IPs. Leave empty to skip, '-' to clear."
                ask_value "Trusted proxy CIDRs" "$_trusted_proxies" trusted_proxy_answer_valid \
                    "Enter IPs or CIDRs such as 172.16.0.0/12 or 10.0.0.5, separated by commas (no /0)."
                _trusted_proxies="${ANSWER/#-/}"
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
# The database values written in this run. The others may be the user's own.
_db_written=""
_db_type_before=""
case "$(env_get "POSTGRES_RANDOM_PAGE_COST")" in
    "") ;;
    4|4.0) _db_type_before="hdd" ;;
    *) _db_type_before="nvme" ;;
esac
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
    DB_STORAGE_TYPE="${_db_type_before:-nvme}"
    if ! $QUIET; then
        echo ""
        echo "What type of storage does your database use?"
        echo "  1) NVMe/SSD (recommended)"
        echo "  2) HDD"
        echo ""
        echo "Note: SSD/NVMe is strongly recommended. HDD could experience significant"
        echo "performance issues with OSM import and routing features."
        echo ""
        ask_choice "Storage type" "$_db_type_before" nvme hdd
        DB_STORAGE_TYPE="$ANSWER"
    fi

    if [ "$DB_STORAGE_TYPE" = "hdd" ]; then
        _rpc=4.0; _eic=2; _ecs="2GB"; _mwm="256MB"
        _label="HDD"
    else
        _rpc=1.1; _eic=200; _ecs="4GB"; _mwm="512MB"
        _label="NVMe/SSD"
    fi

    for _db_default in "POSTGRES_RANDOM_PAGE_COST=$_rpc" "POSTGRES_EFFECTIVE_IO_CONCURRENCY=$_eic" \
        "POSTGRES_EFFECTIVE_CACHE_SIZE=$_ecs" "POSTGRES_MAINTENANCE_WORK_MEM=$_mwm"; do
        _db_key="${_db_default%%=*}"
        if ! env_is_set "$_db_key" || [ "${_db_type_before:-$DB_STORAGE_TYPE}" != "$DB_STORAGE_TYPE" ]; then
            env_set "$_db_key" "${_db_default#*=}"
            _db_written+=" $_db_key"
        fi
    done
fi
if [ -n "$_db_written" ]; then
    ok "Database tuning written to .env ($_label profile)."
    DB_TUNING_LABEL="$_label optimized"
else
    $_db_tuning_done || ok "Database tuning in .env stays unchanged ($_label)."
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
        ask_choice "Deployment profile" "$(env_get "SKADIA_DEPLOYMENT_PROFILE")" full core
        DEPLOYMENT_PROFILE="$ANSWER"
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
if ! env_is_set "POSTGRES_SHARED_BUFFERS"; then
    env_set "POSTGRES_SHARED_BUFFERS" "$_pg_shared_buffers_default"
    _db_written+=" POSTGRES_SHARED_BUFFERS"
    _pg_mem_updated=true
fi
if ! env_is_set "POSTGRES_MEM_LIMIT"; then
    env_set "POSTGRES_MEM_LIMIT" "$_pg_mem_limit_default"
    _pg_mem_updated=true
fi
_pg_ml_effective="$(env_get "POSTGRES_MEM_LIMIT")"

# memory_mib VALUE — prints a memory size such as 1536m, 2GB or 2147483648
# (bytes) in MiB, rounded down, or nothing if it is not one.
memory_mib() {
    local mib
    [[ "${1,,}" =~ ^([0-9]{1,12})(\.[0-9]+)?(([kmgt])i?b?|b)?$ ]] || return 0
    mib="$((10#${BASH_REMATCH[1]}))"
    case "${BASH_REMATCH[4]}" in
        t) mib=$((mib * 1048576)) ;;
        g) mib=$((mib * 1024)) ;;
        m) ;;
        k) mib=$((mib / 1024)) ;;
        *) mib=$((mib / 1048576)) ;;
    esac
    if [ "$mib" -gt 0 ]; then echo "$mib"; fi
}

# New values have to fit the memory limit, which may be the user's own, or
# CREATE INDEX / VACUUM can OOM-kill PostgreSQL.
_pg_limit_mib="$(memory_mib "$_pg_ml_effective")"
if [ -n "$_db_written" ] && [ -z "$_pg_limit_mib" ]; then
    _pg_limit_mib=1024
    warn "Setup cannot tell how much memory POSTGRES_MEM_LIMIT=$_pg_ml_effective allows and chooses new database values for 1 GiB."
fi
for _db_share in POSTGRES_SHARED_BUFFERS:2 POSTGRES_EFFECTIVE_CACHE_SIZE:2 POSTGRES_MAINTENANCE_WORK_MEM:8; do
    _db_key="${_db_share%:*}"
    [[ "$_db_written " == *" $_db_key "* ]] || continue
    _db_max=$((_pg_limit_mib / ${_db_share#*:}))
    if [ "$(memory_mib "$(env_get "$_db_key")")" -gt "$_db_max" ]; then
        env_set "$_db_key" "$( ((_db_max % 1024)) && echo "${_db_max}MB" || echo "$((_db_max / 1024))GB")"
    fi
done
_pg_sb_effective="$(env_get "POSTGRES_SHARED_BUFFERS")"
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
    _ml_default="y"
    _llm_default="y"
    if $RECONFIG && env_is_set "COMPOSE_PROFILES" && ! $_env_looks_like_fresh_example && ! $_new_install; then
        profile_list_contains "$_existing_profiles" "ml" || _ml_default="n"
        profile_list_contains "$_existing_profiles" "llm" || _llm_default="n"
    fi
    echo ""
    echo "Optional services for the Full profile:"
    echo ""
    echo "  ML service (Compose profile 'ml')"
    echo "    Daily readiness score, activity clustering, semantic photo search (describe a photo in"
    echo "    words to find it), and — once an LLM provider is configured — draft gear entries"
    echo "    extracted from uploaded PDF receipts. Runs on the CPU; no GPU needed. Works with local"
    echo "    file storage and S3. The first build downloads PyTorch and takes noticeably longer."
    ask_yes_no "  Enable ML service?" "$_ml_default"
    [ "$ANSWER" = "n" ] || ML_ENABLED=true
    echo ""
    echo "  Local LLM containers (Compose profile 'llm')"
    echo "    Runs a local language-model server and broker on this machine for the experimental"
    echo "    AI chat assistant and document extraction, without an external provider. Local"
    echo "    models need several GB of disk space and RAM; CPU-only inference is slow."
    echo "    Not needed if you connect an external compatible LLM endpoint in the Admin UI."
    echo "    No model is included: after the first start, download one with"
    echo "    ./scripts/compose.sh exec ollama ollama pull <model> and select it in the Admin UI."
    echo "    Uses host port 127.0.0.1:11434 — stop any other local language-model server on that port."
    ask_yes_no "  Enable local LLM containers?" "$_llm_default"
    [ "$ANSWER" = "n" ] || LLM_ENABLED=true
fi
if [ "$DEPLOYMENT_PROFILE" = "full" ]; then
    ok "Optional services: ML $($ML_ENABLED && echo enabled || echo disabled), local LLM $($LLM_ENABLED && echo enabled || echo disabled)."
fi

# ask_s3_setting KEY LABEL [CHECK HINT] — asks for an external S3 setting and
# suggests the value in .env or else the default.
ask_s3_setting() {
    local current
    current="$(env_get "$1")"
    ask_value "  $2" "${current:-$(storage_default "$1")}" "${@:3}"
    env_set "$1" "$ANSWER"
}

# ask_s3_secret KEY LABEL — asks for a secret without echo. Enter keeps the one
# in use, wherever it is set, but never a key of the bundled Garage.
ask_s3_secret() {
    local keep=""
    if $_s3_keep_keys && [[ " $(storage_external_missing) " != *" $1 "* ]]; then keep=" [keep current]"; fi
    while true; do
        ask "  $2$keep: " s
        if [ -z "$ANSWER" ]; then
            [ -z "$keep" ] || return 0
            warn "$2 is required."
        elif env_value_safe "$ANSWER"; then
            env_set_secret "$1" "$ANSWER"
            return 0
        else
            warn "$ENV_VALUE_SAFE_HINT"
            warn "Store it in a file and set $1_FILE in .env instead."
        fi
    done
}

external_s3_endpoint_valid() {
    ascii_matches "$1" '^https?://[^[:space:]/]+' && ! storage_is_garage_endpoint "$1"
}

is_true_or_false() { [[ "$1" =~ ^([Tt][Rr][Uu][Ee]|[Ff][Aa][Ll][Ss][Ee])$ ]]; }

# prompt_external_s3_settings PATH_STYLE — PATH_STYLE is the suggestion for S3_FORCE_PATH_STYLE.
prompt_external_s3_settings() {
    echo ""
    echo "External S3 settings (buckets must already exist on the endpoint):"
    ask_value "  Endpoint URL (e.g. https://s3.example.org)" "$(env_get "S3_ENDPOINT")" external_s3_endpoint_valid \
        "Enter your provider's URL starting with https:// or http://. For the bundled Garage, re-run setup and choose 'Local S3 via Garage'."
    env_set "S3_ENDPOINT" "$ANSWER"
    ask_s3_setting "S3_REGION" "Region" not_empty "Region is required."
    ask_s3_setting "S3_BUCKET" "Bucket for originals and media" not_empty "This bucket is required."
    ask_s3_setting "S3_BUCKET_EXPORTS" "Bucket for account exports" not_empty "This bucket is required."
    ask_s3_setting "S3_BUCKET_IMPORTS" "Bucket for account imports" not_empty "This bucket is required."
    ask_s3_setting "S3_BUCKET_OFFLINE_MAP" "Bucket for the offline map (used only with OFFLINE_MAP_STORE=s3)"
    ask_value "  Use path-style URLs? true for most self-hosted S3 servers (true/false)" \
        "$1" is_true_or_false "Enter true or false."
    env_set "S3_FORCE_PATH_STYLE" "$(printf '%s' "$ANSWER" | tr '[:upper:]' '[:lower:]')"
    ask_s3_secret "S3_ACCESS_KEY" "Access key"
    ask_s3_secret "S3_SECRET_KEY" "Secret key"
    ok "External S3 settings saved to .env."
}

# ─── Step 10: Storage backend ─────────────────────────────────────────────────

step "Step 10: Storage backend"

# A contradiction in .env is never resolved by guessing, only by a storage choice
# made in this run.
stop_on_storage_conflict() {
    [ "$STORAGE_STATE" = "invalid" ] || return 0
    error "The storage settings in .env contradict each other: $STORAGE_PROBLEM."
    error "Run ./scripts/setup.sh --reconfigure and choose the storage, or correct these keys in .env."
    exit 1
}

GARAGE_INIT_REQUIRED=false
STORAGE="local"
_storage_location_before="$(storage_location)"
_storage_kept=false
if [ "$DEPLOYMENT_PROFILE" = "core" ]; then
    if $QUIET || ! $RECONFIG; then stop_on_storage_conflict; fi
    if ! $RECONFIG && [ "$STORAGE_STATE" != "local" ]; then
        error "Core profile cannot silently switch an existing S3/Garage storage configuration to local."
        error "Choose Full, or run --reconfigure and deliberately migrate storage before selecting Core."
        exit 1
    fi
elif ! $RECONFIG && { env_is_set "SKADIA_STORAGE_MODE" || env_is_set "STORAGE_BACKEND"; } \
    && ! should_prompt_fresh_example_decision "SKADIA_STORAGE_MODE"; then
    stop_on_storage_conflict
    skipped "Storage ($(env_get SKADIA_STORAGE_MODE) / backend $(env_get STORAGE_BACKEND))"
    _storage_kept=true
    STORAGE="$STORAGE_STATE"
elif $QUIET; then
    stop_on_storage_conflict
else
    echo ""
    echo "What storage backend do you want to use for uploaded files, photos, and exports?"
    echo "  1) Local filesystem (simplest, recommended for a single server; all features incl. ML work)"
    echo "  2) Local S3 via Garage (S3 API on this machine, included in Skadia; initialized at the end of setup)"
    echo "  3) External S3-compatible endpoint (you provide endpoint, buckets, and credentials)"
    echo ""
    while true; do
        ask_choice "Storage backend" "$($_new_install && echo local || echo "$STORAGE_IN_USE")" local s3-local-garage s3-external
        STORAGE="$ANSWER"
        if [ "$STORAGE" != "s3-local-garage" ] || $_new_install || ! storage_has_external; then break; fi
        warn "Setup cannot switch from external S3 to Garage directly: files stored at the provider would stay there."
        if [ "$STORAGE_IN_USE" = "local" ]; then
            echo "  Local storage is in use, but .env still has the address of external S3."
            echo "  1. Choose local storage now."
            echo "  2. If no files are left at the provider, empty S3_ENDPOINT and GARAGE_ENDPOINT in .env."
        else
            echo "  1. Choose local storage now and follow the migration steps setup shows at the end."
            echo "  2. After a complete migration, empty S3_ENDPOINT and GARAGE_ENDPOINT in .env."
        fi
        echo "  3. Run ./scripts/setup.sh --reconfigure again and choose Garage."
        [ "$STORAGE_STATE" != "invalid" ] || echo "  If the files already are in Garage, stop here and correct .env instead: $STORAGE_PROBLEM."
    done
fi

if ! $_storage_kept; then
    # A backend set by the user stays, unless it needs the S3 storage that is left.
    case "$(env_get "GDPR_ARTIFACT_BACKEND"):$STORAGE_IN_USE:$STORAGE" in
        :*|s3:s3-*:local) env_set "GDPR_ARTIFACT_BACKEND" "auto" ;;
    esac
    [ "$STORAGE" = "local" ] || storage_set_missing_buckets
fi
case "$STORAGE" in
    s3-local-garage)
        storage_apply_garage
        ! $STORAGE_RESET || info "The S3 settings in .env had no address of Garage and were replaced."
        ensure_local_garage_s3_credentials
        $_storage_kept || ok "Storage: Local Garage S3 selected."
        STORAGE_LABEL="Garage (local S3)"
        GARAGE_INIT_REQUIRED=true
        ;;
    s3-external)
        _path_style="$(env_get "S3_FORCE_PATH_STYLE")"
        if [ "$STORAGE_STATE" = "s3-external" ] && ! $_new_install && [ "$_path_style" != "true" ]; then
            # For external S3 the API takes everything but "true" for false.
            _path_style="false"
        fi
        _s3_endpoint="$(storage_effective S3_ENDPOINT)"
        _s3_keep_keys=false
        if [ "$STORAGE_STATE" = "s3-external" ] || { [ "$STORAGE_STATE" != "s3-local-garage" ] \
            && [ -n "$_s3_endpoint" ] && ! storage_is_garage_endpoint "$_s3_endpoint"; }; then
            _s3_keep_keys=true
        fi
        storage_apply_external
        missing_s3="$(storage_external_missing)"
        if ! $QUIET && { ! $_storage_kept || [ -n "$missing_s3" ]; }; then
            ! $_storage_kept || warn "External S3 is missing: $missing_s3"
            prompt_external_s3_settings "${_path_style:-$(storage_default S3_FORCE_PATH_STYLE)}"
            missing_s3="$(storage_external_missing)"
        fi
        if [ -n "$missing_s3" ]; then
            error "External S3 requires $missing_s3"
            error "Set these values in .env (or re-run setup interactively) before starting Skadia."
            exit 1
        fi
        STORAGE_LABEL="External S3"
        ;;
    *)
        storage_apply_local
        if [ "$DEPLOYMENT_PROFILE" = "core" ]; then
            ok "Core profile uses local filesystem storage."
        elif ! $_storage_kept; then
            ok "Storage: local filesystem selected."
        fi
        STORAGE_LABEL="Local filesystem"
        ;;
esac

STORAGE_BACKEND_AFTER="$(env_get "STORAGE_BACKEND")"
_storage_backend_before="${STORAGE_IN_USE%%-*}"
if ! $_new_install && [ "$_storage_backend_before" != "$STORAGE_BACKEND_AFTER" ]; then
    STORAGE_MIGRATION_REQUIRED=true
    STORAGE_MIGRATION_TARGET="$STORAGE_BACKEND_AFTER"
    warn "Storage backend changed from $_storage_backend_before to $STORAGE_BACKEND_AFTER."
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

_smtp_unchanged=", unchanged"
if ! $SMTP_CONFIGURED; then
    if ! $QUIET; then
        echo ""
        echo "Configure SMTP for email notifications?"
        echo "You can also configure this later in the Admin UI under System > Email."
        echo "  1) Configure now"
        echo "  2) Skip (configure later)"
        echo ""
        ask_choice "SMTP" skip configure skip
        if [ "$ANSWER" = "configure" ]; then
            ask_value "SMTP host" "$(env_get "SMTP_HOST")"
            _smtp_host="$ANSWER"
            _smtp_port="$(env_get "SMTP_PORT")"
            ask_value "SMTP port" "${_smtp_port:-587}"
            _smtp_port="$ANSWER"
            ask_value "SMTP username ('-' for none)" "$(env_get "SMTP_USERNAME")"
            _smtp_user="$ANSWER"
            _smtp_keep=""
            if [ "$_smtp_user" = "-" ]; then
                # The API does not accept a password without a username.
                _smtp_user=""
            elif env_is_set_or_file "SMTP_PASSWORD"; then
                _smtp_keep=" [keep current]"
            fi
            while true; do
                ask "SMTP password$_smtp_keep: " s
                _smtp_pass="$ANSWER"
                env_value_safe "$_smtp_pass" && break
                warn "$ENV_VALUE_SAFE_HINT"
                warn "Leave it empty and set the password in Admin UI > System > Email if it needs these characters."
                _smtp_pass=""
                ask_yes_no "Leave SMTP password empty?" n
                if [ "$ANSWER" = "y" ]; then
                    _smtp_keep=""
                    break
                fi
            done
            ask_value "SMTP from address" "$(env_get "SMTP_FROM")"
            _smtp_from="$ANSWER"
            echo "TLS mode:"
            echo "  1) starttls (default, port 587)"
            echo "  2) ssl (port 465)"
            echo "  3) none"
            ask_choice "TLS mode" "$(env_get "SMTP_TLS")" starttls ssl none
            _smtp_tls="$ANSWER"

            if [ -n "$_smtp_host" ]; then
                env_set "SMTP_HOST"     "$_smtp_host"
                env_set "SMTP_PORT"     "$_smtp_port"
                env_set "SMTP_USERNAME" "$_smtp_user"
                if [ -n "$_smtp_pass" ] || [ -z "$_smtp_keep" ]; then
                    env_set_secret "SMTP_PASSWORD" "$_smtp_pass"
                fi
                env_set "SMTP_FROM"     "$_smtp_from"
                env_set "SMTP_TLS"      "$_smtp_tls"
                ok "SMTP configured (host: $_smtp_host, port: $_smtp_port, tls: $_smtp_tls)."
                _smtp_unchanged=""
            else
                warn "No SMTP host entered — skipping."
            fi
        elif env_is_set "SMTP_HOST"; then
            info "SMTP skipped — the existing settings stay."
        else
            info "SMTP skipped — configure later in Admin UI > System > Email."
        fi
    else
        info "SMTP skipped in quiet mode — configure in .env or Admin UI."
    fi
fi
SMTP_LABEL="not configured — use Admin UI"
if env_is_set "SMTP_HOST"; then
    _smtp_port="$(env_get "SMTP_PORT")"
    _smtp_tls="$(env_get "SMTP_TLS")"
    SMTP_LABEL="$(env_get "SMTP_HOST"):${_smtp_port:-587} (${_smtp_tls:-starttls}$_smtp_unchanged)"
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
        ask_choice "Registration mode" "$(env_get "REGISTRATION_MODE")" invite open approval
        REG_MODE="$ANSWER"
        if [ "$REG_MODE" = "open" ] && ! env_is_set "SMTP_HOST"; then
            echo ""
            warn "Open registration sends verification emails, but SMTP is not configured."
            warn "Sign-ups are rejected until SMTP is set up in .env or in Admin UI > System > Email."
            # An installation that is open already can have SMTP in the Admin UI.
            ask_yes_no "Use approval mode instead (admin approves new accounts, no email needed)?" \
                "$([ "$(env_get "REGISTRATION_MODE")" = "open" ] && echo n || echo y)"
            if [ "$ANSWER" = "y" ]; then
                REG_MODE="approval"
            else
                warn "Keeping open registration — configure SMTP before inviting users."
            fi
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
        ask_choice "Admin account" skip create skip
        if [ "$ANSWER" = "create" ]; then
            echo "Username: 3-30 characters, letters, digits, and underscores; must start with a letter or digit."
            ask_value "Admin username" "$(env_get "BOOTSTRAP_ADMIN_USER")" admin_username_valid "Invalid username — use 3-30 letters, digits, or underscores."
            _admin_user="$ANSWER"
            echo "You sign in with this email address (not the username)."
            ask_value "Admin email (used for login)" "$(env_get "BOOTSTRAP_ADMIN_EMAIL")" admin_email_valid "Enter a valid email address such as admin@example.org."
            _admin_email="$(printf '%s' "$ANSWER" | tr '[:upper:]' '[:lower:]')"
            echo "Password: at least 10 characters; no \$ # quotes, backticks, or backslashes."
            _admin_keep=""
            if env_is_set "BOOTSTRAP_ADMIN_PASSWORD_FILE" || [ -z "$(admin_password_problem "$(env_get "BOOTSTRAP_ADMIN_PASSWORD")")" ]; then
                _admin_keep=" [keep current]"
            fi
            while true; do
                ask "Admin password$_admin_keep: " s
                _admin_pass="$ANSWER"
                [ -n "$_admin_pass" ] || [ -z "$_admin_keep" ] || break
                _pw_problem="$(admin_password_problem "$_admin_pass")"
                if [ -n "$_pw_problem" ]; then
                    warn "$_pw_problem Try again."
                    continue
                fi
                ask "Confirm password: " s
                [ "$ANSWER" != "$_admin_pass" ] || break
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
            [ -z "$_admin_pass" ] || env_set_secret "BOOTSTRAP_ADMIN_PASSWORD" "$_admin_pass"
            ok "Admin account set: $_admin_user — sign in with $_admin_email."
            warn "SECURITY: Remove BOOTSTRAP_ADMIN_PASSWORD from .env after first start."
            ADMIN_LABEL="login with $_admin_email (username $_admin_user)"
        elif env_is_set "BOOTSTRAP_ADMIN_USER" || env_is_set "BOOTSTRAP_ADMIN_EMAIL"; then
            info "Admin account skipped — the existing settings stay."
            ADMIN_LABEL="unchanged — BOOTSTRAP_ADMIN_* in .env"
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

port_answer_valid() {
    case "$1" in
        keep|KEEP|Keep) return 0 ;;
    esac
    [[ "$1" =~ ^[0-9]{1,5}$ ]] && [ "$1" -ge 1 ] && [ "$1" -le 65535 ]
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
            ask_value "Use alternative host port for Skadia (Enter to accept, enter a port, or 'keep')" "$_suggested_port" \
                port_answer_valid "Enter a port from 1 to 65535, or 'keep'."
            if [[ "$ANSWER" == [Kk]* ]]; then
                warn "Keeping occupied port $_app_port."
            else
                _old_app_port="$_app_port"
                _app_port="$ANSWER"
                env_set "SKADIA_APP_PORT" "$_app_port"
                for key in APP_URL FRONTEND_URL; do
                    if [ "$(env_get "$key")" = "http://localhost:${_old_app_port}" ]; then
                        env_set "$key" "http://localhost:${_app_port}"
                    fi
                done
                ok "Updated SKADIA_APP_PORT to $_app_port."
            fi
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

# print_summary [TITLE] — also called by finish_setup if a run ends during Step 17, when
# .env is already replaced: generated secrets are shown only here.
print_summary() {
    local DOMAIN_DISPLAY DOMAIN_URL key i
    local _next_steps=() _garage_is_source=false _width=0
    DOMAIN_DISPLAY=$(env_get "DOMAIN")
    DOMAIN_URL=$(env_get "APP_URL")
    if [ -z "$DOMAIN_URL" ]; then
        [[ "$DOMAIN_DISPLAY" == "localhost" ]] && DOMAIN_URL="http://localhost:${_app_port:-8080}" || DOMAIN_URL="https://$DOMAIN_DISPLAY"
    fi

    echo ""
    echo -e "${BOLD}${CYAN}===============================================================${NC}"
    echo -e "${BOLD}  ${1:-Skadia Setup Complete}${NC}"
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
    add_next_step() { _next_steps+=("$1:" "$2"); } # LABEL COMMAND
    if $GARAGE_INIT_REQUIRED && ! $GARAGE_INIT_DONE; then
        add_next_step "Initialize Garage" "./scripts/init-garage.sh --start"
        _garage_started=true
    fi
    if $STORAGE_MIGRATION_REQUIRED; then
        if [ "$STORAGE_MIGRATION_TARGET" = "local" ] && storage_is_garage_endpoint "$(storage_effective S3_ENDPOINT)"; then
            _garage_is_source=true
        fi
        add_next_step "Keep API stopped" "./scripts/compose.sh stop api ml"
        # Running the API does not start Garage. As the source, Garage is no longer in
        # COMPOSE_PROFILES either.
        if $_garage_is_source || { $GARAGE_INIT_REQUIRED && ! $_garage_started; }; then
            add_next_step "Start Garage" "./scripts/compose.sh --profile s3 up -d garage"
        fi
        add_next_step "Run storage dry-run" "./scripts/compose.sh run --rm api /api migrate-storage -target=$STORAGE_MIGRATION_TARGET --dry-run"
        add_next_step "Run storage migration" "./scripts/compose.sh run --rm api /api migrate-storage -target=$STORAGE_MIGRATION_TARGET"
        if $_garage_is_source; then
            add_next_step "Disconnect Garage" "After a complete migration, empty S3_ENDPOINT and GARAGE_ENDPOINT in .env"
            add_next_step "Stop Garage" "./scripts/compose.sh --profile s3 stop garage"
        fi
    fi
    add_next_step "Start services" "./scripts/compose.sh up -d --build --remove-orphans"
    add_next_step "Open in browser" "$DOMAIN_URL"
    add_next_step "Verify SMTP" "Admin UI > System > Email > Send Test Email"
    for ((i = 0; i < ${#_next_steps[@]}; i += 2)); do
        [ "${#_next_steps[i]}" -le "$_width" ] || _width="${#_next_steps[i]}"
    done
    for ((i = 0; i < ${#_next_steps[@]}; i += 2)); do
        printf '    %d. %-*s %s\n' "$((i / 2 + 2))" "$_width" "${_next_steps[i]}" "${_next_steps[i + 1]}"
    done
    if $LLM_ENABLED; then
        echo ""
        echo "  Local LLM: no model is included. After the first start, download one with"
        echo "    ./scripts/compose.sh exec ollama ollama pull <model>"
        echo "  and select it in the Admin UI."
    fi
    if ! $_new_install && [ "$STORAGE" = "s3-external" ] && [ "$_storage_backend_before" = "s3" ] \
        && [ "$(storage_location)" != "$_storage_location_before" ]; then
        echo ""
        echo "  The S3 address or a bucket changed. Files stored so far stay at the old location;"
        echo "  setup and migrate-storage do not copy them."
    fi
    if profile_list_contains "$_existing_profiles" "proxy" && ! profile_list_contains "$(env_get "COMPOSE_PROFILES")" "proxy"; then
        echo ""
        echo "  The bundled proxy is no longer used. Stop a running proxy container so it frees ports 80/443:"
        echo "    ./scripts/compose.sh stop proxy"
    fi
    echo ""
    echo -e "${BOLD}${CYAN}===============================================================${NC}"
    echo ""
}
GARAGE_INIT_DONE=false
_garage_started=false
$QUIET || SUMMARY_PENDING=true

# ─── Step 17: Local Garage initialization ─────────────────────────────────────

step "Step 17: Local Garage initialization"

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
        # Garage does not know a key generated in this run. Bucket names only
        # change together with the keys.
        if [ -f "$DATA_ROOT/garage/meta/cluster_layout" ] && ! $GARAGE_KEYS_NEW; then
            echo "Local Garage already has data. Initialization is safe to repeat (completed steps are skipped);"
            echo "run it again only if buckets or the access key changed."
            _garage_default="n"
        else
            echo "Local Garage S3 needs a one-time initialization (node layout, buckets, access key)."
            echo "This starts only the garage container; the API will fail to start until this is done."
            _garage_default="y"
        fi
        ask_yes_no "Initialize Garage now?" "$_garage_default"
        if [ "$ANSWER" = "y" ]; then
            _run_garage_init=true
        elif [ "$_garage_default" = "y" ]; then
            info "Skipped — run ./scripts/init-garage.sh --start before starting Skadia."
        else
            GARAGE_INIT_DONE=true
            info "Skipped — Garage was initialized before."
        fi
    fi
    if $_run_garage_init; then
        if SKADIA_CONTAINER_RUNTIME="$RUNTIME" "$PROJECT_ROOT/scripts/init-garage.sh" --start; then
            GARAGE_INIT_DONE=true
            _garage_started=true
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
SUMMARY_PENDING=false
print_summary
