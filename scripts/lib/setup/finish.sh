#!/usr/bin/env bash
# Steps 16 to 18 of setup.sh: checks the draft, puts the files in place,
# initializes Garage and prints the summary.
# shellcheck disable=SC2034  # variables shared with other parts of setup.sh
set -euo pipefail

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
    # shellcheck disable=SC2154  # set by an earlier step
    if ! $_new_install && [ "$STORAGE" = "s3-external" ] && [ "$_storage_backend_before" = "s3" ] \
        && [ "$(storage_location)" != "$_storage_location_before" ]; then
        echo ""
        echo "  The S3 address or a bucket changed. Files stored so far stay at the old location;"
        echo "  setup and migrate-storage do not copy them."
    fi
    # shellcheck disable=SC2154  # set by an earlier step
    if profile_list_contains "$_existing_profiles" "proxy" && ! profile_list_contains "$(env_get "COMPOSE_PROFILES")" "proxy"; then
        echo ""
        echo "  The bundled proxy is no longer used. Stop a running proxy container so it frees ports 80/443:"
        echo "    ./scripts/compose.sh stop proxy"
    fi
    if $GIT_HOOKS_FAILED; then
        echo ""
        echo "  The git hooks are not active. You only need them to contribute changes to Skadia:"
        echo "  solve the warning in Step 1, then run setup again."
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
