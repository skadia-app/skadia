#!/usr/bin/env bash
set -euo pipefail

# Initialize the local Garage S3 backend.
# Safe to re-run. Use --start on first installs to start Garage before creating
# the layout, buckets, and access key.

START_GARAGE=false
FORCE_LAYOUT=false
for arg in "$@"; do
    case "$arg" in
        --start) START_GARAGE=true ;;
        --force-layout) FORCE_LAYOUT=true ;;
        -h|--help)
            echo "Usage: $0 [--start] [--force-layout]"
            echo "  --start  Run '<runtime> compose --profile s3 up -d garage' before initialization."
            echo "  --force-layout  Re-assign the local Garage node layout even if it already appears in the layout."
            exit 0
            ;;
        *)
            echo "ERROR: unknown argument: $arg" >&2
            exit 1
            ;;
    esac
done

PROJECT_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$PROJECT_ROOT"

# shellcheck source=scripts/lib/secure_env.sh
source "$PROJECT_ROOT/scripts/lib/secure_env.sh"
# shellcheck source=scripts/lib/runtime.sh
source "$PROJECT_ROOT/scripts/lib/runtime.sh"
# shellcheck source=scripts/lib/secret_gen.sh
source "$PROJECT_ROOT/scripts/lib/secret_gen.sh"

secure_env_require_unique_keys .env

env_file_get() {
    local key="$1"
    secure_env_get ".env" "$key"
}

# env_get KEY [READER] — READER is secure_env_get_raw to copy a value to another key
env_get() {
    local key="$1"
    local reader="${2:-secure_env_get}"
    if [ -n "${!key-}" ]; then
        printf '%s\n' "${!key}"
        return 0
    fi
    "$reader" ".env" "$key"
}

env_is_set() {
    local key="$1"
    [ -n "$(env_get "$key")" ]
}

read_secret_path() {
    local key="$1"
    local file="$2"
    if [ ! -r "$file" ]; then
        echo "ERROR: ${key}_FILE points to an unreadable file: $file" >&2
        exit 1
    fi
    sed -n '1p' "$file"
}

env_set() {
    local key="$1"
    local value="$2"
    secure_env_set ".env" "$key" "$value" "true"
}

env_default() {
    local key="$1"
    local fallback="$2"
    local value
    value="$(env_get "$key")"
    if [ -n "$value" ]; then
        printf '%s\n' "$value"
    else
        printf '%s\n' "$fallback"
    fi
}

detect_compose() {
    local requested
    local runtime
    if [ -n "${SKADIA_COMPOSE_CMD:-}" ]; then
        # shellcheck disable=SC2206
        COMPOSE=($SKADIA_COMPOSE_CMD)
        return
    fi
    requested="$(env_get "SKADIA_CONTAINER_RUNTIME")"
    if ! runtime="$(skadia_resolve_runtime "${requested:-auto}" "$(env_get "DOCKER_SOCKET")")"; then
        echo "ERROR: SKADIA_CONTAINER_RUNTIME must be auto, docker, or podman; got '${requested}'." >&2
        exit 1
    fi
    if [ -z "$runtime" ]; then
        echo "ERROR: $(skadia_runtime_unavailable_message "${requested:-auto}")" >&2
        exit 1
    fi
    COMPOSE=("$runtime" compose)
}

compose() {
    # Prevent Git Bash / MSYS2 from rewriting container paths like /garage into Windows paths.
    MSYS_NO_PATHCONV=1 MSYS2_ARG_CONV_EXCL='*' "${COMPOSE[@]}" "$@"
}

# garage ARGS... — runs the Garage CLI inside the running container without a TTY
# so the script also works from non-interactive shells, CI, and Git Bash.
garage() {
    compose exec -T garage /garage "$@"
}

append_bucket() {
    local bucket="$1"
    local existing
    if [ -z "$bucket" ]; then
        return
    fi
    for existing in "${BUCKETS[@]}"; do
        if [ "$existing" = "$bucket" ]; then
            return
        fi
    done
    BUCKETS+=("$bucket")
}

