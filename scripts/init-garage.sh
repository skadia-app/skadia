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
# shellcheck source=scripts/lib/storage_config.sh
source "$PROJECT_ROOT/scripts/lib/storage_config.sh"

secure_env_require_unique_keys .env
secure_env_require_readable_secrets .env

# env_get KEY [READER] — the process environment wins over .env
env_get() {
    local key="$1"
    local reader="${2:-secure_env_get}"
    if [ -n "${!key-}" ]; then
        printf '%s\n' "${!key}"
        return 0
    fi
    "$reader" ".env" "$key"
}

# env_get_raw KEY — prints the text as written, to copy it to another key
env_get_raw() {
    env_get "$1" secure_env_get_raw
}

env_is_set() {
    local key="$1"
    [ -n "$(env_get "$key")" ]
}

env_set() {
    local key="$1"
    local value="$2"
    secure_env_set ".env" "$key" "$value" "true"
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
if [ -n "$s3_endpoint" ] && ! storage_is_garage_endpoint "$s3_endpoint"; then
    echo "ERROR: Garage initialization cannot run with external S3_ENDPOINT=${s3_endpoint}." >&2
    exit 1
fi
if [ -n "$garage_endpoint" ] && ! storage_is_garage_endpoint "$garage_endpoint"; then
    echo "ERROR: Garage initialization cannot run with external GARAGE_ENDPOINT=${garage_endpoint}." >&2
    exit 1
fi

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

storage_apply_garage_credential ACCESS_KEY gen_garage_access_key
S3_ACCESS_KEY="$STORAGE_CREDENTIAL"
if [ "$STORAGE_CREDENTIAL_SOURCE" = "generated" ] && [ -n "$S3_ACCESS_KEY" ]; then
    echo "Generated S3_ACCESS_KEY for local Garage and saved it to .env."
fi
storage_apply_garage_credential SECRET_KEY gen_secret
S3_SECRET_KEY="$STORAGE_CREDENTIAL"
case "$STORAGE_CREDENTIAL_SOURCE" in
    generated|GARAGE_*) [ -z "$S3_SECRET_KEY" ] || echo "Generated S3_SECRET_KEY for local Garage and saved it to .env." ;;
esac
if [ -z "$S3_ACCESS_KEY" ] || [ -z "$S3_SECRET_KEY" ]; then
    echo "ERROR: S3_ACCESS_KEY and S3_SECRET_KEY are required for Garage initialization." >&2
    exit 1
fi

BUCKETS=()
append_bucket "$(storage_effective S3_BUCKET)"
append_bucket "$(storage_effective S3_BUCKET_EXPORTS)"
append_bucket "$(storage_effective S3_BUCKET_IMPORTS)"
append_bucket "$(storage_effective S3_BUCKET_OFFLINE_MAP)"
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
