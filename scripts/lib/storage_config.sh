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
#   STORAGE_IN_USE   where existing files are: STORAGE_STATE, or a guess for an
#                    invalid state.
# Set by storage_apply_garage:
#   STORAGE_RESET    true if it replaced settings that may not belong to Garage
STORAGE_STATE=""
STORAGE_PROBLEM=""
STORAGE_IN_USE=""
STORAGE_RESET=false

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

# storage_location — prints the address and the buckets of S3, to compare them.
storage_location() {
    local key
    for key in S3_ENDPOINT S3_BUCKET{,_EXPORTS,_IMPORTS,_OFFLINE_MAP}; do storage_effective "$key"; done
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
    if [ "$STORAGE_IN_USE" = "s3" ]; then
        STORAGE_IN_USE="s3-external"
        case "$mode:$provider" in
            s3-local-garage:*) STORAGE_IN_USE="s3-local-garage" ;;
            s3-external:*) ;;
            *:local-garage) STORAGE_IN_USE="s3-local-garage" ;;
            *:external) ;;
            *) if storage_is_garage_endpoint "$endpoint"; then STORAGE_IN_USE="s3-local-garage"; fi ;;
        esac
    fi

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
        && { [ "$STORAGE_IN_USE" = "s3-local-garage" ] || storage_is_garage_endpoint "$(env_get GARAGE_ENDPOINT)"; }; then
        env_set S3_ENDPOINT "$(env_get_raw GARAGE_ENDPOINT)"
    fi
    storage_set_missing S3_ENDPOINT S3_REGION S3_FORCE_PATH_STYLE
}

# storage_apply_local — a Garage installation keeps its connection in S3_*, so
# that "migrate-storage -target=local" can still read the stored files.
storage_apply_local() {
    if [ "$STORAGE_IN_USE" = "s3-local-garage" ]; then
        _storage_set_garage_connection
        _storage_copy_garage_credential "$(storage_credential_key ACCESS_KEY)"
        _storage_copy_garage_credential "$(storage_credential_key SECRET_KEY)"
    fi
    _storage_set_kind local local ""
    STORAGE_STATE="local"
}

# storage_has_external — true if .env describes external S3, either as the
# storage in use or by an address left over next to local storage. Files may
# still be there.
storage_has_external() {
    local endpoint
    [ "$STORAGE_STATE" != "s3-local-garage" ] || return 1
    [ "$STORAGE_IN_USE" != "s3-external" ] || return 0
    endpoint="$(storage_effective S3_ENDPOINT)"
    [ -n "$endpoint" ] && ! storage_is_garage_endpoint "$endpoint"
}

# _storage_reset_for_garage — replaces all S3 settings with the defaults of
# Garage, without credentials. Names of buckets and prefixes alone are kept.
_storage_reset_for_garage() {
    local key
    local connection=(S3_ENDPOINT GARAGE_ENDPOINT S3_REGION S3_FORCE_PATH_STYLE
        {S3,GARAGE}_{ACCESS,SECRET}_KEY{,_FILE})
    for key in "${connection[@]}"; do
        if env_is_set "$key"; then STORAGE_RESET=true; fi
    done
    $STORAGE_RESET || return 0
    for key in "${connection[@]}" S3_BUCKET{,_EXPORTS,_IMPORTS,_OFFLINE_MAP,_ACTIVITY,_MEDIA} S3_{EXPORTS,IMPORTS}_PREFIX; do
        if env_is_set "$key"; then env_set "$key" "$(storage_default "$key")"; fi
    done
}

# storage_apply_garage — the credentials follow with storage_apply_garage_credential.
# Settings belong to Garage if it is configured without a contradiction, if its
# address is set or, without any address, if the mode or the provider names it.
# Any others can be the ones of an external provider, and Garage does not get them.
storage_apply_garage() {
    local endpoint
    endpoint="$(storage_effective S3_ENDPOINT)"
    if [ "$STORAGE_STATE" != "s3-local-garage" ] && ! storage_is_garage_endpoint "$endpoint" \
        && { [ -n "$endpoint" ] || [[ "$(env_get SKADIA_STORAGE_MODE):$(env_get SKADIA_S3_PROVIDER)" != *garage* ]]; }; then
        _storage_reset_for_garage
    fi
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

_storage_is_real_credential() {
    case "$1" in
        ""|skadia-dev-key|skadia-dev-secret) return 1 ;;
        *) return 0 ;;
    esac
}

# storage_credential_key ACCESS_KEY|SECRET_KEY — prints the key the credential for
# Garage comes from, or nothing. GARAGE_* wins over GARAGE_*_FILE because Compose
# already passes GARAGE_* on as S3_*. Placeholders of old templates do not count.
storage_credential_key() {
    local key
    for key in "S3_$1_FILE" "S3_$1" "GARAGE_$1" "GARAGE_$1_FILE"; do
        if _storage_is_real_credential "$(env_get "$key")"; then
            printf '%s\n' "$key"
            return 0
        fi
    done
}

# _storage_copy_garage_credential KEY — copies GARAGE_X to S3_X, also the
# reference in GARAGE_X_FILE, never the content of the file.
_storage_copy_garage_credential() {
    case "$1" in
        GARAGE_*) env_set "S3_${1#GARAGE_}" "$(env_get_raw "$1")" ;;
    esac
}

# storage_credential_value KEY — prints the credential KEY holds or refers to.
# An unusable file is an error: a new key in its place would lock the API out.
storage_credential_value() {
    local file
    local value
    if [[ "$1" != *_FILE ]]; then
        env_get "$1"
        return 0
    fi
    file="$(env_get "$1")"
    if [ ! -r "$file" ]; then
        echo "ERROR: $1 points to an unreadable file: $file" >&2
        return 1
    fi
    value="$(_storage_trim "$(< "$file")")"
    if ! _storage_is_real_credential "$value"; then
        echo "ERROR: $1 points to a file that is empty or holds a placeholder: $file" >&2
        echo "Put the credential into this file or correct $1, then run this script again." >&2
        return 1
    fi
    printf '%s\n' "$value"
}

# storage_apply_garage_credential ACCESS_KEY|SECRET_KEY GENERATOR — chooses or
# generates the credential for Garage and stores it where the API reads it. Sets
# STORAGE_CREDENTIAL (empty if GENERATOR printed nothing) and
# STORAGE_CREDENTIAL_SOURCE, a key name or "generated".
storage_apply_garage_credential() {
    STORAGE_CREDENTIAL_SOURCE="$(storage_credential_key "$1")"
    if [ -z "$STORAGE_CREDENTIAL_SOURCE" ]; then
        STORAGE_CREDENTIAL_SOURCE="generated"
        STORAGE_CREDENTIAL="$("$2")"
        [ -n "$STORAGE_CREDENTIAL" ] || return 0
        env_set "S3_$1" "$STORAGE_CREDENTIAL"
        env_set "GARAGE_$1" "$STORAGE_CREDENTIAL"
        return 0
    fi
    STORAGE_CREDENTIAL="$(storage_credential_value "$STORAGE_CREDENTIAL_SOURCE")" || return 1
    _storage_copy_garage_credential "$STORAGE_CREDENTIAL_SOURCE"
    if [ "$STORAGE_CREDENTIAL_SOURCE" = "S3_$1" ] && ! env_is_set "GARAGE_$1_FILE" \
        && ! _storage_is_real_credential "$(env_get "GARAGE_$1")"; then
        env_set "GARAGE_$1" "$(env_get_raw "S3_$1")"
    fi
}