ensure_access_key() {
    local info
    local actual_key_id

    if garage key import --yes -n skadia-dev-key "$S3_ACCESS_KEY" "$S3_SECRET_KEY" 2>/dev/null; then
        return
    fi

    if ! info="$(garage key info "$S3_ACCESS_KEY" 2>/dev/null)"; then
        echo "ERROR: Could not import or find Garage key ${S3_ACCESS_KEY}." >&2
        exit 1
    fi

    actual_key_id="$(printf '%s\n' "$info" | awk -F: '/Key ID:/ {gsub(/^[ \t]+|[ \t]+$/, "", $2); print $2; exit}')"
    if [ "$actual_key_id" != "$S3_ACCESS_KEY" ]; then
        echo "ERROR: Garage key name '${S3_ACCESS_KEY}' resolves to key ID '${actual_key_id}'." >&2
        echo "Set S3_ACCESS_KEY to the real Key ID, or delete/recreate the legacy key deliberately." >&2
        exit 1
    fi

    echo "Key ${S3_ACCESS_KEY} already exists."
}

detect_compose

storage_mode="$(env_get SKADIA_STORAGE_MODE)"
storage_backend="$(env_get STORAGE_BACKEND)"
s3_provider="$(env_get SKADIA_S3_PROVIDER)"
s3_endpoint="$(env_get S3_ENDPOINT)"
garage_endpoint="$(env_get GARAGE_ENDPOINT)"
if [ -z "$storage_mode" ] && [ "$s3_provider" != "local-garage" ]; then
    echo "ERROR: Garage initialization requires SKADIA_STORAGE_MODE=s3-local-garage or SKADIA_S3_PROVIDER=local-garage." >&2
    exit 1
fi
if [ "$storage_backend" = "local" ]; then
    echo "ERROR: Garage initialization requires S3 storage, got STORAGE_BACKEND=local." >&2
    exit 1
fi
if [ "$storage_backend" != "s3" ]; then
    echo "ERROR: Garage initialization requires STORAGE_BACKEND=s3, got ${storage_backend:-unset}." >&2
    exit 1
fi
if [ -n "$storage_mode" ] && [ "$storage_mode" != "s3-local-garage" ]; then
    echo "ERROR: Garage initialization requires SKADIA_STORAGE_MODE=s3-local-garage, got ${storage_mode}." >&2
    exit 1
fi
if [ -n "$s3_provider" ] && [ "$s3_provider" != "local-garage" ]; then
    echo "ERROR: Garage initialization requires SKADIA_S3_PROVIDER=local-garage, got ${s3_provider}." >&2
    exit 1
fi
case "${s3_endpoint%/}" in
    ""|"http://garage:3900"|"https://garage:3900"|"http://localhost:3900"|"http://127.0.0.1:3900") ;;
    *)
        echo "ERROR: Garage initialization cannot run with external S3_ENDPOINT=${s3_endpoint}." >&2
        exit 1
        ;;
esac
case "${garage_endpoint%/}" in
    ""|"http://garage:3900"|"https://garage:3900"|"http://localhost:3900"|"http://127.0.0.1:3900") ;;
    *)
        echo "ERROR: Garage initialization cannot run with external GARAGE_ENDPOINT=${garage_endpoint}." >&2
        exit 1
        ;;
esac

if $START_GARAGE; then
    echo "Starting Garage service..."
    compose --profile s3 up -d garage
fi

echo "Waiting for Garage to be ready..."
for i in $(seq 1 30); do
    if garage status &>/dev/null; then
        echo "Garage is ready."
        break
    fi
    if [ "$i" -eq 30 ]; then
        echo "ERROR: Garage did not become ready in time." >&2
        exit 1
    fi
    sleep 1
done

