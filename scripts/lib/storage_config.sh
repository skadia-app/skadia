#!/usr/bin/env bash
# Storage rules shared by setup.sh and init-garage.sh. They follow what the API
# sees behind docker-compose.yml (services/api/internal/config/config.go); both
# are checked against services/api/internal/config/testdata/storage_cases.tsv.
#
# The calling script provides env_get, env_get_raw, env_is_set and env_set, and
# reads the STORAGE_* results.
# shellcheck disable=SC2034
set -euo pipefail

# Set by storage_resolve:
#   STORAGE_STATE    local, s3-local-garage, s3-external or invalid
#   STORAGE_PROBLEM  why the state is invalid
#   STORAGE_IN_USE   local or s3: where existing files are. A guess for an
#                    invalid state.
STORAGE_STATE=""
STORAGE_PROBLEM=""
STORAGE_IN_USE=""

storage_default() {
    case "$1" in
        S3_ENDPOINT)           printf 'http://garage:3900\n' ;;
        S3_REGION)             printf 'us-east-1\n' ;;
        S3_FORCE_PATH_STYLE)   printf 'true\n' ;;
        S3_BUCKET)             printf 'skadia-originals\n' ;;
        S3_BUCKET_EXPORTS)     printf 'skadia-exports\n' ;;
        S3_BUCKET_IMPORTS)     printf 'skadia-imports\n' ;;
        S3_BUCKET_OFFLINE_MAP) printf 'skadia-offline-map\n' ;;
        S3_EXPORTS_PREFIX)     printf 'gdpr/exports\n' ;;
        S3_IMPORTS_PREFIX)     printf 'gdpr/imports\n' ;;
    esac
}

_storage_trim() {
    local value="$1"
    value="${value#"${value%%[![:space:]]*}"}"
    printf '%s\n' "${value%"${value##*[![:space:]]}"}"
}

storage_is_garage_endpoint() (
    shopt -s nocasematch
    endpoint="$(_storage_trim "$1")"
    while [[ "$endpoint" == */ ]]; do endpoint="${endpoint%/}"; done
    case "$endpoint" in
        "http://garage:3900"|"https://garage:3900"|"http://localhost:3900"|"http://127.0.0.1:3900") return 0 ;;
        *) return 1 ;;
    esac
)

# storage_effective KEY — prints the value the API uses for an S3 setting.
# Endpoint, region and path style only have a default with local Garage.
storage_effective() {
    local value
    value="$(env_get "$1")"
    if [ -z "$value" ] && [ "$1" = "S3_ENDPOINT" ]; then
        value="$(env_get GARAGE_ENDPOINT)"
    fi
    case "$1" in
        S3_ENDPOINT|S3_REGION) value="$(_storage_trim "$value")" ;;
    esac
    if [ -z "$value" ]; then
        case "$1:$STORAGE_STATE" in
            S3_BUCKET*|S3_*_PREFIX:*|*:s3-local-garage) value="$(storage_default "$1")" ;;
        esac
    fi
    printf '%s\n' "$value"
}

