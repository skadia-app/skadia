#!/usr/bin/env bash
# Step 10 of setup.sh: where uploaded files are stored. The rules for the
# settings are in scripts/lib/storage_config.sh.
# shellcheck disable=SC2034  # variables shared with other parts of setup.sh
set -euo pipefail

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
        # shellcheck disable=SC2154  # set by an earlier step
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