NODE_ID="$(garage status 2>/dev/null | grep -oE '[a-f0-9]{16}' | head -1)"
if [ -z "$NODE_ID" ]; then
    echo "ERROR: Could not determine Garage node ID." >&2
    exit 1
fi
echo "Node ID: $NODE_ID"

LAYOUT_SHOW="$(garage layout show 2>/dev/null || true)"
if $FORCE_LAYOUT || ! grep -q "$NODE_ID" <<<"$LAYOUT_SHOW"; then
    echo "Assigning layout..."
    garage layout assign -z dc1 -c 1G "$NODE_ID"
    LAYOUT_SHOW="$(garage layout show 2>/dev/null || true)"
else
    echo "Node already appears in Garage layout; leaving layout assignment unchanged."
fi

# Garage only accepts "layout apply" for staged role changes, and the version must
# be exactly current+1. Prefer the version from Garage's own apply hint; fall back
# to current+1. Without staged changes (re-run on an initialized node) skip apply.
if grep -qiE 'staged role changes|layout apply --version' <<<"$LAYOUT_SHOW"; then
    LAYOUT_VERSION="$(grep -oE 'apply --version [0-9]+' <<<"$LAYOUT_SHOW" | awk '{print $3}' | head -1 || true)"
    if [ -z "$LAYOUT_VERSION" ]; then
        _current_layout_version="$(grep -oiE 'layout version:? [0-9]+' <<<"$LAYOUT_SHOW" | grep -oE '[0-9]+$' | head -1 || true)"
        LAYOUT_VERSION=$(( ${_current_layout_version:-0} + 1 ))
    fi
    garage layout apply --version "$LAYOUT_VERSION"
    echo "Layout applied (version $LAYOUT_VERSION)."
else
    echo "No staged Garage layout changes; layout already applied."
fi

_s3_access_inline="$(env_get S3_ACCESS_KEY)"
_s3_access_raw="$(env_get S3_ACCESS_KEY secure_env_get_raw)"
[ "$_s3_access_inline" != "skadia-dev-key" ] || _s3_access_inline=""
_s3_access_file="$(env_get S3_ACCESS_KEY_FILE)"
_garage_access_inline="$(env_get GARAGE_ACCESS_KEY)"
_garage_access_file="$(env_get GARAGE_ACCESS_KEY_FILE)"
if [ -n "$_s3_access_file" ]; then
    S3_ACCESS_KEY="$(read_secret_path S3_ACCESS_KEY "$_s3_access_file")"
    access_source="s3-file"
elif [ -n "$_s3_access_inline" ]; then
    S3_ACCESS_KEY="$_s3_access_inline"
    access_source="s3-inline"
elif [ -n "$_garage_access_file" ]; then
    S3_ACCESS_KEY="$(read_secret_path GARAGE_ACCESS_KEY "$_garage_access_file")"
    access_source="garage-file"
elif [ -n "$_garage_access_inline" ]; then
    S3_ACCESS_KEY="$_garage_access_inline"
    access_source="garage-inline"
else
    S3_ACCESS_KEY=""
    access_source=""
fi
if [ -z "$S3_ACCESS_KEY" ] || [ "$S3_ACCESS_KEY" = "skadia-dev-key" ]; then
    S3_ACCESS_KEY="$(gen_garage_access_key)"
    if [ -n "$S3_ACCESS_KEY" ]; then
        echo "Generated S3_ACCESS_KEY for local Garage and saved it to .env."
        env_set S3_ACCESS_KEY "$S3_ACCESS_KEY"
        env_set GARAGE_ACCESS_KEY "$S3_ACCESS_KEY"
        access_source="generated"
    fi
fi
if [ "$access_source" = "garage-inline" ] && { [ -z "$(env_file_get S3_ACCESS_KEY)" ] || [ "$(env_file_get S3_ACCESS_KEY)" = "skadia-dev-key" ]; }; then
    env_set S3_ACCESS_KEY "$(env_get GARAGE_ACCESS_KEY secure_env_get_raw)"
