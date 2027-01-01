#!/usr/bin/env bash
# The database logins of the API and the ML service: own ones for each service
# or the login of the database owner. Needs common.sh, files.sh, runtime.sh,
# secret_gen.sh and the variables of setup.sh.
# shellcheck disable=SC2034  # SETUP_ENV and RUNTIME are read by files.sh and common.sh
set -euo pipefail

# set_own_database_logins — writes the addresses with new passwords into the
# draft. An address that is there stays.
set_own_database_logins() {
    local login key password
    for login in API:api MAPWORK:mapwork ML:ml; do
        key="${login%:*}_DATABASE_URL"
        env_is_set "$key" && continue
        password="$(gen_hex_bytes 16)"
        require_secret "$password" "$key"
        env_set "$key" "postgres://skadia_${login#*:}_skadia:$password@postgres:5432/skadia?sslmode=disable"
    done
    env_set "SKADIA_ACCOUNT_MODE" "strict"
}

# change_database_logins own|owner — changes an existing installation. The new
# logins are set up and tried before .env changes, and the login of the owner
# stays valid, so the installation starts at any point where this may end.
change_database_logins() {
    local target="$1"
    local requested key sessions
    local switched=false

    # Compose prefers the shell to the file.
    unset API_DATABASE_URL MAPWORK_DATABASE_URL ML_DATABASE_URL SKADIA_ACCOUNT_MODE
    if [ ! -f .env ]; then
        error "There is no .env. Run ./scripts/setup.sh first."
        exit 1
    fi
    check_private_file .env
    secure_env_install_from_example "$SETUP_DRAFT_DIR/before" "$SETUP_DRAFT_DIR/env"
    SETUP_ENV="$SETUP_DRAFT_DIR/env"
    require_reviewed_compose_file "./scripts/setup.sh --database-logins $target"
    requested="${CLI_RUNTIME:-${SKADIA_CONTAINER_RUNTIME:-$(env_get "SKADIA_CONTAINER_RUNTIME")}}"
    RUNTIME="$(skadia_resolve_runtime "${requested:-auto}" "$(env_get "DOCKER_SOCKET")" || true)"

    if [ "$target" = "owner" ]; then
        for key in API_DATABASE_URL MAPWORK_DATABASE_URL ML_DATABASE_URL; do
            ! env_is_set "$key" || switched=true
        done
        if $switched; then
            for key in API_DATABASE_URL MAPWORK_DATABASE_URL ML_DATABASE_URL; do
                env_set "$key" ""
            done
            env_set "SKADIA_ACCOUNT_MODE" "off"
        fi
        replace_env_file
        if $switched; then
            ok "The services use the login of the database owner again, and SKADIA_ACCOUNT_MODE is off."
        else
            ok "The services use the login of the database owner. SKADIA_ACCOUNT_MODE stays as it is."
        fi
        # Not needed for the way back, so it also works without the database.
        if [ -z "$RUNTIME" ] || ! draft_compose exec -T postgres psql -qX -U skadia -d skadia -c \
            "ALTER ROLE skadia_api_skadia PASSWORD NULL; ALTER ROLE skadia_mapwork_skadia PASSWORD NULL; ALTER ROLE skadia_ml_skadia PASSWORD NULL" </dev/null; then
            warn "The own logins keep their passwords. To remove these, run this command again while the database is running."
        fi
        echo "Start the services now: ./scripts/compose.sh up -d"
        return
    fi

    if [ -z "$RUNTIME" ]; then
        error "$(skadia_runtime_unavailable_message "$requested")"
        exit 1
    fi
    # The check below also finds running services, but only after the build.
    sessions="$(draft_compose exec -T postgres psql -qXAt -U skadia -d skadia -c \
        "SELECT count(*) FROM pg_stat_activity WHERE datname = current_database() AND backend_type = 'client backend' AND pid <> pg_backend_pid() AND usename IN (SELECT public.skadia_server_logins())" </dev/null 2>/dev/null || true)"
    if [[ "$sessions" =~ ^[1-9][0-9]*$ ]]; then
        error "The API, the ML service or another program still works with the database ($sessions connections). Nothing was changed."
        info "Stop the services with: ./scripts/compose.sh stop api ml"
        exit 1
    fi
    set_own_database_logins

    step "Build the current API image"
    draft_compose build api
    step "Check the installation"
    if ! draft_compose run --rm -T api-setup /api setup -check </dev/null; then
        error "Nothing was changed. Solve the points above, then run this command again."
        info "Stop the services with: ./scripts/compose.sh stop api ml"
        exit 1
    fi
    step "Set up and try the new logins"
    if ! draft_compose run --rm -T api-setup </dev/null; then
        error "The new logins do not work yet. The installation still starts with the login of the database owner."
        exit 1
    fi
    replace_env_file
    ok "The API and the ML service have their own database logins."
    echo "Start them: ./scripts/compose.sh up -d --build"
    echo "To go back: ./scripts/setup.sh --database-logins owner"
}