storage_resolve() {
    local mode backend provider endpoint
    mode="$(_storage_trim "$(env_get SKADIA_STORAGE_MODE)")"
    backend="$(env_get STORAGE_BACKEND)"
    provider="$(_storage_trim "$(env_get SKADIA_S3_PROVIDER)")"
    STORAGE_STATE=""
    STORAGE_PROBLEM=""
    endpoint="$(storage_effective S3_ENDPOINT)"

    case "$mode:$backend:$provider" in
        local:*) STORAGE_IN_USE="local" ;;
        s3*:*) STORAGE_IN_USE="s3" ;;
        *:local:*) STORAGE_IN_USE="local" ;;
        *:s3:*|*:*:local-garage|*:*:external) STORAGE_IN_USE="s3" ;;
        *) STORAGE_IN_USE="local" ;;
    esac

    if [ -n "$mode" ]; then
        STORAGE_STATE="$mode"
    elif [ "$backend" != "s3" ]; then
        STORAGE_STATE="local"
    elif [ "$provider" = "local-garage" ] || { [ -z "$provider" ] && storage_is_garage_endpoint "$endpoint"; }; then
        STORAGE_STATE="s3-local-garage"
    else
        STORAGE_STATE="s3-external"
    fi

    case "$STORAGE_STATE:$backend:$provider" in
        local::|local:local:) ;;
        s3-local-garage::|s3-local-garage:s3:|s3-local-garage::local-garage|s3-local-garage:s3:local-garage) ;;
        s3-external::|s3-external:s3:|s3-external::external|s3-external:s3:external)
            if storage_is_garage_endpoint "$endpoint"; then
                STORAGE_PROBLEM="external S3 cannot use the bundled Garage endpoint (SKADIA_STORAGE_MODE=${mode:-unset}, SKADIA_S3_PROVIDER=${provider:-unset}, S3_ENDPOINT or GARAGE_ENDPOINT=$endpoint)"
            fi
            ;;
        *)
            STORAGE_PROBLEM="SKADIA_STORAGE_MODE=${mode:-unset}, STORAGE_BACKEND=${backend:-unset} and SKADIA_S3_PROVIDER=${provider:-unset} do not fit together"
            ;;
    esac
    if [ -n "$STORAGE_PROBLEM" ]; then STORAGE_STATE="invalid"; fi
}

# storage_external_missing — prints the settings external S3 needs and .env lacks.
storage_external_missing() {
    local key
    local missing=""
    for key in S3_ENDPOINT S3_ACCESS_KEY S3_SECRET_KEY S3_REGION; do
        case "$key" in
            *_KEY)
                env_is_set "$key" || env_is_set "${key}_FILE" \
                    || env_is_set "GARAGE_${key#S3_}" || missing+=" $key"
                ;;
            *)     [ -n "$(storage_effective "$key")" ] || missing+=" $key" ;;
        esac
    done
    printf '%s\n' "${missing# }"
}

_storage_set_kind() {
    env_set SKADIA_STORAGE_MODE "$1"
    env_set STORAGE_BACKEND "$2"
    env_set SKADIA_S3_PROVIDER "$3"
}

# storage_set_missing KEY... — writes the default of every KEY without a value.
storage_set_missing() {
    local key
    for key in "$@"; do
        env_is_set "$key" || env_set "$key" "$(storage_default "$key")"
    done
}

storage_set_missing_buckets() {
    storage_set_missing S3_BUCKET S3_BUCKET_EXPORTS S3_BUCKET_IMPORTS S3_BUCKET_OFFLINE_MAP \
        S3_EXPORTS_PREFIX S3_IMPORTS_PREFIX
}

# _storage_set_garage_connection — writes the values the API only assumes in
# Garage mode. An external GARAGE_ENDPOINT is kept only if Garage already uses it.
_storage_set_garage_connection() {
    if ! env_is_set S3_ENDPOINT && env_is_set GARAGE_ENDPOINT \
        && { [ "$STORAGE_STATE" = "s3-local-garage" ] || storage_is_garage_endpoint "$(env_get GARAGE_ENDPOINT)"; }; then
        env_set S3_ENDPOINT "$(env_get_raw GARAGE_ENDPOINT)"
    fi
    storage_set_missing S3_ENDPOINT S3_REGION S3_FORCE_PATH_STYLE
}

storage_apply_local() {
    _storage_set_kind local local ""
    STORAGE_STATE="local"
}

storage_apply_garage() {
    _storage_set_garage_connection
    _storage_set_kind s3-local-garage s3 local-garage
    STORAGE_STATE="s3-local-garage"
}

storage_apply_external() {
    if storage_is_garage_endpoint "$(env_get S3_ENDPOINT)"; then
        env_set S3_ENDPOINT ""
    elif ! env_is_set S3_ENDPOINT && env_is_set GARAGE_ENDPOINT \
        && ! storage_is_garage_endpoint "$(env_get GARAGE_ENDPOINT)"; then
        env_set S3_ENDPOINT "$(env_get_raw GARAGE_ENDPOINT)"
    fi
    _storage_set_kind s3-external s3 external
    STORAGE_STATE="s3-external"
}