fi
if [ "$access_source" = "s3-inline" ] && { [ -z "$(env_file_get GARAGE_ACCESS_KEY)" ] || [ "$(env_file_get GARAGE_ACCESS_KEY)" = "skadia-dev-key" ]; }; then
    env_set GARAGE_ACCESS_KEY "$_s3_access_raw"
fi

_s3_secret_inline="$(env_get S3_SECRET_KEY)"
_s3_secret_file="$(env_get S3_SECRET_KEY_FILE)"
_garage_secret_inline="$(env_get GARAGE_SECRET_KEY)"
_garage_secret_file="$(env_get GARAGE_SECRET_KEY_FILE)"
if [ -n "$_s3_secret_file" ]; then
    S3_SECRET_KEY="$(read_secret_path S3_SECRET_KEY "$_s3_secret_file")"
    secret_source="s3-file"
elif [ -n "$_s3_secret_inline" ]; then
    S3_SECRET_KEY="$_s3_secret_inline"
    secret_source="s3-inline"
else
    S3_SECRET_KEY=""
    secret_source=""
fi
if [ -z "$S3_SECRET_KEY" ] || [ "$S3_SECRET_KEY" = "skadia-dev-secret" ]; then
    if [ -n "$_garage_secret_file" ]; then
        garage_secret="$(read_secret_path GARAGE_SECRET_KEY "$_garage_secret_file")"
        garage_secret_source="garage-file"
    else
        garage_secret="$_garage_secret_inline"
        garage_secret_source="garage-inline"
    fi
    if [ -n "$garage_secret" ] && [ "$garage_secret" != "skadia-dev-secret" ]; then
        S3_SECRET_KEY="$garage_secret"
        secret_source="$garage_secret_source"
    else
        S3_SECRET_KEY="$(gen_secret)"
        secret_source="generated"
    fi
    if [ -n "$S3_SECRET_KEY" ]; then
        if [ "$secret_source" = "garage-inline" ]; then
            env_set S3_SECRET_KEY "$(env_get GARAGE_SECRET_KEY secure_env_get_raw)"
        elif [ "$secret_source" = "generated" ]; then
            env_set S3_SECRET_KEY "$S3_SECRET_KEY"
        fi
        if [ "$secret_source" = "generated" ] || [ "$secret_source" = "s3-inline" ]; then
            env_set GARAGE_SECRET_KEY "$S3_SECRET_KEY"
        fi
        echo "Generated S3_SECRET_KEY for local Garage and saved it to .env."
    fi
fi
if [ -z "$S3_ACCESS_KEY" ] || [ -z "$S3_SECRET_KEY" ]; then
    echo "ERROR: S3_ACCESS_KEY and S3_SECRET_KEY are required for Garage initialization." >&2
    exit 1
fi

BUCKETS=()
append_bucket "$(env_default S3_BUCKET skadia-originals)"
append_bucket "$(env_default S3_BUCKET_EXPORTS skadia-exports)"
append_bucket "$(env_default S3_BUCKET_IMPORTS skadia-imports)"
append_bucket "$(env_default S3_BUCKET_OFFLINE_MAP skadia-offline-map)"
append_bucket "$(env_get S3_BUCKET_ACTIVITY)"
append_bucket "$(env_get S3_BUCKET_MEDIA)"

for bucket in "${BUCKETS[@]}"; do
    echo "Creating bucket ${bucket}..."
    garage bucket create "$bucket" 2>/dev/null || echo "Bucket ${bucket} already exists."
done

echo "Importing API key..."
ensure_access_key

echo "Granting access..."
for bucket in "${BUCKETS[@]}"; do
    garage bucket allow "$bucket" --read --write --key "$S3_ACCESS_KEY"
done

echo ""
echo "Garage initialization complete."
echo "Key info:"
garage key info "$S3_ACCESS_KEY"
