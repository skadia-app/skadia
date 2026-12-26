#!/usr/bin/env bash
# Step 4 of setup.sh: starts the draft of .env and generates missing secrets.
# shellcheck disable=SC2034  # variables shared with other parts of setup.sh
set -euo pipefail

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
# sets and .env does not set to the same value. Compose prefers the shell,
# even if it explicitly sets a variable to an empty string.
encryption_key_outside_env() {
    local key name
    local keys=(ENCRYPTION_KEY)
    if ! env_is_set_or_file ENCRYPTION_KEY; then
        keys+=("${OLDER_ENCRYPTION_KEYS[@]}")
    fi
    for key in "${keys[@]}"; do
        for name in "$key" "${key}_FILE"; do
            if [ -n "${!name+x}" ] && [ "${!name}" != "$(env_get "$name")" ]; then
                printf '%s\n' "$name"
                return 0
            fi
        done
    done
}

# Copy the active key without removing keys needed by an earlier version or backup.
ensure_encryption_key() {
    local from outside
    from="$(older_encryption_key_variable)"
    outside="$(encryption_key_outside_env)"
    if [ -n "$from" ] || [[ "$outside" == *_ENCRYPTION_KEY* ]]; then
        warn "The API no longer uses the older encryption variables. Setup does not convert stored values."
        warn "Before upgrading, convert older encrypted values with a compatible revision such as d80cdfd79c."
        warn "Use all original keys and check System > Encryption there. Keep those keys with your backups."
        warn "Remove the older variables only after verification and once no configuration refers to them."
    fi
    if [ -n "$outside" ]; then
        warn "$outside is set in this shell, but not with the same value in .env. The encryption keys in .env were not changed."
        warn "Check the shell overrides and set the active key as ENCRYPTION_KEY or ENCRYPTION_KEY_FILE before starting the API."
        return 0
    fi
    if env_is_set_or_file ENCRYPTION_KEY; then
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
        warn "$from refers to another variable. The API cannot start until you set ENCRYPTION_KEY or ENCRYPTION_KEY_FILE."
        warn "Enter the key itself as ENCRYPTION_KEY in .env, or the path of its file as ENCRYPTION_KEY_FILE."
        return 0
    fi
    env_set "ENCRYPTION_KEY${from#*ENCRYPTION_KEY}" "$(env_get_raw "$from")"
    ok "ENCRYPTION_KEY${from#*ENCRYPTION_KEY} taken over from $from."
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
