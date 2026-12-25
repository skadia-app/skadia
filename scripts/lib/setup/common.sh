#!/usr/bin/env bash
# Output and helpers used by several parts of setup.sh. The calling script
# provides QUIET, PROJECT_ROOT and SETUP_ENV, the file env_get and env_set use.
# shellcheck disable=SC2034  # ENV_VALUE_SAFE_HINT is used by other parts
set -euo pipefail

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
