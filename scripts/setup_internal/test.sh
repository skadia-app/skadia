#!/usr/bin/env bash
set -euo pipefail

ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"

fail() {
    echo "FAIL: $*" >&2
    exit 1
}

assert_env() {
    local file="$1"
    local key="$2"
    local want="$3"
    local got
    got="$(grep "^${key}=" "$file" 2>/dev/null | head -1 | cut -d= -f2- || true)"
    [ "$got" = "$want" ] || fail "${key}=${got}, want ${want}"
}

assert_env_matches() {
    local file="$1"
    local key="$2"
    local pattern="$3"
    local got
    got="$(grep "^${key}=" "$file" 2>/dev/null | head -1 | cut -d= -f2- || true)"
    [[ "$got" =~ $pattern ]] || fail "${key}=${got}, want pattern ${pattern}"
}

assert_no_env_key() {
    local file="$1"
    local key="$2"
    if grep -q "^${key}=" "$file" 2>/dev/null; then
        fail "${key} unexpectedly set in ${file}"
    fi
}

assert_file_mode() {
    local file="$1"
    local want="$2"
    local got
    got="$(stat -c '%a' "$file")"
    [ "$got" = "$want" ] || fail "${file} mode ${got}, want ${want}"
}

assert_contains() {
    local needle="$1"
    local file="$2"
    grep -Fq -- "$needle" "$file" || fail "missing text: ${needle}"
}

assert_not_contains() {
    local needle="$1"
    local file="$2"
    if grep -Fq -- "$needle" "$file"; then
        fail "unexpected text: ${needle}"
    fi
}

assert_command_log_contains() {
    local needle="$1"
    local file="$2"
    grep -Fq -- "$needle" "$file" || fail "missing command log text: ${needle}"
}

assert_command_log_not_contains() {
    local needle="$1"
    local file="$2"
    if grep -Fq -- "$needle" "$file"; then
        fail "unexpected command log text: ${needle}"
    fi
}

# setup_part_names — the files of scripts/lib/setup/ in the order setup.sh reads them.
setup_part_names() {
    sed -n 's|^source "$PROJECT_ROOT/scripts/lib/setup/\([a-z0-9_]*\.sh\)"$|\1|p' "$ROOT/scripts/setup.sh"
    sed -n '/^SETUP_STEPS=($/,/^)$/s|^    \([a-z0-9_]*\)$|\1.sh|p' "$ROOT/scripts/setup.sh"
}

# setup_text — writes setup.sh and its parts to one file, in the order in which
# they run, and sets SETUP_TEXT to its path. For tests that look at the text of
# setup; it fails if a part would be missing from that text.
setup_text() {
    local name names parts
    names="$(setup_part_names)"
    parts="$(cd "$ROOT/scripts/lib/setup" && printf '%s\n' *)"
    [ "$(LC_ALL=C sort <<<"$names")" = "$(LC_ALL=C sort <<<"$parts")" ] || fail "setup.sh does not read each file of scripts/lib/setup once: ${names//$'\n'/ }"
    SETUP_TEXT="$(mktemp)"
    cat "$ROOT/scripts/setup.sh" > "$SETUP_TEXT"
    for name in $names; do
        cat "$ROOT/scripts/lib/setup/$name" >> "$SETUP_TEXT"
    done
}

new_fixture() {
    local tmp
    tmp="$(mktemp -d)"
    mkdir -p "$tmp/scripts/lib/setup" "$tmp/bin"
    cp "$ROOT/scripts/setup.sh" "$tmp/scripts/setup.sh"
    cp "$ROOT/scripts/lib/setup/"*.sh "$tmp/scripts/lib/setup/"
    sed -i 's|nodes=/dev/dri drm=/sys/class/drm|nodes=./dev/dri drm=./sys/class/drm|; s/-c "$node"/-f "$node"/' "$tmp/scripts/lib/setup/graphics.sh"
    cp "$ROOT/scripts/lib/secure_temp.sh" "$tmp/scripts/lib/secure_temp.sh"
    cp "$ROOT/scripts/lib/secure_env.sh" "$tmp/scripts/lib/secure_env.sh"
    cp "$ROOT/scripts/lib/runtime.sh" "$tmp/scripts/lib/runtime.sh"
    cp "$ROOT/scripts/lib/secret_gen.sh" "$tmp/scripts/lib/secret_gen.sh"
    cp "$ROOT/scripts/lib/storage_config.sh" "$tmp/scripts/lib/storage_config.sh"
    cp "$ROOT/scripts/lib/prompts.sh" "$tmp/scripts/lib/prompts.sh"
    cp "$ROOT/.env.example" "$tmp/.env.example"
    chmod +x "$tmp/scripts/setup.sh" "$tmp/scripts/lib/"*.sh

    cat > "$tmp/bin/podman" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf 'COMPOSE_PROJECT_NAME=%s SKADIA_DATA_ROOT=%s COMPOSE_FILE=%s\n' "${COMPOSE_PROJECT_NAME:-}" "${SKADIA_DATA_ROOT:-}" "${COMPOSE_FILE:-}" >> "${SKADIA_TEST_COMMAND_LOG:-/dev/null}"
printf '%q ' "$@" >> "${SKADIA_TEST_COMMAND_LOG:-/dev/null}"
printf '\n' >> "${SKADIA_TEST_COMMAND_LOG:-/dev/null}"
case "$*" in
    "compose version"*)
        echo "2.30.0"
        ;;
    "unshare true"*)
        exit 0
        ;;
    "unshare chown"*)
        exit 0
        ;;
    *)
        exit 0
        ;;
esac
SH
    chmod +x "$tmp/bin/podman"

    cat > "$tmp/bin/docker" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf 'COMPOSE_PROJECT_NAME=%s SKADIA_DATA_ROOT=%s COMPOSE_FILE=%s\n' "${COMPOSE_PROJECT_NAME:-}" "${SKADIA_DATA_ROOT:-}" "${COMPOSE_FILE:-}" >> "${SKADIA_TEST_COMMAND_LOG:-/dev/null}"
printf '%q ' "$@" >> "${SKADIA_TEST_COMMAND_LOG:-/dev/null}"
printf '\n' >> "${SKADIA_TEST_COMMAND_LOG:-/dev/null}"
case "$*" in
    "compose version"*)
        exit 1
        ;;
    *)
        exit 1
        ;;
esac
SH
    chmod +x "$tmp/bin/docker"

    cat > "$tmp/bin/stat" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [ "$1" = "-f" ]; then
    echo "ext2/ext3"
else
    /usr/bin/stat "$@"
fi
SH
    chmod +x "$tmp/bin/stat"

    # The result of the tests must not depend on the user who runs them.
    printf '#!/bin/sh\nexit 0\n' > "$tmp/bin/chown"
    chmod +x "$tmp/bin/chown"

    cat > "$tmp/bin/ss" <<'SH'
#!/usr/bin/env bash
exit 1
SH
    chmod +x "$tmp/bin/ss"
    cp "$tmp/bin/ss" "$tmp/bin/netstat"

    printf '%s\n' "$tmp"
}

seed_fixture_brouter_profiles() {
    local tmp="$1"
    mkdir -p "$tmp/config/brouter/profiles"
    cp "$ROOT/config/brouter/install-profiles.sh" "$tmp/config/brouter/install-profiles.sh"
    printf '%s\n' 'fixture official BRouter profile' > "$tmp/config/brouter/profiles/hiking-mountain.brf"
}

install_fake_smoke_runtime() {
    local tmp="$1"
    cat > "$tmp/bin/podman" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf 'COMPOSE_PROJECT_NAME=%s SKADIA_DATA_ROOT=%s COMPOSE_FILE=%s\n' "${COMPOSE_PROJECT_NAME:-}" "${SKADIA_DATA_ROOT:-}" "${COMPOSE_FILE:-}" >> "${SKADIA_TEST_COMMAND_LOG:-/dev/null}"
printf 'LIBRARY_HOST_PATH=%s SHADOW_FS_HOST_PATH=%s HOTFOLDER_HOST_PATH=%s IMPORT_DATA_HOST_PATH=%s OSM_HOST_PATH=%s ROUTING_HOST_PATH=%s DEM_HOST_PATH=%s TILES_HOST_PATH=%s EXPORTS_HOST_PATH=%s IMPORTS_HOST_PATH=%s ML_HOST_PATH=%s\n' "${LIBRARY_HOST_PATH:-}" "${SHADOW_FS_HOST_PATH:-}" "${HOTFOLDER_HOST_PATH:-}" "${IMPORT_DATA_HOST_PATH:-}" "${OSM_HOST_PATH:-}" "${ROUTING_HOST_PATH:-}" "${DEM_HOST_PATH:-}" "${TILES_HOST_PATH:-}" "${EXPORTS_HOST_PATH:-}" "${IMPORTS_HOST_PATH:-}" "${ML_HOST_PATH:-}" >> "${SKADIA_TEST_COMMAND_LOG:-/dev/null}"
printf 'SKADIA_STORAGE_MODE=%s STORAGE_BACKEND=%s S3_ENDPOINT=%s S3_BUCKET=%s AWS_ACCESS_KEY_ID=%s GARAGE_ADMIN_TOKEN=%s COMPOSE_PROFILES=%s\n' "${SKADIA_STORAGE_MODE:-}" "${STORAGE_BACKEND:-}" "${S3_ENDPOINT:-}" "${S3_BUCKET:-}" "${AWS_ACCESS_KEY_ID:-}" "${GARAGE_ADMIN_TOKEN:-}" "${COMPOSE_PROFILES:-}" >> "${SKADIA_TEST_COMMAND_LOG:-/dev/null}"
printf '%q ' "$@" >> "${SKADIA_TEST_COMMAND_LOG:-/dev/null}"
printf '\n' >> "${SKADIA_TEST_COMMAND_LOG:-/dev/null}"
case "$*" in
    "compose version"*)
        echo "2.30.0"
        ;;
    "compose up "*|"compose down "*)
        exit 0
        ;;
    "compose port api 8080"*)
        echo "127.0.0.1:18080"
        ;;
    "ps "*)
        exit 0
        ;;
    *)
        exit 0
        ;;
esac
SH
    chmod +x "$tmp/bin/podman"

    cat > "$tmp/bin/curl" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%s\n' "$*" >> "${SKADIA_TEST_CURL_LOG:-/dev/null}"
# Authenticated routes answer 401 without credentials; the smoke check asserts it.
case "$*" in
    *"%{http_code}"*/api/v1/capabilities*)
        printf '401'
        ;;
esac
exit 0
SH
    chmod +x "$tmp/bin/curl"
}

run_setup() {
    local tmp="$1"
    run_setup_args "$tmp" --quiet
}

run_setup_args() {
    local tmp="$1"
    shift
    if [ -f "$tmp/.env" ] && [ "${SKADIA_TEST_KEEP_ENV_MODE:-false}" != "true" ]; then
        chmod 0600 "$tmp/.env"
    fi
    SKADIA_TEST_COMMAND_LOG="$tmp/commands.log" PATH="$tmp/bin:$PATH" "$tmp/scripts/setup.sh" "$@" > "$tmp/out" 2>&1
}

run_setup_interactive_input() {
    local tmp="$1"
    local input="$2"
    shift 2
    if [ -f "$tmp/.env" ] && [ "${SKADIA_TEST_KEEP_ENV_MODE:-false}" != "true" ]; then
        chmod 0600 "$tmp/.env"
    fi
    printf '%s' "$input" | SKADIA_TEST_COMMAND_LOG="$tmp/commands.log" PATH="$tmp/bin:$PATH" "$tmp/scripts/setup.sh" "$@" > "$tmp/out" 2>&1
}

run_smoke_args() {
    local tmp="$1"
    shift
    SKADIA_TEST_COMMAND_LOG="$tmp/commands.log" \
        SKADIA_TEST_CURL_LOG="$tmp/curl.log" \
        SKADIA_ALLOW_WORKTREE_SMOKE=true \
        PATH="$tmp/bin:$PATH" \
        "$ROOT/scripts/deployment_smoke.sh" "$@" > "$tmp/out" 2>&1
}

enable_fake_docker() {
    local tmp="$1"
    cat > "$tmp/bin/docker" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '%q ' "$@" >> "${SKADIA_TEST_COMMAND_LOG:-/dev/null}"
printf '\n' >> "${SKADIA_TEST_COMMAND_LOG:-/dev/null}"
case "$*" in
    "compose version"*)
        echo "Docker Compose version v2.30.0"
        ;;
    *)
        exit 0
        ;;
esac
SH
    chmod +x "$tmp/bin/docker"
}

test_kubernetes_target_exits_before_compose_state_mutation() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN

    if run_setup_args "$tmp" --quiet --target kubernetes; then
        fail "kubernetes target setup succeeded"
    fi

    assert_contains "Kubernetes" "$tmp/out"
    [ ! -f "$tmp/.env" ] || fail "kubernetes target wrote .env"
    [ ! -d "$tmp/data" ] || fail "kubernetes target created data directory"
    [ ! -s "$tmp/commands.log" ] || fail "kubernetes target probed container runtime"
}

test_env_file_is_created_private() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN

    run_setup "$tmp"

    assert_file_mode "$tmp/.env" "600"
}

test_secure_temp_helper_contract_exists() {
    [ -x "$ROOT/scripts/lib/secure_temp.sh" ] || fail "scripts/lib/secure_temp.sh missing or not executable"
    assert_contains 'mktemp' "$ROOT/scripts/lib/secure_temp.sh"
    assert_not_contains 'mktemp -d)' "$ROOT/scripts/lib/secure_temp.sh"
    assert_contains 'TMPDIR' "$ROOT/scripts/lib/secure_temp.sh"
    assert_contains '0700' "$ROOT/scripts/lib/secure_temp.sh"
}

test_secure_env_writer_uses_target_directory_tempfiles() {
    local tmp
    tmp="$(mktemp -d)"
    trap 'rm -rf "$tmp"' RETURN
    mkdir -p "$tmp/envdir"
    (
        # shellcheck source=scripts/lib/secure_env.sh
        source "$ROOT/scripts/lib/secure_env.sh"
        secure_env_install_from_example /dev/null "$tmp/envdir/.env"
        secure_env_set "$tmp/envdir/.env" "JWT_SECRET" "secret-value" true
    )

    assert_file_mode "$tmp/envdir/.env" "600"
    assert_env "$tmp/envdir/.env" "JWT_SECRET" "secret-value"
    if [ -n "$(find "$tmp/envdir" -maxdepth 1 -name '.env.tmp.*')" ]; then
        fail "secure_env left target-directory temp files behind"
    fi
    assert_contains 'secure_env_tmp_dir_for_file "$file"' "$ROOT/scripts/lib/secure_env.sh"
    assert_contains 'secure_env_tmp_dir_for_file "$target"' "$ROOT/scripts/lib/secure_env.sh"
    assert_not_contains "ENV_SET_VALUE" "$ROOT/scripts/lib/secure_env.sh"
}

test_quiet_mode_rejects_insecure_existing_env() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_PROFILE=core
ENV
    chmod 0644 "$tmp/.env"

    if SKADIA_TEST_KEEP_ENV_MODE=true run_setup "$tmp"; then
        fail "setup accepted an insecure existing .env in quiet mode"
    fi
    assert_contains "expected 600" "$tmp/out"
}

test_env_writers_use_shared_secret_safe_helper() {
    setup_text
    assert_not_contains 'tmp="$(mktemp .env.XXXXXX)"' "$SETUP_TEXT"
    assert_not_contains 'tmp="$(mktemp .env.XXXXXX)"' "$ROOT/scripts/init-garage.sh"
    assert_contains "secure_env" "$ROOT/scripts/setup.sh"
    assert_contains "secure_env" "$ROOT/scripts/init-garage.sh"
}

test_compose_local_is_not_vite_dev() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN

    run_setup "$tmp"

    assert_env "$tmp/.env" "SKADIA_DEPLOYMENT_MODE" "compose-local"
    assert_env "$tmp/.env" "DOMAIN" "localhost"
    assert_env "$tmp/.env" "APP_URL" "http://localhost:8080"
    assert_env "$tmp/.env" "FRONTEND_URL" "http://localhost:8080"
    assert_env "$tmp/.env" "SKADIA_APP_PORT" "8080"
    assert_no_env_key "$tmp/.env" "TRAEFIK_HTTP_PORT"
    assert_no_env_key "$tmp/.env" "TRAEFIK_HTTPS_PORT"
    assert_env "$tmp/.env" "DEV_AUTH" "false"
    assert_env "$tmp/.env" "TRAEFIK_TLS_ENABLED" "false"
    assert_env "$tmp/.env" "TRAEFIK_CERTRESOLVER" ""
    assert_env "$tmp/.env" "SKADIA_DEPLOYMENT_PROFILE" "full"
    assert_env "$tmp/.env" "COMPOSE_FILE" "docker-compose.yml"
    assert_env_matches "$tmp/.env" "READONLY_PASSWORD" '^[0-9a-f]{32}$'
    assert_env_matches "$tmp/.env" "TILES_DB_PASSWORD" '^[0-9a-f]{32}$'
    assert_not_contains "localhost:5173" "$tmp/.env"
    assert_contains "Ports 8080 are free." "$tmp/out"
    assert_not_contains "Ports 80, 443, 8080 are free." "$tmp/out"
    assert_contains "Start services:  ./scripts/compose.sh up -d --build --remove-orphans" "$tmp/out"
}

test_compose_seeds_brouter_profiles_without_setup_wizard() {
    assert_contains "brouter-profile-init:" "$ROOT/docker-compose.yml"
    assert_contains "./config/brouter:/config/brouter" "$ROOT/docker-compose.yml"
    assert_contains '["/bin/sh", "/config/brouter/install-profiles.sh"]' "$ROOT/docker-compose.yml"
    assert_contains "condition: service_completed_successfully" "$ROOT/docker-compose.yml"
}

# Prints a directory with shipped files of lookup version 11 in src/.
new_brouter_profiles_fixture() {
    local tmp
    tmp="$(mktemp -d)"
    mkdir -p "$tmp/src" "$tmp/dest" "$tmp/segments"
    printf '%s\n' '---lookupversion:11' '---minorversion:3' > "$tmp/src/lookups.dat"
    printf '%s\n' 'shipped trekking' > "$tmp/src/trekking.brf"
    printf '%s\n' 'shipped mtb' > "$tmp/src/mtb.brf"
    printf '%s\n' "$tmp"
}

install_brouter_profiles() {
    sh "$ROOT/config/brouter/install-profiles.sh" "$1/src" "$1/dest" "$1/segments"
}

test_brouter_profiles_fresh_install_keeps_no_rollback_copy() {
    local tmp
    tmp="$(new_brouter_profiles_fixture)"

    install_brouter_profiles "$tmp" > "$tmp/out"

    diff -r "$tmp/src" "$tmp/dest" || fail "a fresh install differs from the shipped files"
    [ ! -s "$tmp/out" ] || fail "a fresh install reported: $(cat "$tmp/out")"
}

test_brouter_profiles_update_replaces_lookups_and_keeps_profiles() {
    local tmp
    tmp="$(new_brouter_profiles_fixture)"
    printf '%s\n' '---lookupversion:10' '---minorversion:14' 'local change' > "$tmp/dest/lookups.dat"
    cp "$tmp/dest/lookups.dat" "$tmp/lookups.old"
    printf '%s\n' 'customized trekking' > "$tmp/dest/trekking.brf"
    printf '%s\n' 'own profile' > "$tmp/dest/own.brf"

    install_brouter_profiles "$tmp" > "$tmp/out"

    cmp "$tmp/src/lookups.dat" "$tmp/dest/lookups.dat" || fail "lookups.dat was not replaced"
    cmp "$tmp/lookups.old" "$tmp/dest/lookups.dat.rollback-10" || fail "the replaced lookups.dat was not kept"
    assert_contains "customized trekking" "$tmp/dest/trekking.brf"
    assert_contains "own profile" "$tmp/dest/own.brf"
    assert_contains "shipped mtb" "$tmp/dest/mtb.brf"
    assert_contains "lookups.dat.rollback-10" "$tmp/out"
}

test_brouter_profiles_second_run_changes_nothing() {
    local tmp
    tmp="$(new_brouter_profiles_fixture)"
    printf '%s\n' '---lookupversion:10' > "$tmp/dest/lookups.dat"
    install_brouter_profiles "$tmp" > /dev/null
    (cd "$tmp/dest" && stat -c '%n %i %Y' lookups.dat* ./*.brf) > "$tmp/before"

    install_brouter_profiles "$tmp" > "$tmp/out"

    (cd "$tmp/dest" && stat -c '%n %i %Y' lookups.dat* ./*.brf) > "$tmp/after"
    diff "$tmp/before" "$tmp/after" || fail "the second run changed files"
    [ ! -s "$tmp/out" ] || fail "the second run reported: $(cat "$tmp/out")"
}

test_brouter_profiles_are_readable_for_the_unprivileged_router() {
    local tmp
    tmp="$(new_brouter_profiles_fixture)"
    printf '%s\n' 'own profile' > "$tmp/dest/own.brf"
    printf '%s\n' 'segment' > "$tmp/segments/E0_N0.rd5"
    chmod 0600 "$tmp/dest/own.brf" "$tmp/segments/E0_N0.rd5" "$tmp/src/lookups.dat"
    chmod 0700 "$tmp/dest" "$tmp/segments"

    install_brouter_profiles "$tmp"

    assert_file_mode "$tmp/dest" 755
    assert_file_mode "$tmp/segments" 755
    assert_file_mode "$tmp/dest/own.brf" 644
    assert_file_mode "$tmp/dest/lookups.dat" 644
    assert_file_mode "$tmp/segments/E0_N0.rd5" 644
}

test_brouter_image_is_the_same_for_router_init_and_builder() {
    local count
    count="$(grep -hoE 'ghcr\.io/abrensch/brouter:[^[:space:]]+' "$ROOT/docker-compose.yml" "$ROOT/services/api/Dockerfile" | sort -u | wc -l)"
    [ "$count" -eq 1 ] || fail "$count different BRouter images"
}

test_fresh_env_example_interactive_setup_prompts_for_install_decisions() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cp "$tmp/.env.example" "$tmp/.env"
    chmod 0600 "$tmp/.env"

    # Answers: mode, DB storage type, deployment profile, ML (y), local LLM (n),
    # storage backend, SMTP, admin account.
    run_setup_interactive_input "$tmp" $'\n\n\ny\nn\n\n\n\n'

    assert_contains "Deployment mode:" "$tmp/out"
    assert_contains "Deployment profile:" "$tmp/out"
    assert_contains "Optional services for the Full profile:" "$tmp/out"
    assert_contains "What storage backend do you want to use" "$tmp/out"
    assert_env "$tmp/.env" "COMPOSE_PROFILES" "full-local-data,ml"
    assert_not_contains "Deployment mode (compose-local) — already configured, skipping." "$tmp/out"
    assert_not_contains "Deployment profile (full) — already configured, skipping." "$tmp/out"
    assert_not_contains "Storage (local / backend local) — already configured, skipping." "$tmp/out"
    assert_not_contains "Compose profiles (full-local-data) — already configured, skipping." "$tmp/out"
}

test_development_mode_uses_vite_urls_without_enabling_dev_auth() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_MODE=development
ENV

    run_setup "$tmp"

    assert_env "$tmp/.env" "DOMAIN" "localhost"
    assert_env "$tmp/.env" "APP_URL" "http://localhost:5173"
    assert_env "$tmp/.env" "FRONTEND_URL" "http://localhost:5173"
    assert_env "$tmp/.env" "SKADIA_APP_PORT" "8080"
    assert_no_env_key "$tmp/.env" "TRAEFIK_HTTP_PORT"
    assert_no_env_key "$tmp/.env" "TRAEFIK_HTTPS_PORT"
    assert_env "$tmp/.env" "DEV_AUTH" "false"
    assert_env "$tmp/.env" "TRAEFIK_TLS_ENABLED" "false"
    assert_env "$tmp/.env" "TRAEFIK_CERTRESOLVER" ""
    assert_env "$tmp/.env" "SKADIA_DEPLOYMENT_PROFILE" "full"
    assert_env "$tmp/.env" "COMPOSE_FILE" "docker-compose.yml"
    assert_contains "Ports 5173, 8080 are free." "$tmp/out"
}

test_core_profile_writes_core_compose_file_and_summary() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_PROFILE=core
ENV

    run_setup "$tmp"

    assert_env "$tmp/.env" "SKADIA_DEPLOYMENT_PROFILE" "core"
    assert_env "$tmp/.env" "COMPOSE_FILE" "docker-compose.yml"
    assert_no_env_key "$tmp/.env" "COMPOSE_PROFILES"
    assert_env "$tmp/.env" "OSM_DATA_DIR" "/data/disabled/osm"
    assert_env "$tmp/.env" "DEM_DATA_DIR" "/data/disabled/dem"
    assert_env "$tmp/.env" "ROUTING_GRAPH_PATH" "/data/disabled/routing/graph.bin"
    assert_env "$tmp/.env" "TILES_DIR" "/data/disabled/tiles"
    assert_env "$tmp/.env" "OFFLINE_MAP_DIR" "/data/disabled/offline-map"
    assert_env "$tmp/.env" "OFFLINE_MAP_HOST_PATH" "./data/disabled/offline-map"
    assert_env "$tmp/.env" "BADROUTER_PROFILE_DIR" "/data/disabled/badrouter"
    assert_contains "Core includes: uploads/imports, media, GDPR, BRouter/RD5, heuristic lifts, AI agent" "$tmp/out"
    assert_contains "Core excludes: local OSM import, BadRouter, DEM, Coverage, offline maps, ML pipelines" "$tmp/out"
}

test_existing_deployment_profile_is_not_overwritten() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_PROFILE=core
COMPOSE_FILE=docker-compose.yml:docker-compose.core.yml
ENV

    run_setup "$tmp"

    assert_env "$tmp/.env" "SKADIA_DEPLOYMENT_PROFILE" "core"
    assert_env "$tmp/.env" "COMPOSE_FILE" "docker-compose.yml"
    assert_no_env_key "$tmp/.env" "COMPOSE_PROFILES"
}

test_core_profile_does_not_create_full_or_garage_dirs() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_PROFILE=core
ENV

    run_setup "$tmp"

    [ -d "$tmp/data/postgres" ] || fail "core did not create postgres dir"
    [ -d "$tmp/data/nats" ] || fail "core did not create nats dir"
    [ -d "$tmp/data/library" ] || fail "core did not create library dir"
    [ -d "$tmp/data/brouter/segments" ] || fail "core did not create brouter segments dir"
    [ -d "$tmp/data/disabled/osm" ] || fail "core did not create disabled osm placeholder"
    [ -d "$tmp/data/disabled/offline-map" ] || fail "core did not create disabled offline-map placeholder"
    [ ! -d "$tmp/data/offline-map" ] || fail "core created full offline-map dir"
    [ ! -d "$tmp/data/garage/meta" ] || fail "core created local Garage meta dir"
    [ ! -d "$tmp/data/garage/data" ] || fail "core created local Garage data dir"
    [ ! -d "$tmp/data/osm" ] || fail "core created full OSM dir"
    [ ! -d "$tmp/data/dem" ] || fail "core created full DEM dir"
    [ ! -d "$tmp/data/tiles" ] || fail "core created full tiles dir"
    [ ! -d "$tmp/data/ml" ] || fail "core created ML dir"
    [ ! -d "$tmp/data/ollama" ] || fail "core created local model dir"
}

test_full_local_garage_creates_garage_dirs() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_PROFILE=full
SKADIA_STORAGE_MODE=s3-local-garage
STORAGE_BACKEND=s3
S3_ENDPOINT=http://garage:3900
ENV

    run_setup "$tmp"

    [ -d "$tmp/data/garage/meta" ] || fail "full local Garage did not create garage meta dir"
    [ -d "$tmp/data/garage/data" ] || fail "full local Garage did not create garage data dir"
    [ -d "$tmp/data/osm" ] || fail "full did not create OSM dir"
    [ -d "$tmp/data/dem" ] || fail "full did not create DEM dir"
    [ -d "$tmp/data/offline-map" ] || fail "full did not create offline-map dir"
    [ "$(stat -c '%a' "$tmp/data/offline-map")" = "755" ] || fail "data/offline-map mode is not 755"
    assert_env "$tmp/.env" "OFFLINE_MAP_DIR" ""
    assert_env "$tmp/.env" "OFFLINE_MAP_HOST_PATH" ""
}

test_custom_data_root_does_not_create_project_data_root() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DATA_ROOT=./custom-data
ENV
    seed_fixture_brouter_profiles "$tmp"
    printf '%s\n' '---lookupversion:11' > "$tmp/config/brouter/profiles/lookups.dat"
    mkdir -p "$tmp/custom-data/brouter/profiles"
    printf '%s\n' '---lookupversion:10' > "$tmp/custom-data/brouter/profiles/lookups.dat"

    run_setup "$tmp"

    assert_contains '---lookupversion:10' "$tmp/custom-data/brouter/profiles/lookups.dat"
    [ -d "$tmp/custom-data/postgres" ] || fail "custom data root did not receive postgres dir"
    [ -f "$tmp/custom-data/brouter/profiles/hiking-mountain.brf" ] || fail "custom data root did not receive shipped BRouter profiles"
    [ ! -d "$tmp/data/postgres" ] || fail "project data root was created despite custom SKADIA_DATA_ROOT"
}

test_empty_data_root_is_rejected() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DATA_ROOT=
ENV

    if run_setup "$tmp"; then
        fail "setup accepted an explicit empty SKADIA_DATA_ROOT"
    fi
    assert_contains "SKADIA_DATA_ROOT must not be empty" "$tmp/out"
}

test_repo_root_data_root_is_rejected() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DATA_ROOT=.
ENV

    if run_setup "$tmp"; then
        fail "setup accepted the project root as SKADIA_DATA_ROOT"
    fi
    assert_contains "must not point at the repository root" "$tmp/out"
}

test_parent_traversal_data_root_is_rejected() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DATA_ROOT=../skadia-data
ENV

    if run_setup "$tmp"; then
        fail "setup accepted parent traversal in SKADIA_DATA_ROOT"
    fi
    assert_contains "must not contain parent-directory traversal" "$tmp/out"
}

test_data_root_symlink_to_repo_root_is_rejected() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    ln -s "$tmp" "$tmp/rootlink"
    cat > "$tmp/.env" <<'ENV'
SKADIA_DATA_ROOT=./rootlink
ENV

    if run_setup "$tmp"; then
        fail "setup accepted a SKADIA_DATA_ROOT symlink to the repository root"
    fi
    assert_contains "must not point at the repository root" "$tmp/out"
}

test_explicit_docker_runtime_is_first_class() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    enable_fake_docker "$tmp"
    cat > "$tmp/.env" <<'ENV'
SKADIA_CONTAINER_RUNTIME=docker
ENV

    run_setup "$tmp"

    assert_env "$tmp/.env" "SKADIA_CONTAINER_RUNTIME" "docker"
    assert_env "$tmp/.env" "DOCKER_SOCKET" "/var/run/docker.sock"
    assert_env "$tmp/.env" "SKADIA_API_USERNS_MODE" ""
    assert_env "$tmp/.env" "SKADIA_ML_USERNS_MODE" ""
    assert_env "$tmp/.env" "SKADIA_VOLUME_OPTS_RW_PRIVATE" ""
    assert_env "$tmp/.env" "SKADIA_VOLUME_OPTS_RW_SHARED" ""
    assert_env "$tmp/.env" "SKADIA_VOLUME_OPTS_RO_PRIVATE" ":ro"
    assert_env "$tmp/.env" "SKADIA_VOLUME_OPTS_RO_SHARED" ":ro"
}

test_docker_runtime_uses_existing_unix_socket_context() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    enable_fake_docker "$tmp"
    cat > "$tmp/.env" <<'ENV'
SKADIA_CONTAINER_RUNTIME=docker
DOCKER_SOCKET=/run/user/1000/docker.sock
ENV

    DOCKER_HOST=unix:///run/user/1000/docker.sock run_setup "$tmp"

    assert_env "$tmp/.env" "SKADIA_CONTAINER_RUNTIME" "docker"
    assert_env "$tmp/.env" "DOCKER_SOCKET" "/run/user/1000/docker.sock"
}

test_explicit_podman_runtime_sets_podman_socket() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_CONTAINER_RUNTIME=podman
ENV

    run_setup "$tmp"

    assert_env "$tmp/.env" "SKADIA_CONTAINER_RUNTIME" "podman"
    assert_env_matches "$tmp/.env" "DOCKER_SOCKET" '/podman/podman\.sock$'
    assert_env "$tmp/.env" "SKADIA_API_USERNS_MODE" "keep-id"
    assert_env "$tmp/.env" "SKADIA_ML_USERNS_MODE" "keep-id"
}

test_auto_runtime_preserves_existing_podman_choice_when_docker_is_available() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    enable_fake_docker "$tmp"
    cat > "$tmp/.env" <<'ENV'
SKADIA_CONTAINER_RUNTIME=podman
ENV

    run_setup "$tmp"

    assert_env "$tmp/.env" "SKADIA_CONTAINER_RUNTIME" "podman"
    assert_env "$tmp/.env" "SKADIA_API_USERNS_MODE" "keep-id"
}

test_core_strips_setup_managed_optional_profiles() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_PROFILE=core
COMPOSE_PROFILES=full-local-data,s3,ml,llm,custom_future
ENV

    run_setup "$tmp"

    assert_env "$tmp/.env" "COMPOSE_PROFILES" "custom_future"
}

test_full_backfills_legacy_profile_states() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_PROFILE=full
COMPOSE_PROFILES=s3
SKADIA_STORAGE_MODE=s3-local-garage
STORAGE_BACKEND=s3
S3_ENDPOINT=http://garage:3900
ENV

    run_setup "$tmp"

    assert_env "$tmp/.env" "COMPOSE_PROFILES" "full-local-data,s3"
}

test_external_s3_full_backfills_full_local_data_without_garage_profile() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_PROFILE=full
SKADIA_STORAGE_MODE=s3-external
STORAGE_BACKEND=s3
S3_ENDPOINT=https://s3.example.invalid
S3_ACCESS_KEY=external-key
S3_SECRET_KEY=external-secret
S3_BUCKET=external-library
S3_BUCKET_EXPORTS=external-exports
S3_BUCKET_IMPORTS=external-imports
S3_REGION=external-region
ENV

    run_setup "$tmp"

    assert_env "$tmp/.env" "COMPOSE_PROFILES" "full-local-data"
}

test_core_rejects_existing_s3_storage_in_quiet_mode() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_PROFILE=core
SKADIA_STORAGE_MODE=s3-local-garage
STORAGE_BACKEND=s3
SKADIA_S3_PROVIDER=local-garage
S3_ENDPOINT=http://garage:3900
COMPOSE_PROFILES=s3,full-local-data,custom_future
ENV

    if run_setup "$tmp"; then
        fail "core quiet setup silently rewrote existing S3 storage"
    fi

    assert_contains "Core profile cannot silently switch an existing S3/Garage storage configuration to local" "$tmp/out"
    assert_env "$tmp/.env" "SKADIA_STORAGE_MODE" "s3-local-garage"
    [ ! -d "$tmp/data/garage/meta" ] || fail "core created local Garage meta dir"
}

test_compose_server_defaults_to_local_storage_when_storage_unset() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_MODE=compose-server
DOMAIN=skadia.example.invalid
ENV

    run_setup "$tmp"

    assert_env "$tmp/.env" "SKADIA_DEPLOYMENT_PROFILE" "full"
    assert_env "$tmp/.env" "COMPOSE_FILE" "docker-compose.yml"
    assert_env "$tmp/.env" "SKADIA_STORAGE_MODE" "local"
    assert_env "$tmp/.env" "STORAGE_BACKEND" "local"
    assert_env "$tmp/.env" "SKADIA_SERVER_TLS_MODE" "letsencrypt"
    assert_env "$tmp/.env" "COMPOSE_PROFILES" "full-local-data,proxy"
    assert_contains "Ports 80, 443, 8080 are free." "$tmp/out"
    assert_not_contains "External S3 is missing" "$tmp/out"
}

test_local_garage_generates_real_s3_credentials_and_profile() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    mkdir -p "$tmp/garage"
    cat > "$tmp/garage/garage.toml.template" <<'TOML'
rpc_secret = "${GARAGE_RPC_SECRET}"
admin_token = "${GARAGE_ADMIN_TOKEN}"
TOML
    cat > "$tmp/.env" <<'ENV'
STORAGE_BACKEND=s3
S3_ENDPOINT=http://garage:3900
GARAGE_ACCESS_KEY=skadia-dev-key
GARAGE_SECRET_KEY=skadia-dev-secret
ENV

    run_setup "$tmp"

    assert_env_matches "$tmp/.env" "S3_ACCESS_KEY" '^GK[0-9a-f]{24}$'
    assert_env_matches "$tmp/.env" "S3_SECRET_KEY" '^[0-9a-f]{64}$'
    assert_env "$tmp/.env" "GARAGE_ACCESS_KEY" "$(grep '^S3_ACCESS_KEY=' "$tmp/.env" | cut -d= -f2-)"
    assert_env "$tmp/.env" "GARAGE_SECRET_KEY" "$(grep '^S3_SECRET_KEY=' "$tmp/.env" | cut -d= -f2-)"
    assert_env "$tmp/.env" "COMPOSE_PROFILES" "full-local-data,s3"
    assert_env "$tmp/.env" "SKADIA_S3_PROVIDER" "local-garage"
    assert_env "$tmp/.env" "SKADIA_STORAGE_MODE" "s3-local-garage"
    assert_env "$tmp/.env" "S3_REGION" "us-east-1"
    assert_env "$tmp/.env" "S3_FORCE_PATH_STYLE" "true"
    assert_contains "Start services:    ./scripts/compose.sh up -d --build --remove-orphans" "$tmp/out"
    [ -f "$tmp/garage/garage.toml" ] || fail "local Garage config was not rendered"
    assert_file_mode "$tmp/garage/garage.toml" "600"
    assert_not_contains '${GARAGE_RPC_SECRET}' "$tmp/garage/garage.toml"
    assert_not_contains '${GARAGE_ADMIN_TOKEN}' "$tmp/garage/garage.toml"
    assert_contains "./scripts/init-garage.sh --start" "$tmp/out"
}

test_external_s3_does_not_enable_local_garage_profile() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
STORAGE_BACKEND=s3
S3_ENDPOINT=https://s3.example.invalid
S3_ACCESS_KEY=external-key
S3_SECRET_KEY=external-secret
S3_BUCKET=external-library
S3_BUCKET_EXPORTS=external-exports
S3_BUCKET_IMPORTS=external-imports
S3_REGION=external-region
ENV

    run_setup "$tmp"

    assert_env "$tmp/.env" "COMPOSE_PROFILES" "full-local-data"
    assert_env "$tmp/.env" "SKADIA_S3_PROVIDER" "external"
    assert_env "$tmp/.env" "SKADIA_STORAGE_MODE" "s3-external"
    assert_not_contains "./scripts/init-garage.sh --start" "$tmp/out"
}

test_external_s3_accepts_file_secret_vars() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
STORAGE_BACKEND=s3
SKADIA_S3_PROVIDER=external
SKADIA_STORAGE_MODE=s3-external
S3_ENDPOINT=https://s3.example.invalid
S3_ACCESS_KEY_FILE=/run/secrets/s3_access_key
S3_SECRET_KEY_FILE=/run/secrets/s3_secret_key
S3_BUCKET=external-library
S3_BUCKET_EXPORTS=external-exports
S3_BUCKET_IMPORTS=external-imports
S3_REGION=external-region
ENV

    run_setup "$tmp"

    assert_no_env_key "$tmp/.env" "S3_ACCESS_KEY"
    assert_no_env_key "$tmp/.env" "S3_SECRET_KEY"
    assert_not_contains "External S3 requires" "$tmp/out"
}

test_external_s3_quiet_requires_required_settings() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
STORAGE_BACKEND=s3
SKADIA_STORAGE_MODE=s3-external
ENV

    if run_setup "$tmp"; then
        fail "external S3 quiet setup succeeded without credentials"
    fi
    assert_contains "External S3 requires S3_ENDPOINT" "$tmp/out"
    assert_contains "S3_ACCESS_KEY" "$tmp/out"
    assert_contains "S3_REGION" "$tmp/out"
}

test_storage_backend_s3_without_endpoint_is_external_not_garage() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
STORAGE_BACKEND=s3
ENV

    if run_setup "$tmp"; then
        fail "quiet setup accepted ambiguous S3 without external settings"
    fi
    assert_contains "External S3 requires S3_ENDPOINT" "$tmp/out"
    assert_not_contains "./scripts/init-garage.sh --start" "$tmp/out"
}

test_external_s3_removes_stale_garage_profile() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_STORAGE_MODE=s3-external
STORAGE_BACKEND=s3
SKADIA_S3_PROVIDER=external
S3_ENDPOINT=https://s3.example.invalid
S3_ACCESS_KEY=external-key
S3_SECRET_KEY=external-secret
S3_BUCKET=external-library
S3_BUCKET_EXPORTS=external-exports
S3_BUCKET_IMPORTS=external-imports
S3_REGION=external-region
COMPOSE_PROFILES=ml,s3
ENV

    run_setup "$tmp"

    assert_env "$tmp/.env" "COMPOSE_PROFILES" "full-local-data,ml"
    assert_not_contains "./scripts/init-garage.sh --start" "$tmp/out"
}

test_external_s3_rejects_stale_garage_endpoint() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_STORAGE_MODE=s3-external
STORAGE_BACKEND=s3
SKADIA_S3_PROVIDER=external
S3_ENDPOINT=http://garage:3900
S3_ACCESS_KEY=external-key
S3_SECRET_KEY=external-secret
S3_BUCKET=external-library
S3_BUCKET_EXPORTS=external-exports
S3_BUCKET_IMPORTS=external-imports
S3_REGION=external-region
ENV

    if run_setup "$tmp"; then
        fail "external S3 quiet setup accepted local Garage endpoint"
    fi
    assert_env "$tmp/.env" "S3_ENDPOINT" "http://garage:3900"
    assert_contains "external S3 cannot use the bundled Garage endpoint" "$tmp/out"
}

# storage_values — what the storage rules make of the settings in STORAGE_ENV, in
# the order of the case table: mode to secret key.
storage_values() {
    local name key path_style=false credentials=""
    [ "$(storage_effective S3_FORCE_PATH_STYLE)" != "true" ] || path_style=true
    for name in ACCESS_KEY SECRET_KEY; do
        key="$(storage_credential_key "$name")"
        credentials+="|$([ -z "$key" ] || storage_credential_value "$key")"
    done
    echo "$STORAGE_STATE|$(storage_effective S3_ENDPOINT)|$(storage_effective S3_REGION)|$path_style|$(storage_effective S3_BUCKET),$(storage_effective S3_BUCKET_EXPORTS),$(storage_effective S3_BUCKET_IMPORTS),$(storage_effective S3_BUCKET_OFFLINE_MAP)|$(storage_effective S3_EXPORTS_PREFIX),$(storage_effective S3_IMPORTS_PREFIX)$credentials"
}

test_storage_rules_match_the_api_case_table() {
    local tmp
    tmp="$(mktemp -d)"
    trap 'rm -rf "$tmp"' RETURN
    (
        # shellcheck source=scripts/lib/storage_config.sh
        source "$ROOT/scripts/lib/storage_config.sh"
        declare -A STORAGE_ENV
        env_get() { printf '%s\n' "${STORAGE_ENV[$1]-}"; }
        env_get_raw() { env_get "$1"; }
        env_is_set() { [ -n "${STORAGE_ENV[$1]-}" ]; }
        env_set() { STORAGE_ENV[$1]="$2"; }

        # Compose fills in the same names as the API.
        for key in S3_BUCKET S3_BUCKET_EXPORTS S3_BUCKET_IMPORTS S3_BUCKET_OFFLINE_MAP S3_EXPORTS_PREFIX S3_IMPORTS_PREFIX; do
            assert_contains "$key: \${$key:-$(storage_default "$key")}" "$ROOT/docker-compose.yml"
        done

        cases=0
        while IFS=$'\t' read -r name settings result mode endpoint region path_style buckets prefixes access secret extra; do
            [[ "$name" != "#"* ]] || continue
            [ -n "$secret" ] && [ -z "$extra" ] || fail "malformed storage case: $name"
            cases=$((cases + 1))
            STORAGE_ENV=()
            [ "$settings" != "-" ] || settings=""
            IFS=';' read -ra settings <<< "$settings"
            for setting in "${settings[@]}"; do
                [[ "$setting" == *=* ]] || fail "$name: setting without =: $setting"
                value="${setting#*=}"
                if [[ "$value" == @* ]]; then
                    printf '\n%s \n' "${value#@}" > "$tmp/${setting%%=*}"
                    value="$tmp/${setting%%=*}"
                fi
                STORAGE_ENV[${setting%%=*}]="$value"
            done
            want="$mode|$endpoint|$region|$path_style|$buckets|$prefixes|$access|$secret"
            want="$(sed 's/|-/|/g' <<< "$want")"

            storage_resolve
            if [ "$result" = "reject" ]; then
                [ "$STORAGE_STATE" = "invalid" ] || fail "$name: accepted as $STORAGE_STATE"
                for setting in "${settings[@]}"; do
                    [[ "$setting" != SKADIA_* ]] || [[ "$STORAGE_PROBLEM" == *"${setting%%=*}"* ]] || fail "$name: ${setting%%=*} is not named: $STORAGE_PROBLEM"
                done
                continue
            fi
            [ "$(storage_values)" = "$want" ] || fail "$name: $(storage_values), want $want"
            missing=""
            case "$mode" in
                s3-local-garage) missing="$([ "$access" != "-" ] || echo credentials)" ;;
                s3-external) missing="$(storage_external_missing)" ;;
            esac
            case "$result" in
                accept) [ -z "$missing" ] || fail "$name: missing $missing" ;;
                incomplete) [ -n "$missing" ] || fail "$name: nothing is missing"; continue ;;
                *) fail "$name: unknown result $result" ;;
            esac

            # Storing the same state again changes neither its meaning nor, the
            # second time, any key.
            for _ in first second; do
                before="$(declare -p STORAGE_ENV)"
                case "$mode" in
                    local) storage_apply_local ;;
                    s3-local-garage)
                        storage_apply_garage
                        storage_apply_garage_credential ACCESS_KEY false
                        storage_apply_garage_credential SECRET_KEY false
                        ;;
                    s3-external) storage_apply_external ;;
                esac
                storage_resolve
            done
            [ "$(declare -p STORAGE_ENV)" = "$before" ] || fail "$name: the second run changed the settings"
            [ "$(storage_values)" = "$want" ] || fail "$name: stored as $(storage_values), want $want"
            if [ "$mode" = "s3-local-garage" ]; then
                storage_apply_local
                # The API ignores GARAGE_* files outside of Garage mode.
                for key in GARAGE_ENDPOINT GARAGE_{ACCESS,SECRET}_KEY{,_FILE}; do unset "STORAGE_ENV[$key]"; done
                [ "$(storage_values)" = "local${want#"$mode"}" ] || fail "$name: $(storage_values) after the switch to local"
            fi
        done < "$ROOT/services/api/internal/config/testdata/storage_cases.tsv"
        [ "$cases" -gt 0 ] || fail "no storage cases"

        # Settings the API rejects: the storage in use is still recognized, and
        # Garage keeps its settings when it is chosen again, but gets none of a
        # provider.
        while IFS='|' read -r mode backend provider endpoint want; do
            STORAGE_ENV=([SKADIA_STORAGE_MODE]="$mode" [STORAGE_BACKEND]="$backend" [SKADIA_S3_PROVIDER]="$provider"
                [S3_ENDPOINT]="$endpoint" [S3_BUCKET]=own-bucket [S3_ACCESS_KEY]=own-key)
            name="$mode|$backend|$provider|$endpoint"
            storage_resolve
            [ "$STORAGE_STATE:$STORAGE_IN_USE" = "invalid:$want" ] || fail "$name: $STORAGE_STATE:$STORAGE_IN_USE, want $want"
            [ "$want" != "s3-external" ] || continue
            storage_apply_garage
            kept="own-bucket:own-key"
            [ "$endpoint" != "https://s3.example.invalid" ] || kept="skadia-originals:"
            [ "${STORAGE_ENV[S3_BUCKET]}:${STORAGE_ENV[S3_ACCESS_KEY]}" = "$kept" ] \
                || fail "$name: ${STORAGE_ENV[S3_BUCKET]}:${STORAGE_ENV[S3_ACCESS_KEY]}, want $kept"
        done <<'TXT'
s3-local-garage|local||http://garage:3900|s3-local-garage
s3-local-garage|local|||s3-local-garage
s3-local-garage|s3|external|http://garage:3900|s3-local-garage
s3-local-garage|s3|external|https://s3.example.invalid|s3-local-garage
local|s3||http://garage:3900|local
local|s3|local-garage||local
garage||||local
s3|s3|local-garage||s3-local-garage
s3-garage|s3||http://garage:3900|s3-local-garage
s3|s3|external||s3-external
s3-external|s3|local-garage||s3-external
TXT
    )
}

test_contradictory_storage_settings_need_a_decision() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_fake_init_garage "$tmp"
    write_completed_local_env "$tmp/.env"
    sed -i 's/^STORAGE_BACKEND=.*/STORAGE_BACKEND=s3/; s/^COMPOSE_PROFILES=.*/COMPOSE_PROFILES=s3,ml/' "$tmp/.env"
    printf 'SKADIA_S3_PROVIDER=local-garage\n' >> "$tmp/.env"
    printf 'edited = true\n' > "$tmp/garage/garage.toml"
    chmod 0600 "$tmp/garage/garage.toml"
    setup_files_snapshot "$tmp" > "$tmp/before"

    if run_setup "$tmp"; then fail "quiet setup resolved contradictory storage settings"; fi
    assert_contains "SKADIA_STORAGE_MODE=local, STORAGE_BACKEND=s3 and SKADIA_S3_PROVIDER=local-garage do not fit together" "$tmp/out"
    assert_contains "--reconfigure" "$tmp/out"
    assert_setup_changed_nothing "$tmp"

    # Reconfigure: mode, DB type, profile, ML y, LLM n, storage 1 (local), SMTP
    # skip, registration, admin skip.
    run_setup_interactive_input "$tmp" $'\n\n\ny\nn\n1\n2\n\n2\n' --reconfigure
    assert_env "$tmp/.env" "STORAGE_BACKEND" "local"
    assert_env "$tmp/.env" "SKADIA_S3_PROVIDER" ""
    assert_env "$tmp/.env" "COMPOSE_PROFILES" "full-local-data,ml"
}

test_garage_endpoint_alias_is_stored_once() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_fake_init_garage "$tmp"
    printf '%s\n' STORAGE_BACKEND=s3 GARAGE_ENDPOINT=HTTPS://garage:3900// > "$tmp/.env"

    run_setup "$tmp"
    assert_env "$tmp/.env" "SKADIA_STORAGE_MODE" "s3-local-garage"
    assert_env "$tmp/.env" "S3_ENDPOINT" "HTTPS://garage:3900//"
    grep -v '^SKADIA_BUILD_TIME=' "$tmp/.env" > "$tmp/first"
    run_setup "$tmp"
    grep -v '^SKADIA_BUILD_TIME=' "$tmp/.env" | diff "$tmp/first" - || fail "the second run changed .env"
}

test_quiet_external_s3_accepts_default_buckets_and_garage_names() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    printf '%s\n' SKADIA_STORAGE_MODE=s3-external GARAGE_ENDPOINT=https://s3.example.invalid S3_REGION=eu-test-1 \
        GARAGE_ACCESS_KEY=external-key GARAGE_SECRET_KEY=external-secret > "$tmp/.env"

    run_setup "$tmp"
    assert_env "$tmp/.env" "S3_ENDPOINT" "https://s3.example.invalid"
    assert_no_env_key "$tmp/.env" "S3_BUCKET"
}

test_garage_credential_files_stay_files() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_fake_init_garage "$tmp"
    printf 'file-secret\n' > "$tmp/secret"
    write_completed_local_env "$tmp/.env"
    sed -i 's/^SKADIA_STORAGE_MODE=.*/SKADIA_STORAGE_MODE=s3-local-garage/; s/^STORAGE_BACKEND=.*/STORAGE_BACKEND=s3/' "$tmp/.env"
    printf '%s\n' S3_SECRET_KEY=skadia-dev-secret GARAGE_ACCESS_KEY=own-key "GARAGE_SECRET_KEY_FILE=$tmp/secret" >> "$tmp/.env"

    run_setup "$tmp"
    assert_env "$tmp/.env" "S3_ACCESS_KEY" "own-key"
    assert_env "$tmp/.env" "S3_SECRET_KEY_FILE" "$tmp/secret"
    assert_not_contains "file-secret" "$tmp/.env"
    assert_not_contains "file-secret" "$tmp/out"

    printf ' \n' > "$tmp/secret"
    cp "$tmp/.env" "$tmp/unchanged"
    if run_setup "$tmp"; then fail "setup accepted an empty secret file"; fi
    assert_contains "S3_SECRET_KEY_FILE points to a file that is empty or holds a placeholder" "$tmp/out"
    cmp "$tmp/unchanged" "$tmp/.env" || fail "setup changed .env despite an empty secret file"
}

test_switch_from_garage_to_local_keeps_the_migration_source() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    printf 'file-secret\n' > "$tmp/secret"
    write_completed_local_env "$tmp/.env"
    sed -i 's/^SKADIA_STORAGE_MODE=.*/SKADIA_STORAGE_MODE=s3-local-garage/; s/^STORAGE_BACKEND=.*/STORAGE_BACKEND=s3/' "$tmp/.env"
    printf '%s\n' GARAGE_ACCESS_KEY=own-key "GARAGE_SECRET_KEY_FILE=$tmp/secret" >> "$tmp/.env"

    # Reconfigure: mode, DB type, profile, ML n, LLM n, storage 1 (local), SMTP
    # skip, registration, admin skip.
    run_setup_interactive_input "$tmp" $'\n\n\nn\nn\n1\n2\n\n2\n' --reconfigure

    assert_env "$tmp/.env" "SKADIA_STORAGE_MODE" "local"
    assert_env "$tmp/.env" "S3_ENDPOINT" "http://garage:3900"
    assert_env "$tmp/.env" "S3_REGION" "us-east-1"
    assert_env "$tmp/.env" "S3_FORCE_PATH_STYLE" "true"
    assert_env "$tmp/.env" "S3_ACCESS_KEY" "own-key"
    assert_env "$tmp/.env" "S3_SECRET_KEY_FILE" "$tmp/secret"
    assert_no_env_key "$tmp/.env" "S3_SECRET_KEY"
    assert_not_contains "own-key" "$tmp/out"
    assert_not_contains "file-secret" "$tmp/out"
    # Garage has left COMPOSE_PROFILES but is still needed as the source.
    assert_env "$tmp/.env" "COMPOSE_PROFILES" "full-local-data"
    assert_next_steps "$tmp" <<'TXT'
Keep API stopped:      ./scripts/compose.sh stop api ml
Start Garage:          ./scripts/compose.sh --profile s3 up -d garage
Run storage dry-run:   ./scripts/compose.sh run --rm api /api migrate-storage -target=local --dry-run
Run storage migration: ./scripts/compose.sh run --rm api /api migrate-storage -target=local
Disconnect Garage:     After a complete migration, empty S3_ENDPOINT and GARAGE_ENDPOINT in .env
Stop Garage:           ./scripts/compose.sh --profile s3 stop garage
Start services:        ./scripts/compose.sh up -d --build --remove-orphans
Open in browser:       http://localhost:8080
Verify SMTP:           Admin UI > System > Email > Send Test Email
TXT
}

test_external_s3_switches_to_garage_only_through_local_storage() {
    local tmp endpoint
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_fake_init_garage "$tmp"
    write_completed_local_env "$tmp/.env"
    sed -i 's/^SKADIA_STORAGE_MODE=.*/SKADIA_STORAGE_MODE=s3-external/; s/^STORAGE_BACKEND=.*/STORAGE_BACKEND=s3/' "$tmp/.env"
    printf '%s\n' S3_ENDPOINT=https://s3.example.invalid S3_REGION=eu-test-1 S3_FORCE_PATH_STYLE=false \
        S3_BUCKET=own-originals S3_ACCESS_KEY=provider-key GARAGE_SECRET_KEY=provider-secret >> "$tmp/.env"
    cp "$tmp/.env" "$tmp/external"

    # Reconfigure: mode, DB type, profile, ML n, LLM n, storage 2 (Garage) is
    # refused and asked again; without an address external S3 stays in use.
    for endpoint in https://s3.example.invalid ""; do
        sed "s|^S3_ENDPOINT=.*|S3_ENDPOINT=$endpoint|" "$tmp/external" > "$tmp/.env"
        abort_setup_at_last_question "$tmp" $'\n\n\nn\nn\n2\n' --reconfigure
        assert_contains "Setup cannot switch from external S3 to Garage directly" "$tmp/out"
        rm "$tmp/asked"
    done

    # Another bucket of external S3: storage, address, region, bucket, exports,
    # imports, offline map, path style and both keys.
    cp "$tmp/external" "$tmp/.env"
    run_setup_interactive_input "$tmp" $'\n\n\nn\nn\n\n\n\nother-originals\n\n\n\n\n\n\n2\n\n2\n' --reconfigure
    assert_env "$tmp/.env" "S3_BUCKET" "other-originals"
    assert_contains "Files stored so far stay at the old location" "$tmp/out"

    # Refused, then local storage; SMTP skip, registration, admin skip.
    cp "$tmp/external" "$tmp/.env"
    run_setup_interactive_input "$tmp" $'\n\n\nn\nn\n2\n1\n2\n\n2\n' --reconfigure
    assert_env "$tmp/.env" "STORAGE_BACKEND" "local"
    assert_env "$tmp/.env" "S3_ACCESS_KEY" "provider-key"
    assert_contains "migrate-storage -target=local" "$tmp/out"
    assert_not_contains "Start Garage" "$tmp/out"

    # The address still points to the provider.
    abort_setup_at_last_question "$tmp" $'\n\n\nn\nn\n2\n' --reconfigure
    assert_contains "If no files are left at the provider, empty S3_ENDPOINT and GARAGE_ENDPOINT in .env." "$tmp/out"
    assert_not_contains "migration steps" "$tmp/out"

    # Without it, Garage gets settings of its own. Garage init n.
    sed -i 's/^S3_ENDPOINT=.*/S3_ENDPOINT=/' "$tmp/.env"
    run_setup_interactive_input "$tmp" $'\n\n\nn\nn\n2\n2\n\n2\nn\n' --reconfigure
    assert_env "$tmp/.env" "S3_ENDPOINT" "http://garage:3900"
    assert_env "$tmp/.env" "S3_REGION" "us-east-1"
    assert_env "$tmp/.env" "S3_FORCE_PATH_STYLE" "true"
    assert_env "$tmp/.env" "S3_BUCKET" "skadia-originals"
    assert_env_matches "$tmp/.env" "S3_ACCESS_KEY" '^GK[0-9a-f]{24}$'
    assert_env_matches "$tmp/.env" "GARAGE_SECRET_KEY" '^[0-9a-f]{64}$'
    assert_not_contains "provider-" "$tmp/.env"
}

test_next_steps_start_garage_only_if_it_does_not_run() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_fake_init_garage "$tmp"
    write_completed_local_env "$tmp/.env"
    # Local storage again after an earlier time with Garage.
    printf '%s\n' S3_ENDPOINT=http://garage:3900 S3_ACCESS_KEY=own-key S3_SECRET_KEY=own-secret >> "$tmp/.env"
    cp "$tmp/.env" "$tmp/local"
    mkdir -p "$tmp/data/garage/meta"
    : > "$tmp/data/garage/meta/cluster_layout"
    # Reconfigure: mode, DB type, profile, ML n, LLM n, storage 2 (Garage), SMTP
    # skip, registration, admin skip; then the initialization.
    local answers=$'\n\n\nn\nn\n2\n2\n\n2\n'

    run_setup_interactive_input "$tmp" "$answers"$'n\n' --reconfigure
    assert_contains "3. Start Garage:          ./scripts/compose.sh --profile s3 up -d garage" "$tmp/out"
    assert_not_contains "Stop Garage" "$tmp/out"

    cp "$tmp/local" "$tmp/.env"
    run_setup_interactive_input "$tmp" "$answers"$'y\n' --reconfigure
    assert_contains "Garage initialized." "$tmp/out"
    assert_contains "3. Run storage dry-run:" "$tmp/out"
    assert_not_contains "Start Garage" "$tmp/out"
}

test_reconfigure_storage_backend_change_prints_offline_migration_steps() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    mkdir -p "$tmp/garage"
    cat > "$tmp/garage/garage.toml.template" <<'TOML'
rpc_secret = "${GARAGE_RPC_SECRET}"
admin_token = "${GARAGE_ADMIN_TOKEN}"
TOML
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_MODE=compose-local
SKADIA_DEPLOYMENT_PROFILE=full
SKADIA_STORAGE_MODE=local
STORAGE_BACKEND=local
COMPOSE_PROFILES=full-local-data
POSTGRES_PASSWORD=existing-postgres
READONLY_PASSWORD=existing-readonly
JWT_SECRET=existing-jwt
OAUTH_ENCRYPTION_KEY=existing-oauth
LLM_ENCRYPTION_KEY=existing-llm
KOMOOT_ENCRYPTION_KEY=existing-komoot
SETTINGS_ENCRYPTION_KEY=existing-settings
ML_CALLBACK_SECRET=existing-callback
GARAGE_RPC_SECRET=existing-rpc
GARAGE_ADMIN_TOKEN=existing-admin
ENV

    # Answers: mode, DB storage type, profile, ML (n), local LLM (n), storage (2 = Garage),
    # SMTP, registration, admin, Garage init now (n).
    run_setup_interactive_input "$tmp" $'\n\n\nn\nn\n2\n\n\n\nn\n' --reconfigure

    assert_env "$tmp/.env" "SKADIA_STORAGE_MODE" "s3-local-garage"
    assert_env "$tmp/.env" "STORAGE_BACKEND" "s3"
    assert_env "$tmp/.env" "ENCRYPTION_KEY" "existing-settings"
    assert_contains "Storage backend changed from local to s3." "$tmp/out"
    assert_contains "setup.sh updated .env only; it did not migrate existing files." "$tmp/out"
    assert_contains "Run storage dry-run:   ./scripts/compose.sh run --rm api /api migrate-storage -target=s3 --dry-run" "$tmp/out"
    assert_contains "Run storage migration: ./scripts/compose.sh run --rm api /api migrate-storage -target=s3" "$tmp/out"
    assert_contains "Start services:        ./scripts/compose.sh up -d --build --remove-orphans" "$tmp/out"
}

test_reconfigure_legacy_missing_storage_defaults_to_local_for_migration_warning() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    mkdir -p "$tmp/garage"
    cat > "$tmp/garage/garage.toml.template" <<'TOML'
rpc_secret = "${GARAGE_RPC_SECRET}"
admin_token = "${GARAGE_ADMIN_TOKEN}"
TOML
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_MODE=compose-local
SKADIA_DEPLOYMENT_PROFILE=full
COMPOSE_PROFILES=full-local-data
POSTGRES_PASSWORD=existing-postgres
READONLY_PASSWORD=existing-readonly
JWT_SECRET=existing-jwt
OAUTH_ENCRYPTION_KEY=existing-oauth
LLM_ENCRYPTION_KEY=existing-llm
KOMOOT_ENCRYPTION_KEY=existing-komoot
SETTINGS_ENCRYPTION_KEY=existing-settings
ML_CALLBACK_SECRET=existing-callback
GARAGE_RPC_SECRET=existing-rpc
GARAGE_ADMIN_TOKEN=existing-admin
ENV

    # Answers: mode, DB storage type, profile, ML (n), local LLM (n), storage (2 = Garage),
    # SMTP, registration, admin, Garage init now (n).
    run_setup_interactive_input "$tmp" $'\n\n\nn\nn\n2\n\n\n\nn\n' --reconfigure

    assert_env "$tmp/.env" "SKADIA_STORAGE_MODE" "s3-local-garage"
    assert_env "$tmp/.env" "STORAGE_BACKEND" "s3"
    assert_contains "Storage backend changed from local to s3." "$tmp/out"
    assert_contains "setup.sh updated .env only; it did not migrate existing files." "$tmp/out"
}

test_compose_server_requires_non_localhost_domain_in_quiet_mode() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_MODE=compose-server
DOMAIN=localhost
ENV

    if run_setup "$tmp"; then
        fail "compose-server quiet setup succeeded with DOMAIN=localhost"
    fi
    assert_contains "compose-server requires a non-localhost DOMAIN" "$tmp/out"
}

test_compose_server_requires_explicit_domain_in_quiet_mode() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_MODE=compose-server
ENV

    if run_setup "$tmp"; then
        fail "compose-server quiet setup succeeded without DOMAIN"
    fi
    assert_contains "compose-server requires a non-localhost DOMAIN" "$tmp/out"
}

test_local_garage_appends_s3_to_existing_profiles() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
STORAGE_BACKEND=s3
S3_ENDPOINT=http://garage:3900
COMPOSE_PROFILES=ml
ENV

    run_setup "$tmp"

    assert_env "$tmp/.env" "COMPOSE_PROFILES" "full-local-data,ml,s3"
}

test_unsafe_database_filesystem_fails_by_default() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/bin/stat" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [ "$1" = "-f" ]; then
    echo "fuseblk"
else
    /usr/bin/stat "$@"
fi
SH
    chmod +x "$tmp/bin/stat"

    if run_setup "$tmp"; then
        fail "setup accepted fuseblk for database-bearing SKADIA_DATA_ROOT"
    fi
    assert_contains "SKADIA_DATA_ROOT is on unsafe filesystem fuseblk" "$tmp/out"
}

test_unsafe_database_filesystem_allows_explicit_override() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/bin/stat" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [ "$1" = "-f" ]; then
    echo "fuseblk"
else
    /usr/bin/stat "$@"
fi
SH
    chmod +x "$tmp/bin/stat"

    SKADIA_ALLOW_UNSAFE_DATA_ROOT=true run_setup "$tmp"

    assert_contains "Unsafe database filesystem override accepted" "$tmp/out"
}

test_btrfs_existing_db_files_without_prior_nocow_fail_even_if_chattr_succeeds() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    mkdir -p "$tmp/data/postgres/data"
    printf '16\n' > "$tmp/data/postgres/data/PG_VERSION"
    cat > "$tmp/bin/stat" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [ "$1" = "-f" ]; then
    echo "btrfs"
else
    /usr/bin/stat "$@"
fi
SH
    chmod +x "$tmp/bin/stat"
    cat > "$tmp/bin/lsattr" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '---------------------- %s\n' "${@: -1}"
SH
    chmod +x "$tmp/bin/lsattr"
    cat > "$tmp/bin/chattr" <<'SH'
#!/usr/bin/env bash
exit 0
SH
    chmod +x "$tmp/bin/chattr"

    if run_setup "$tmp"; then
        fail "setup accepted existing btrfs DB files that lacked nocow before chattr"
    fi
    assert_contains "already contains database files without nocow" "$tmp/out"
    assert_contains "migrate the existing database files into a nocow directory" "$tmp/out"
}

test_btrfs_nocow_failure_hints_use_absolute_data_root_paths() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    local data_root="$tmp/absolute-data"
    cat > "$tmp/.env" <<ENV
SKADIA_DATA_ROOT=$data_root
ENV
    cat > "$tmp/bin/stat" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [ "$1" = "-f" ]; then
    echo "btrfs"
else
    /usr/bin/stat "$@"
fi
SH
    chmod +x "$tmp/bin/stat"
    cat > "$tmp/bin/lsattr" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf '---------------------- %s\n' "${@: -1}"
SH
    chmod +x "$tmp/bin/lsattr"
    cat > "$tmp/bin/chattr" <<'SH'
#!/usr/bin/env bash
exit 1
SH
    chmod +x "$tmp/bin/chattr"
    cat > "$tmp/bin/sudo" <<'SH'
#!/usr/bin/env bash
exit 1
SH
    chmod +x "$tmp/bin/sudo"

    if run_setup "$tmp"; then
        fail "setup succeeded after failing to set nocow on btrfs"
    fi
    assert_contains "sudo chattr +C $data_root/postgres" "$tmp/out"
    assert_not_contains "$tmp/$data_root/postgres" "$tmp/out"
}

# fake_docker_info DIR ANSWER: "docker info" answers like Docker, or fails
# without an ANSWER. KERNEL stands for the kernel of this machine.
fake_docker_info() {
    local answer="${2//KERNEL/$(uname -r)}"
    cat > "$1/bin/docker" <<SH
#!/usr/bin/env bash
case "\$*" in
    "compose version"*) echo "Docker Compose version v2.30.0" ;;
    *.Host.*) exit 1 ;;
    "info "*) [ -n "$answer" ] && echo "$answer" ;;
esac
SH
    chmod +x "$1/bin/docker"
}

# stub_postgres_owner DIR USER OWNER: setup runs as user number USER, and the
# database directory belongs to user number OWNER, as its container sees it.
# commands.log gets the changes of the owner.
stub_postgres_owner() {
    local tmp="$1"
    cat > "$tmp/bin/id" <<SH
#!/usr/bin/env bash
if [ "\${1:-}" = "-u" ]; then echo $2; else exec /usr/bin/id "\$@"; fi
SH
    cat > "$tmp/bin/stat" <<SH
#!/usr/bin/env bash
case "\$*" in
    -f*) echo "\${SKADIA_TEST_FS_TYPE:-ext2/ext3}" ;;
    "-L -c %u "*) echo $3 ;;
    "-L -c %g "*) echo "$3 \$(/usr/bin/stat -L -c %a "\${@: -1}")" ;;
    *) exec /usr/bin/stat "\$@" ;;
esac
SH
    cat > "$tmp/bin/chown" <<SH
#!/usr/bin/env bash
[ $2 = 0 ] || exit 1
echo "root chown \$*" >> "\$SKADIA_TEST_COMMAND_LOG"
SH
    cat > "$tmp/bin/sudo" <<'SH'
#!/usr/bin/env bash
[ -z "${SKADIA_TEST_NO_SUDO:-}" ] || exit 1
echo "sudo $*" >> "$SKADIA_TEST_COMMAND_LOG"
SH
    cat > "$tmp/bin/podman" <<SH
#!/usr/bin/env bash
echo "\$*" >> "\$SKADIA_TEST_COMMAND_LOG"
case "\$*" in
    "compose version"*) echo "2.30.0" ;;
    *.Host.ServiceIsRemote*) [ $2 = 0 ] && echo "false false" || echo "false true" ;;
    *.OperatingSystem*) exit 125 ;;
    "unshare stat "*|"unshare chmod "*) shift; exec "\$@" ;;
    "unshare chown "*) [ -z "\${SKADIA_TEST_NO_UNSHARE:-}" ] ;;
esac
SH
    fake_docker_info "$tmp" "Example Linux [name=seccomp,profile=builtin name=cgroupns] KERNEL"
    chmod +x "$tmp/bin/"*
}

# postgres_owner_changes DIR — the changes of the owner in commands.log.
postgres_owner_changes() {
    grep -E '(^| )chown ' "$1/commands.log" || true
}

test_empty_postgres_dir_gets_the_owner_of_the_container() {
    local runtime user owner by want tmp all
    all="$(mktemp -d)"
    trap 'rm -rf "$all"' RETURN
    while read -r runtime user owner by; do
        tmp="$(TMPDIR="$all" new_fixture)"
        stub_postgres_owner "$tmp" "$user" "$owner"

        (umask 077 && run_setup_args "$tmp" --quiet --runtime "$runtime" </dev/null) \
            || fail "$runtime as user $user: $(tail -n 3 "$tmp/out")"

        want=""
        [ "$by" = nobody ] || want="$by chown 1000:1000 ./data/postgres"
        [ "$(postgres_owner_changes "$tmp")" = "$want" ] \
            || fail "$runtime as user $user, owner $owner: '$(postgres_owner_changes "$tmp")', want '$want'"
        assert_env "$tmp/.env" "SKADIA_SETUP_STATE" "complete"
        # The next setup has to see whether there is a database.
        case "$by" in unshare|root) assert_file_mode "$tmp/data/postgres" 755 ;; esac
    done <<'CASES'
podman 1000 0 unshare
podman 1001 1000 nobody
podman 0 0 root
docker 0 0 root
docker 1000 1000 nobody
docker 1001 1001 sudo -n
CASES
}

test_postgres_dir_with_files_keeps_its_owner() {
    local kind runtime command dir tmp all
    all="$(mktemp -d)"
    trap 'chmod -R u+rwx "$all"; rm -rf "$all"' RETURN
    while read -r kind runtime command; do
        tmp="$(TMPDIR="$all" new_fixture)"
        stub_postgres_owner "$tmp" 1001 1001
        dir="$tmp/data/postgres"
        case "$kind" in
            database) mkdir -p "$dir/data/base" ;;
            file) mkdir -p "$dir" && touch "$dir/.hidden" ;;
            link)
                mkdir -p "$tmp/data" "$tmp/disk/data"
                ln -s ../disk "$dir"
                dir="$tmp/disk"
                ;;
            unreadable) mkdir -p "$dir/data" && chmod 0300 "$dir" ;;
        esac

        run_setup_args "$tmp" --quiet --runtime "$runtime" </dev/null || fail "$kind: $(tail -n 3 "$tmp/out")"

        [ -z "$(postgres_owner_changes "$tmp")" ] || fail "$kind: setup changed the owner: $(postgres_owner_changes "$tmp")"
        assert_contains "Only if PostgreSQL does not start" "$tmp/out"
        assert_contains "$command chown -R 1000:1000 $dir" "$tmp/out"
    done <<'CASES'
database docker sudo
database podman podman unshare
file docker sudo
link docker sudo
unreadable docker sudo
CASES

    tmp="$(TMPDIR="$all" new_fixture)"
    stub_postgres_owner "$tmp" 1001 1000
    mkdir -p "$tmp/data/postgres/data"
    run_setup_args "$tmp" --quiet --runtime docker || fail "database with the right owner: $(tail -n 3 "$tmp/out")"
    assert_not_contains "chown" "$tmp/out"
}

test_postgres_owner_that_cannot_change_stops_setup() {
    local runtime command tmp all
    all="$(mktemp -d)"
    trap 'rm -rf "$all"' RETURN
    while read -r runtime command; do
        tmp="$(TMPDIR="$all" new_fixture)"
        stub_postgres_owner "$tmp" 1001 1001

        mkdir -p "$tmp/data/postgres"
        chmod 0750 "$tmp/data/postgres"

        if SKADIA_TEST_NO_SUDO=1 SKADIA_TEST_NO_UNSHARE=1 run_setup_args "$tmp" --quiet --runtime "$runtime" </dev/null; then
            fail "$runtime: setup went on although the database cannot write its directory"
        fi

        assert_contains "$command chown 1000:1000 $tmp/data/postgres" "$tmp/out"
        [ ! -e "$tmp/.env" ] || fail "$runtime: setup wrote .env"
        assert_file_mode "$tmp/data/postgres" 750
    done <<'CASES'
docker sudo
podman podman unshare
CASES

    # A directory that all users can write works without its owner.
    tmp="$(TMPDIR="$all" new_fixture)"
    stub_postgres_owner "$tmp" 1001 1001
    mkdir -p "$tmp/data/postgres"
    chmod 0777 "$tmp/data/postgres"
    SKADIA_TEST_NO_SUDO=1 run_setup_args "$tmp" --quiet --runtime docker || fail "writable directory: $(tail -n 3 "$tmp/out")"
    assert_contains "The database can write it through its mode" "$tmp/out"
    assert_file_mode "$tmp/data/postgres" 777
}

test_link_to_an_empty_postgres_dir_is_checked_at_its_target() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    stub_postgres_owner "$tmp" 1001 1000
    # Without -L stat names the owner of the link.
    stub_command "$tmp" stat 'if [ "$1 $2" = "-c %u" ]; then echo 1001; exit; fi'
    mkdir -p "$tmp/data" "$tmp/disk"
    ln -s ../disk "$tmp/data/postgres"

    run_setup_args "$tmp" --quiet --runtime docker || fail "$(tail -n 3 "$tmp/out")"

    [ -z "$(postgres_owner_changes "$tmp")" ] || fail "setup changed a target with the right owner"
    assert_contains "belongs to the user of the database container" "$tmp/out"
}

test_container_user_numbers_are_known_only_for_certain_hosts() {
    local runtime want answer got tmp
    tmp="$(mktemp -d)"
    trap 'rm -rf "$tmp"' RETURN
    mkdir "$tmp/bin"
    while IFS='|' read -r runtime want answer; do
        if [[ "$answer" == podman:* ]]; then
            printf '#!/bin/sh\ncase "$*" in *.Host.ServiceIsRemote*) echo "%s" ;; *) exit 125 ;; esac\n' "${answer#podman:}" > "$tmp/bin/$runtime"
            chmod +x "$tmp/bin/$runtime"
        else
            fake_docker_info "$tmp" "$answer"
        fi
        got="$(PATH="$tmp/bin:$PATH" bash -c 'source "$1"; skadia_container_user_numbers "$2"' _ "$ROOT/scripts/lib/runtime.sh" "$runtime")"
        [ "$got" = "$want" ] || fail "$runtime '$answer': '$got', want '$want'"
    done <<'CASES'
podman|unshare|podman:false true
podman|same|podman:false false
podman|unknown|podman:true true
podman|unknown|podman:
docker|unshare|podman:false true
docker|same|podman:false false
docker|same|Example Linux [name=seccomp,profile=builtin name=cgroupns] KERNEL
docker|same|Example Linux [] KERNEL
docker|desktop|Docker Desktop [name=seccomp] 6.0.0-example
docker|unknown|Example Linux [name=seccomp name=rootless] KERNEL
docker|unknown|Example Linux [name=seccomp name=userns] KERNEL
docker|unknown|Example Linux [name=seccomp] 6.0.0-another-machine
docker|unknown|Something else
docker|unknown|
CASES
}

test_postgres_owner_stays_where_a_virtual_machine_maps_it() {
    local system tmp all
    all="$(mktemp -d)"
    trap 'rm -rf "$all"' RETURN
    for system in Darwin MINGW64_NT-10.0-26200; do
        tmp="$(TMPDIR="$all" new_fixture)"
        stub_postgres_owner "$tmp" 501 501
        printf '#!/bin/sh\necho %s\n' "$system" > "$tmp/bin/uname"
        chmod +x "$tmp/bin/uname"

        run_setup_args "$tmp" --quiet --runtime docker || fail "$system: $(tail -n 3 "$tmp/out")"

        [ -z "$(postgres_owner_changes "$tmp")" ] || fail "$system: setup changed the owner"
    done
}

test_postgres_owner_stays_with_an_unknown_docker_host() {
    local host tmp all
    all="$(mktemp -d)"
    trap 'rm -rf "$all"' RETURN
    for host in "Example Linux [name=seccomp name=userns] KERNEL" "WSL [name=rootless] KERNEL" ""; do
        tmp="$(TMPDIR="$all" new_fixture)"
        stub_postgres_owner "$tmp" 1001 1001
        fake_docker_info "$tmp" "$host"
        [[ "$host" != WSL* ]] || stub_command "$tmp" grep 'if [[ "$*" == *"microsoft /proc/version" ]]; then exit 0; fi'

        run_setup_args "$tmp" --quiet --runtime docker || fail "$host: $(tail -n 3 "$tmp/out")"
        [ -z "$(postgres_owner_changes "$tmp")" ] || fail "$host: setup changed the owner"
        assert_contains "changed nothing" "$tmp/out"
        if [ -n "$host" ]; then
            assert_not_contains "Docker does not answer" "$tmp/out"
        else
            assert_contains "Docker does not answer" "$tmp/out"
        fi

        # The owner of a database that runs looks wrong from the host.
        mkdir -p "$tmp/data/postgres/data"
        run_setup_args "$tmp" --quiet --runtime docker || fail "$host, second setup: $(tail -n 3 "$tmp/out")"
        [ -z "$(postgres_owner_changes "$tmp")" ] || fail "$host: setup changed the owner of a database"
        assert_not_contains "chown" "$tmp/out"
    done
}

test_postgres_owner_with_docker_desktop_in_wsl_and_podman_as_docker() {
    local kind want tmp all
    all="$(mktemp -d)"
    trap 'rm -rf "$all"' RETURN
    for kind in wsl podman; do
        tmp="$(TMPDIR="$all" new_fixture)"
        stub_postgres_owner "$tmp" 1001 1001
        if [ "$kind" = wsl ]; then
            fake_docker_info "$tmp" "Docker Desktop [] KERNEL"
            stub_command "$tmp" grep 'if [[ "$*" == *"microsoft /proc/version" ]]; then exit 0; fi'
            want="sudo -n"
        else
            cp "$tmp/bin/podman" "$tmp/bin/docker"
            want="unshare"
        fi

        run_setup_args "$tmp" --quiet --runtime docker || fail "$kind: $(tail -n 3 "$tmp/out")"

        [ "$(postgres_owner_changes "$tmp")" = "$want chown 1000:1000 ./data/postgres" ] || fail "$kind: $(postgres_owner_changes "$tmp")"
    done
}

test_btrfs_nocow_is_set_before_the_owner_changes() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    stub_postgres_owner "$tmp" 1000 0
    printf '#!/bin/sh\necho "---------------------- $2"\n' > "$tmp/bin/lsattr"
    printf '#!/bin/sh\necho "chattr $*" >> "$SKADIA_TEST_COMMAND_LOG"\n' > "$tmp/bin/chattr"
    chmod +x "$tmp/bin/lsattr" "$tmp/bin/chattr"

    SKADIA_TEST_FS_TYPE=btrfs run_setup_args "$tmp" --quiet --runtime podman

    [ "$(grep -E 'chattr|chown' "$tmp/commands.log")" = "chattr +C ./data/postgres
chattr +C ./data/nats
unshare chown 1000:1000 ./data/postgres" ] || fail "order: $(cat "$tmp/commands.log")"
}

test_smoke_rejects_non_smoke_project_name_before_down() {
    local tmp
    tmp="$(mktemp -d)"
    trap 'rm -rf "$tmp"' RETURN
    mkdir -p "$tmp/bin"
    install_fake_smoke_runtime "$tmp"

    if SKADIA_DEPLOYMENT_SMOKE_PROJECT_NAME=skadia run_smoke_args "$tmp" --runtime podman --data-root "$tmp/smoke-data" --no-build; then
        fail "deployment smoke accepted a non-smoke project name"
    fi
    assert_contains "COMPOSE_PROJECT_NAME must start with skadia-smoke-" "$tmp/out"
    assert_command_log_not_contains "compose down" "$tmp/commands.log"
}

test_smoke_overrides_data_related_host_paths() {
    local tmp
    tmp="$(mktemp -d)"
    trap 'rm -rf "$tmp"' RETURN
    mkdir -p "$tmp/bin"
    install_fake_smoke_runtime "$tmp"

    LIBRARY_HOST_PATH=/real/library \
        SHADOW_FS_HOST_PATH=/real/shadow \
        HOTFOLDER_HOST_PATH=/real/hotfolder \
        IMPORT_DATA_HOST_PATH=/real/import-data \
        OSM_HOST_PATH=/real/osm \
        ROUTING_HOST_PATH=/real/routing \
        DEM_HOST_PATH=/real/dem \
        TILES_HOST_PATH=/real/tiles \
        EXPORTS_HOST_PATH=/real/exports \
        IMPORTS_HOST_PATH=/real/imports \
        ML_HOST_PATH=/real/ml \
        run_smoke_args "$tmp" --runtime podman --data-root "$tmp/smoke-data" --no-build

    assert_command_log_not_contains "/real/" "$tmp/commands.log"
    assert_command_log_contains "LIBRARY_HOST_PATH=$tmp/smoke-data/library" "$tmp/commands.log"
    assert_command_log_contains "SHADOW_FS_HOST_PATH=$tmp/smoke-data/shadow-fs" "$tmp/commands.log"
    assert_command_log_contains "IMPORT_DATA_HOST_PATH=$tmp/smoke-data/import-data" "$tmp/commands.log"
    assert_command_log_contains "ML_HOST_PATH=$tmp/smoke-data/ml" "$tmp/commands.log"
}

test_smoke_does_not_inherit_external_storage_or_profile_env() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN

    install_fake_smoke_runtime "$tmp"

    SKADIA_STORAGE_MODE=s3-external \
        STORAGE_BACKEND=s3 \
        S3_ENDPOINT=https://object-store.example.invalid \
        S3_BUCKET=real-bucket \
        AWS_ACCESS_KEY_ID=real-access-key \
        GARAGE_ADMIN_TOKEN=real-admin-token \
        COMPOSE_PROFILES=ml,garage \
        run_smoke_args "$tmp" --runtime podman --data-root "$tmp/smoke-data" --no-build

    assert_command_log_not_contains "S3_ENDPOINT=https://object-store.example.invalid" "$tmp/commands.log"
    assert_command_log_not_contains "S3_BUCKET=real-bucket" "$tmp/commands.log"
    assert_command_log_not_contains "AWS_ACCESS_KEY_ID=real-access-key" "$tmp/commands.log"
    assert_command_log_not_contains "GARAGE_ADMIN_TOKEN=real-admin-token" "$tmp/commands.log"
    assert_command_log_not_contains "COMPOSE_PROFILES=ml,garage" "$tmp/commands.log"
    assert_command_log_contains "SKADIA_STORAGE_MODE=local STORAGE_BACKEND=local" "$tmp/commands.log"
    assert_command_log_contains "COMPOSE_PROFILES=" "$tmp/commands.log"
}

test_smoke_fails_when_api_port_is_not_published() {
    local tmp
    tmp="$(mktemp -d)"
    trap 'rm -rf "$tmp"' RETURN
    mkdir -p "$tmp/bin"
    install_fake_smoke_runtime "$tmp"
    cat > "$tmp/bin/podman" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
printf 'COMPOSE_PROJECT_NAME=%s SKADIA_DATA_ROOT=%s COMPOSE_FILE=%s\n' "${COMPOSE_PROJECT_NAME:-}" "${SKADIA_DATA_ROOT:-}" "${COMPOSE_FILE:-}" >> "${SKADIA_TEST_COMMAND_LOG:-/dev/null}"
printf '%q ' "$@" >> "${SKADIA_TEST_COMMAND_LOG:-/dev/null}"
printf '\n' >> "${SKADIA_TEST_COMMAND_LOG:-/dev/null}"
case "$*" in
    "compose version"*)
        echo "2.30.0"
        ;;
    "compose up "*|"compose down "*)
        exit 0
        ;;
    "compose port api 8080"*)
        exit 1
        ;;
    "ps "*)
        exit 0
        ;;
    *)
        exit 0
        ;;
esac
SH
    chmod +x "$tmp/bin/podman"

    if run_smoke_args "$tmp" --runtime podman --data-root "$tmp/smoke-data" --no-build; then
        fail "deployment smoke succeeded without a checkable API port"
    fi
    assert_contains "api:8080 is not published" "$tmp/out"
    assert_command_log_contains "compose down" "$tmp/commands.log"
}

test_smoke_uses_unique_project_name_and_checks_ready_endpoints() {
    local tmp
    tmp="$(mktemp -d)"
    trap 'rm -rf "$tmp"' RETURN
    mkdir -p "$tmp/bin"
    install_fake_smoke_runtime "$tmp"

    run_smoke_args "$tmp" --runtime podman --data-root "$tmp/smoke-data" --no-build

    assert_command_log_contains "COMPOSE_PROJECT_NAME=skadia-smoke-" "$tmp/commands.log"
    assert_command_log_contains "compose down" "$tmp/commands.log"
    assert_contains "http://127.0.0.1:18080/readyz" "$tmp/curl.log"
    assert_contains "http://127.0.0.1:18080/api/v1/capabilities" "$tmp/curl.log"
}

test_static_install_defaults_are_compose_safe() {
    setup_text
    assert_contains "SKADIA_DEPLOYMENT_MODE=compose-local" "$ROOT/.env.example"
    assert_contains "SKADIA_DEPLOYMENT_PROFILE=full" "$ROOT/.env.example"
    assert_contains "COMPOSE_FILE=docker-compose.yml" "$ROOT/.env.example"
    assert_contains "SKADIA_APP_PORT=8080" "$ROOT/.env.example"
    assert_contains "APP_URL=http://localhost:8080" "$ROOT/.env.example"
    assert_contains "FRONTEND_URL=http://localhost:8080" "$ROOT/.env.example"
    assert_contains "TRAEFIK_ENTRYPOINT=web" "$ROOT/.env.example"
    assert_contains "TRAEFIK_TLS_ENABLED=false" "$ROOT/.env.example"
    assert_contains "TRAEFIK_CERTRESOLVER=" "$ROOT/.env.example"
    assert_not_contains "TRAEFIK_HTTP_PORT=" "$ROOT/.env.example"
    assert_not_contains "TRAEFIK_HTTPS_PORT=" "$ROOT/.env.example"
    assert_contains "SKADIA_VOLUME_OPTS_RW_PRIVATE=" "$ROOT/.env.example"
    assert_contains "DOCKER_SOCKET=" "$ROOT/.env.example"
    assert_not_contains "SKADIA_VOLUME_OPTS_RW_PRIVATE=:Z" "$ROOT/.env.example"
    assert_not_contains "DOCKER_SOCKET=/var/run/docker.sock" "$ROOT/.env.example"
    assert_contains '${SKADIA_VOLUME_OPTS_RW_PRIVATE-:Z}' "$ROOT/docker-compose.yml"
    assert_contains '${SKADIA_VOLUME_OPTS_RW_SHARED-:z}' "$ROOT/docker-compose.yml"
    assert_not_contains '${SKADIA_VOLUME_OPTS_RW_PRIVATE:-:Z}' "$ROOT/docker-compose.yml"
    assert_not_contains '${SKADIA_VOLUME_OPTS_RW_SHARED:-:z}' "$ROOT/docker-compose.yml"
    if grep -Eq '^[A-Z_][A-Z0-9_]*=.*[[:space:]]#' "$ROOT/.env.example"; then
        fail ".env.example contains an inline comment on an active KEY= line (breaks Docker Compose v5)"
    fi
    assert_contains 'traefik.http.routers.app.tls=${TRAEFIK_TLS_ENABLED:-true}' "$ROOT/docker-compose.yml"
    assert_not_contains "APP_URL=http://localhost:5173" "$ROOT/.env.example"
    assert_not_contains "FRONTEND_URL=http://localhost:5173" "$ROOT/.env.example"
    assert_contains "GARAGE_ACCESS_KEY=" "$ROOT/.env.example"
    assert_contains "GARAGE_SECRET_KEY=" "$ROOT/.env.example"
    assert_not_contains "GARAGE_SECRET_KEY=skadia-dev-secret" "$ROOT/.env.example"
    assert_contains 'context: .' "$ROOT/docker-compose.yml"
    assert_contains 'dockerfile: services/api/Dockerfile' "$ROOT/docker-compose.yml"
    assert_contains 'APP_URL: ${APP_URL:-http://localhost:8080}' "$ROOT/docker-compose.yml"
    assert_contains 'FRONTEND_URL: ${FRONTEND_URL:-http://localhost:8080}' "$ROOT/docker-compose.yml"
    assert_contains 'FRONTEND_STATIC_DIR: ${FRONTEND_STATIC_DIR:-/app/frontend}' "$ROOT/docker-compose.yml"
    assert_contains '${SKADIA_APP_BIND:-127.0.0.1}:${SKADIA_APP_PORT:-8080}:8080' "$ROOT/docker-compose.yml"
    assert_contains 'SKADIA_APP_BIND=127.0.0.1' "$ROOT/.env.example"
    assert_contains 'profiles: ["proxy"]' "$ROOT/docker-compose.yml"
    assert_contains 'data/' "$ROOT/.dockerignore"
    assert_contains '.env.setup.*' "$ROOT/.dockerignore"
    assert_contains '.env.setup.*' "$ROOT/.gitignore"
    assert_contains 'frontend/node_modules/' "$ROOT/.dockerignore"
    assert_contains 'services/api/vendor/' "$ROOT/.dockerignore"
    assert_contains '  proxy:' "$ROOT/docker-compose.yml"
    assert_not_contains '  traefik:' "$ROOT/docker-compose.yml"
    assert_not_contains 'TRAEFIK_HTTP_PORT' "$ROOT/docker-compose.yml"
    assert_not_contains 'TRAEFIK_HTTPS_PORT' "$ROOT/docker-compose.yml"
    assert_not_contains 'skadia-frontend' "$ROOT/docker-compose.yml"
    assert_not_contains 'image: nginx:1.27-alpine' "$ROOT/docker-compose.yml"
    assert_not_contains 'frontend:' "$ROOT/docker-compose.yml"
    assert_contains 'S3_ACCESS_KEY: ${S3_ACCESS_KEY:-${GARAGE_ACCESS_KEY:-}}' "$ROOT/docker-compose.yml"
    assert_contains 'S3_SECRET_KEY: ${S3_SECRET_KEY:-${GARAGE_SECRET_KEY:-}}' "$ROOT/docker-compose.yml"
    assert_contains 'GARAGE_ENDPOINT: ${GARAGE_ENDPOINT:-}' "$ROOT/docker-compose.yml"
    assert_contains 'GARAGE_ACCESS_KEY: ${GARAGE_ACCESS_KEY:-}' "$ROOT/docker-compose.yml"
    assert_contains 'GARAGE_SECRET_KEY: ${GARAGE_SECRET_KEY:-}' "$ROOT/docker-compose.yml"
    assert_contains 'S3_ACCESS_KEY_FILE: ${S3_ACCESS_KEY_FILE:-}' "$ROOT/docker-compose.yml"
    assert_contains 'S3_SECRET_KEY_FILE: ${S3_SECRET_KEY_FILE:-}' "$ROOT/docker-compose.yml"
    assert_contains 'GARAGE_ACCESS_KEY_FILE: ${GARAGE_ACCESS_KEY_FILE:-}' "$ROOT/docker-compose.yml"
    assert_contains 'GARAGE_SECRET_KEY_FILE: ${GARAGE_SECRET_KEY_FILE:-}' "$ROOT/docker-compose.yml"
    assert_contains 'S3_REGION: ${S3_REGION:-}' "$ROOT/docker-compose.yml"
    assert_contains 'SKADIA_STORAGE_MODE: ${SKADIA_STORAGE_MODE:-}' "$ROOT/docker-compose.yml"
    assert_contains 'SKADIA_DEPLOYMENT_PROFILE: ${SKADIA_DEPLOYMENT_PROFILE:-}' "$ROOT/docker-compose.yml"
    assert_contains 'SKADIA_S3_PROVIDER: ${SKADIA_S3_PROVIDER:-}' "$ROOT/docker-compose.yml"
    assert_contains 'S3_ENDPOINT: ${S3_ENDPOINT:-${GARAGE_ENDPOINT:-}}' "$ROOT/docker-compose.yml"
    assert_contains 'S3_FORCE_PATH_STYLE: ${S3_FORCE_PATH_STYLE:-}' "$ROOT/docker-compose.yml"
    assert_contains 'ML_CALLBACK_SECRET: ${ML_CALLBACK_SECRET:-}' "$ROOT/docker-compose.yml"
    assert_contains 'ML_CALLBACK_SECRET_FILE: ${ML_CALLBACK_SECRET_FILE:-}' "$ROOT/docker-compose.yml"
    assert_contains 'ML_LLM_BROKER_TOKEN_FILE: ${ML_LLM_BROKER_TOKEN_FILE:-}' "$ROOT/docker-compose.yml"
    assert_not_contains "docker-compose.core.yml" "$ROOT/.env.example"
    [ ! -e "$ROOT/docker-compose.core.yml" ] || fail "docker-compose.core.yml should be removed"
    assert_contains "COMPOSE_PROFILES=full-local-data" "$ROOT/.env.example"
    assert_contains "Options: full-local-data, s3, ml, llm" "$ROOT/.env.example"
    assert_contains "profiles: [\"full-local-data\"]" "$ROOT/docker-compose.yml"
    assert_contains 'userns_mode: ${SKADIA_API_USERNS_MODE:-}' "$ROOT/docker-compose.yml"
    assert_contains 'user: ${SKADIA_CONTAINER_USER:-}' "$ROOT/docker-compose.yml"
    assert_contains '${SKADIA_DATA_ROOT:-./data}/postgres' "$ROOT/docker-compose.yml"
    assert_contains '"COMPOSE_PROJECT_NAME=$project_name"' "$ROOT/scripts/deployment_smoke.sh"
    assert_contains 'skadia-smoke' "$ROOT/scripts/deployment_smoke.sh"
    assert_contains '.skadia-smoke-root' "$ROOT/scripts/deployment_smoke.sh"
    assert_contains 'Compose render check' "$SETUP_TEXT"
}

test_template_readonly_url_does_not_contain_placeholder_password() {
    if grep -E '^# READONLY_DATABASE_URL=.*skadia_readonly_password' "$ROOT/.env.example" >/dev/null; then
        fail ".env.example contains a commented READONLY_DATABASE_URL with skadia_readonly_password"
    fi
}

test_setup_does_not_source_dotenv_when_rendering_garage_config() {
    setup_text
    assert_not_contains "source .env" "$SETUP_TEXT"
    assert_contains 'render_garage_config garage/garage.toml.template "$SETUP_DRAFT_DIR/garage.toml"' "$SETUP_TEXT"
}

test_hook_activation_supports_git_worktrees() {
    setup_text
    assert_contains "rev-parse --is-inside-work-tree" "$SETUP_TEXT"
    assert_not_contains '[ -d "$PROJECT_ROOT/.git" ]' "$SETUP_TEXT"
}

# new_hooks_fixture — a setup fixture that is a git checkout with hooks.
new_hooks_fixture() {
    local tmp hook
    tmp="$(new_fixture)"
    mkdir -p "$tmp/.githooks"
    for hook in pre-commit public-content-guard commit-msg; do
        printf '#!/bin/sh\nexit 0\n' > "$tmp/.githooks/$hook"
        chmod +x "$tmp/.githooks/$hook"
    done
    git init -q "$tmp"
    printf '%s\n' "$tmp"
}

test_setup_activates_the_git_hooks() {
    local tmp
    tmp="$(new_hooks_fixture)"
    trap 'rm -rf "$tmp"' RETURN

    run_setup "$tmp"

    [ "$(git -C "$tmp" config --get core.hooksPath)" = .githooks ] || fail "setup did not activate the git hooks"
    assert_not_contains "without the git hooks" "$tmp/out"
}

test_missing_flock_does_not_end_setup() {
    local tmp
    tmp="$(new_hooks_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    # All programs of the system except flock.
    mkdir "$tmp/system"
    ln -s /usr/bin/* "$tmp/system/"
    rm "$tmp/system/flock"

    SKADIA_TEST_COMMAND_LOG="$tmp/commands.log" PATH="$tmp/bin:$tmp/system" "$tmp/scripts/setup.sh" --quiet > "$tmp/out" 2>&1 \
        || fail "setup ended without flock: $(tail -n 3 "$tmp/out")"

    assert_env "$tmp/.env" "SKADIA_SETUP_STATE" "complete"
    assert_contains "flock not found" "$tmp/out"
    assert_contains "Setup continues without the git hooks" "$tmp/out"
    assert_contains "The git hooks are not active" "$tmp/out"
    [ -z "$(git -C "$tmp" config --get core.hooksPath)" ] || fail "setup changed core.hooksPath without the lock"
}

test_failed_hook_activation_does_not_end_setup() {
    local tmp
    tmp="$(new_hooks_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/bin/git" <<'SH'
#!/usr/bin/env bash
case "$*" in
    *--git-common-dir*) exit 3 ;;
esac
exec /usr/bin/git "$@"
SH
    chmod +x "$tmp/bin/git"

    run_setup "$tmp" || fail "setup ended because of the git hooks: $(tail -n 3 "$tmp/out")"

    assert_env "$tmp/.env" "SKADIA_SETUP_STATE" "complete"
    assert_contains "cannot read common git directory" "$tmp/out"
    assert_contains "Setup continues without the git hooks" "$tmp/out"
}

test_generated_postgres_password_updates_direct_database_url() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN

    run_setup "$tmp"

    if grep -q '^DATABASE_URL=.*skadia_dev_password' "$tmp/.env"; then
        fail "DATABASE_URL still contains the old POSTGRES_PASSWORD placeholder"
    fi
}

test_existing_postgres_cluster_does_not_rotate_placeholder_password() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
POSTGRES_PASSWORD=skadia_dev_password
DATABASE_URL=postgres://skadia:skadia_dev_password@postgres:5432/skadia?sslmode=disable
ENV
    mkdir -p "$tmp/data/postgres/data"

    run_setup "$tmp"

    assert_env "$tmp/.env" "POSTGRES_PASSWORD" "skadia_dev_password"
    assert_env "$tmp/.env" "DATABASE_URL" "postgres://skadia:skadia_dev_password@postgres:5432/skadia?sslmode=disable"
    assert_contains "Leaving POSTGRES_PASSWORD and DATABASE_URL unchanged" "$tmp/out"
}

test_generated_readonly_password_updates_direct_readonly_database_url() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
READONLY_DATABASE_URL=postgres://skadia_readonly:skadia_readonly_password@localhost:5432/skadia?sslmode=disable
ENV

    run_setup "$tmp"

    if grep -q '^READONLY_DATABASE_URL=.*skadia_readonly_password' "$tmp/.env"; then
        fail "READONLY_DATABASE_URL still contains the old READONLY_PASSWORD placeholder"
    fi
}

test_tiles_db_password_generated_on_upgrade_and_kept_afterwards() {
    local tmp
    local first
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    # An installation from before the tile server role: no TILES_DB_PASSWORD key.
    cat > "$tmp/.env" <<'ENV'
POSTGRES_PASSWORD=existing-postgres
READONLY_PASSWORD=existing-readonly
ENV

    run_setup "$tmp"
    assert_env_matches "$tmp/.env" "TILES_DB_PASSWORD" '^[0-9a-f]{32}$'
    assert_env "$tmp/.env" "POSTGRES_PASSWORD" "existing-postgres"
    first="$(grep '^TILES_DB_PASSWORD=' "$tmp/.env")"

    run_setup "$tmp"
    [ "$(grep '^TILES_DB_PASSWORD=' "$tmp/.env")" = "$first" ] || fail "setup.sh replaced an existing TILES_DB_PASSWORD"

    cat >> "$tmp/.env" <<'ENV'
READONLY_DATABASE_URL=postgres://skadia_readonly:existing-postgres@localhost/example
TILES_DATABASE_URL=postgres://skadia_tiles:existing-postgres@localhost/example
ENV
    sed -i 's/^TILES_DB_PASSWORD=.*/TILES_DB_PASSWORD=existing-postgres/' "$tmp/.env"
    sed -i 's/^READONLY_PASSWORD=.*/READONLY_PASSWORD=existing-postgres/' "$tmp/.env"
    run_setup "$tmp"
    assert_env_matches "$tmp/.env" "TILES_DB_PASSWORD" '^[0-9a-f]{32}$'
    assert_env_matches "$tmp/.env" "READONLY_PASSWORD" '^[0-9a-f]{32}$'
    assert_contains "Update READONLY_DATABASE_URL" "$tmp/out"
    assert_contains "Update TILES_DATABASE_URL" "$tmp/out"
    assert_not_contains "existing-postgres" "$tmp/out"
    assert_env "$tmp/.env" "POSTGRES_PASSWORD" "existing-postgres"
}

test_compose_tile_server_uses_tiles_role() {
    local martin_block
    local api_block
    martin_block="$(awk '/^  martin:/{flag=1; next} /^  [a-zA-Z0-9_-]+:/{flag=0} flag' "$ROOT/docker-compose.yml")"
    api_block="$(awk '/^  api:/{flag=1; next} /^  [a-zA-Z0-9_-]+:/{flag=0} flag' "$ROOT/docker-compose.yml")"
    grep -Fq 'READONLY_DATABASE_URL: postgres://skadia_readonly_skadia:' <<<"$api_block" \
        || fail "api does not use this database's readonly role"
    grep -Fq 'DATABASE_URL: postgres://skadia_tiles_skadia:${TILES_DB_PASSWORD:?Run scripts/setup.sh to generate TILES_DB_PASSWORD}@' <<<"$martin_block" \
        || fail "martin does not connect as skadia_tiles"
    grep -Fq 'TILES_DATABASE_URL: postgres://skadia_tiles_skadia:${TILES_DB_PASSWORD:?Run scripts/setup.sh to generate TILES_DB_PASSWORD}@' <<<"$api_block" \
        || fail "api does not receive TILES_DATABASE_URL with the same password as martin"
}

test_compose_tile_server_only_on_internal_tiles_network() {
    local martin_block
    local api_block
    local postgres_block
    local networks_block
    martin_block="$(awk '/^  martin:/{flag=1; next} /^  [a-zA-Z0-9_-]+:/{flag=0} flag' "$ROOT/docker-compose.yml")"
    api_block="$(awk '/^  api:/{flag=1; next} /^  [a-zA-Z0-9_-]+:/{flag=0} flag' "$ROOT/docker-compose.yml")"
    postgres_block="$(awk '/^  postgres:/{flag=1; next} /^  [a-zA-Z0-9_-]+:/{flag=0} flag' "$ROOT/docker-compose.yml")"
    networks_block="$(awk '/^networks:/{flag=1; next} /^[a-zA-Z]/{flag=0} flag' "$ROOT/docker-compose.yml")"

    grep -Eq '^    networks:$' <<<"$martin_block" || fail "martin has no explicit networks list"
    grep -Eq '^      - tiles$' <<<"$martin_block" || fail "martin is not on the tiles network"
    if grep -Eq '^      - default$' <<<"$martin_block"; then
        fail "martin must not join the default network"
    fi
    if grep -Eq '^    (ports|expose):' <<<"$martin_block"; then
        fail "martin must not publish or expose ports"
    fi
    for block in "$api_block" "$postgres_block"; do
        grep -Eq '^      - default$' <<<"$block" || fail "api/postgres lost the default network"
        grep -Eq '^      - tiles$' <<<"$block" || fail "api/postgres are not on the tiles network"
    done
    grep -Eq '^  tiles:$' <<<"$networks_block" || fail "tiles network is not declared"
    grep -Eq '^    internal: true$' <<<"$networks_block" || fail "tiles network is not internal"
    [ "$(grep -c '^      - tiles$' "$ROOT/docker-compose.yml")" = "3" ] \
        || fail "only api, postgres and martin may join the tiles network"
}

test_api_writable_runtime_paths_keep_host_owner_for_keep_id() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN

    run_setup "$tmp"

    grep -Eq 'unshare chown .*data/(library|ml|exports|imports)' "$tmp/commands.log" \
        && fail "setup must not podman-unshare chown fresh API/ML writable paths; keep-id maps the host owner to the container UID"
    [ "$(stat -c '%a' "$tmp/data/library")" = "755" ] || fail "data/library mode is not 755"
    [ "$(stat -c '%a' "$tmp/data/ml")" = "755" ] || fail "data/ml mode is not 755"
    [ "$(stat -c '%a' "$tmp/data/offline-map")" = "755" ] || fail "data/offline-map mode is not 755"
    [ "$(stat -c '%a' "$tmp/data/exports")" = "700" ] || fail "data/exports mode is not 700"
    [ "$(stat -c '%a' "$tmp/data/imports")" = "700" ] || fail "data/imports mode is not 700"
    [ ! -e "$tmp/data/litellm" ] || fail "setup must not create legacy data/litellm directory"
}

test_api_writable_runtime_paths_repair_legacy_podman_subuid_owner() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN

    cat > "$tmp/bin/chmod" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [ "$*" = "0755 ./data/ml" ]; then
    exit 1
fi
exec /usr/bin/chmod "$@"
SH
    chmod +x "$tmp/bin/chmod"

    run_setup "$tmp"

    assert_command_log_contains "unshare chown 0:0 ./data/ml" "$tmp/commands.log"
    assert_command_log_contains "unshare chmod 0755 ./data/ml" "$tmp/commands.log"
    assert_command_log_not_contains "unshare chown 999:999" "$tmp/commands.log"
}

test_database_tuning_uses_env_not_compose_command_override() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_ram_stub_podman "$tmp" "34359738368"

    run_setup "$tmp"

    [ ! -f "$tmp/docker-compose.override.yml" ] || fail "setup created docker-compose.override.yml"
    assert_env "$tmp/.env" "POSTGRES_RANDOM_PAGE_COST" "1.1"
    assert_env "$tmp/.env" "POSTGRES_EFFECTIVE_IO_CONCURRENCY" "200"
    assert_env "$tmp/.env" "POSTGRES_EFFECTIVE_CACHE_SIZE" "4GB"
    assert_env "$tmp/.env" "POSTGRES_MAINTENANCE_WORK_MEM" "512MB"
    assert_contains 'shared_buffers=${POSTGRES_SHARED_BUFFERS:-4GB}' "$ROOT/docker-compose.yml"
    assert_contains 'random_page_cost=${POSTGRES_RANDOM_PAGE_COST:-1.1}' "$ROOT/docker-compose.yml"
    assert_contains 'effective_io_concurrency=${POSTGRES_EFFECTIVE_IO_CONCURRENCY:-200}' "$ROOT/docker-compose.yml"
}

test_env_updates_preserve_secret_metacharacters() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
STORAGE_BACKEND=s3
S3_ENDPOINT=http://garage:3900
# S3_SECRET_KEY=
GARAGE_ACCESS_KEY=skadia-dev-key
GARAGE_SECRET_KEY=abc&def|ghi\jkl
ENV

    run_setup "$tmp"

    assert_env "$tmp/.env" "S3_SECRET_KEY" 'abc&def|ghi\jkl'
}

# The fixture has a private copy of the device tree. Use ordinary files in
# place of character devices, so tests never inspect the host's actual cards.
fake_graphics_card() {
    local tmp="$1" name="renderD$2"
    mkdir -p "$tmp/dev/dri" "$tmp/sys/class/drm/$name/device"
    touch "$tmp/dev/dri/$name"
    chmod "$4" "$tmp/dev/dri/$name"
    echo "$3" > "$tmp/sys/class/drm/$name/device/vendor"
}

test_graphics_new_install_selection_and_repeat() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    fake_graphics_card "$tmp" 128 0x1002 666
    fake_graphics_card "$tmp" 129 0x10de 666
    fake_graphics_card "$tmp" 130 0x8086 666

    run_setup_interactive_input "$tmp" $'\n\n\ny\nn\n\n2\n\n\n\n\n'
    assert_contains "1) AMD /dev/dri/renderD128" "$tmp/out"
    assert_contains "2) Intel /dev/dri/renderD130" "$tmp/out"
    assert_not_contains "renderD129" "$tmp/out"
    assert_env "$tmp/.env" SKADIA_ML_GPU_DEVICE /dev/dri/renderD130
    assert_env "$tmp/.env" SKADIA_ML_GPU_GROUP ""
    run_setup_interactive_input "$tmp" $'\n\n\n\n\n'
    assert_env "$tmp/.env" SKADIA_ML_GPU_DEVICE /dev/dri/renderD130
    run_setup "$tmp"
    assert_env "$tmp/.env" SKADIA_ML_GPU_DEVICE /dev/dri/renderD130
    rm "$tmp/dev/dri/renderD130"
    run_setup "$tmp"
    assert_contains "Switching photo indexing to the CPU" "$tmp/out"
    assert_env "$tmp/.env" SKADIA_ML_GPU_DEVICE ""
    assert_env "$tmp/.env" SKADIA_ML_GPU_GROUP ""
}

test_graphics_upgrade_stays_on_cpu_until_selected() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    write_completed_local_env "$tmp/.env"
    sed -i '/^COMPOSE_PROFILES=/s/$/,ml/' "$tmp/.env"
    fake_graphics_card "$tmp" 128 0x1002 666
    run_setup "$tmp"
    assert_env "$tmp/.env" SKADIA_ML_GPU_DEVICE ""
    run_setup_interactive_input "$tmp" $'\n\n\n\n'
    assert_contains "Photo indexing can use a graphics card" "$tmp/out"
    assert_env "$tmp/.env" SKADIA_ML_GPU_DEVICE ""
    run_setup_interactive_input "$tmp" $'y\n\n\n\n'
    assert_env "$tmp/.env" SKADIA_ML_GPU_DEVICE /dev/dri/renderD128
    run_setup_interactive_input "$tmp" $'n\n\n\n\n'
    assert_env "$tmp/.env" SKADIA_ML_GPU_DEVICE ""
}

test_graphics_group_access_respects_the_runtime() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    enable_fake_docker "$tmp"
    fake_graphics_card "$tmp" 128 0x1002 660
    stub_command "$tmp" stat 'if [[ "$*" == *"/dev/dri/renderD128" ]]; then echo "660 123"; exit; fi'
    printf '%s\n' COMPOSE_PROFILES=ml SKADIA_ML_GPU_DEVICE=/dev/dri/renderD128 > "$tmp/.env"
    run_setup_args "$tmp" --runtime docker --quiet
    assert_env "$tmp/.env" SKADIA_ML_GPU_DEVICE /dev/dri/renderD128
    assert_env "$tmp/.env" SKADIA_ML_GPU_GROUP 123
    assert_contains "Adding device group 123" "$tmp/out"
    stub_command "$tmp" docker 'if [[ "$*" == *OperatingSystem* ]]; then exit 1; fi'
    run_setup_args "$tmp" --runtime docker --quiet
    assert_env "$tmp/.env" SKADIA_ML_GPU_DEVICE /dev/dri/renderD128
    assert_env "$tmp/.env" SKADIA_ML_GPU_GROUP 123
    fake_graphics_card "$tmp" 129 0x8086 666
    stub_command "$tmp" docker 'if [[ "$*" == *OperatingSystem* ]]; then echo "Example Linux [name=seccomp,profile=builtin name=rootless name=cgroupns]"; exit; fi'
    run_setup_args "$tmp" --runtime docker --quiet
    assert_contains "Rootless Docker cannot pass that group" "$tmp/out"
    assert_env "$tmp/.env" SKADIA_ML_GPU_DEVICE ""
    assert_env "$tmp/.env" SKADIA_ML_GPU_GROUP ""
    sed -i 's|^SKADIA_ML_GPU_DEVICE=.*|SKADIA_ML_GPU_DEVICE=/dev/dri/renderD129|' "$tmp/.env"
    run_setup_args "$tmp" --runtime docker --quiet
    assert_env "$tmp/.env" SKADIA_ML_GPU_DEVICE /dev/dri/renderD129
    sed -i 's|^SKADIA_ML_GPU_DEVICE=.*|SKADIA_ML_GPU_DEVICE=/dev/dri/renderD128|' "$tmp/.env"
    stub_command "$tmp" id 'if [ "$1" = -u ]; then echo 1001; exit; fi'
    run_setup_args "$tmp" --runtime podman --quiet
    assert_contains "Rootless Podman cannot pass that group" "$tmp/out"
    assert_env "$tmp/.env" SKADIA_ML_GPU_DEVICE ""
    assert_env "$tmp/.env" SKADIA_ML_GPU_GROUP ""
    assert_file_mode "$tmp/dev/dri/renderD128" 660
}

test_graphics_unsupported_platforms_clear_the_device() {
    local tmp platform
    for platform in WSL2 Darwin MINGW64_NT DockerDesktop; do
        tmp="$(new_fixture)"
        enable_fake_docker "$tmp"
        fake_graphics_card "$tmp" 128 0x8086 666
        case "$platform" in
            WSL2) stub_command "$tmp" grep 'if [[ "$*" == *"microsoft /proc/version" ]]; then exit 0; fi' ;;
            DockerDesktop) stub_command "$tmp" docker 'if [[ "$*" == *OperatingSystem* ]]; then echo "Docker Desktop"; exit; fi' ;;
            *) stub_command "$tmp" uname "echo $platform; exit" ;;
        esac
        write_completed_local_env "$tmp/.env"
        sed -i '/^COMPOSE_PROFILES=/s/$/,ml/' "$tmp/.env"
        printf '%s\n' SKADIA_ML_GPU_DEVICE=/dev/dri/renderD128 SKADIA_ML_GPU_GROUP=123 >> "$tmp/.env"
        run_setup "$tmp"
        assert_contains "Switching photo indexing to the CPU" "$tmp/out"
        assert_env "$tmp/.env" SKADIA_ML_GPU_DEVICE ""
        assert_env "$tmp/.env" SKADIA_ML_GPU_GROUP ""
        run_setup_interactive_input "$tmp" $'\n\n\n'
        assert_not_contains "Photo indexing can use a graphics card" "$tmp/out"
    done
}

test_graphics_core_and_disabled_ml_never_prompt() {
    local tmp profile
    for profile in core full; do
        tmp="$(new_fixture)"
        fake_graphics_card "$tmp" 128 0x1002 666
        write_completed_local_env "$tmp/.env"
        sed -i "s/^SKADIA_DEPLOYMENT_PROFILE=.*/SKADIA_DEPLOYMENT_PROFILE=$profile/" "$tmp/.env"
        run_setup_interactive_input "$tmp" $'\n\n\n'
        assert_not_contains "Photo indexing can use a graphics card" "$tmp/out"
        assert_env "$tmp/.env" SKADIA_ML_GPU_DEVICE ""
    done
}

test_graphics_bad_device_stops_before_changing_env() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    echo 'SKADIA_ML_GPU_DEVICE=/dev/dri/renderD128:/dev/other' > "$tmp/.env"
    if run_setup "$tmp"; then fail "accepted an invalid device"; fi
    assert_contains "SKADIA_ML_GPU_DEVICE must be empty" "$tmp/out"
    assert_env "$tmp/.env" SKADIA_ML_GPU_DEVICE /dev/dri/renderD128:/dev/other
}

test_legacy_torch_template_is_ignored() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    printf 'ML_TORCH_PACKAGE=torch==2.10.0+cpu\r\n' > "$tmp/.env"

    run_setup "$tmp"

    grep -Eq $'^ML_TORCH_PACKAGE=torch==2.10.0[+]cpu\r?$' "$tmp/.env" || fail "legacy value changed"
    assert_contains "The ML service ignores ML_TORCH_* settings" "$tmp/out"
}

test_empty_torch_setting_gives_no_notice() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    printf '%s\n' 'ML_TORCH_PACKAGE=' > "$tmp/.env"

    run_setup "$tmp"

    assert_not_contains "ML_TORCH_" "$tmp/out"
}

test_own_torch_build_is_kept() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    printf '%s\n' 'ML_TORCH_PACKAGE=torch==2.10.0+example' \
        'ML_TORCH_INDEX_URL=https://example.org/whl' > "$tmp/.env"

    run_setup "$tmp"

    assert_env "$tmp/.env" "ML_TORCH_PACKAGE" "torch==2.10.0+example"
    assert_env "$tmp/.env" "ML_TORCH_INDEX_URL" "https://example.org/whl"
    assert_contains "The ML service ignores ML_TORCH_* settings" "$tmp/out"
}

test_timescale_compression_is_admin_managed_not_setup_managed() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN

    run_setup "$tmp"

    assert_not_contains "Enable TimescaleDB compression for activity data?" "$tmp/out"
    assert_contains "TimescaleDB compression is enabled by database migrations and can be changed later in Admin settings." "$tmp/out"
    assert_no_env_key "$tmp/.env" "TIMESCALE_COMPRESSION"
}

test_build_metadata_written_from_git_stub() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN

    cat > "$tmp/bin/git" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
    "rev-parse --is-inside-work-tree")
        exit 0
        ;;
    "rev-parse --short=12 HEAD")
        printf 'abc123def456\n'
        ;;
    "show -s --format=%cI HEAD")
        printf '2026-05-17T09:58:00+00:00\n'
        ;;
    *)
        exit 1
        ;;
esac
SH
    chmod +x "$tmp/bin/git"

    run_setup "$tmp"

    assert_env "$tmp/.env" "SKADIA_GIT_COMMIT" "abc123def456"
    assert_env "$tmp/.env" "SKADIA_GIT_COMMIT_TIME" "2026-05-17T09:58:00+00:00"
    assert_env_matches "$tmp/.env" "SKADIA_BUILD_TIME" '^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}Z$'
    assert_env "$tmp/.env" "SKADIA_CONFIG_VERSION" "1"
}

test_setup_step_numbers_are_unique_and_ordered() {
    setup_text
    local steps
    steps="$(grep -o 'step "Step [0-9][0-9]*:' "$SETUP_TEXT" | awk '{print $3}' | tr -d ':')"
    [ "$steps" = "$(seq 0 18)" ] || fail "setup step sequence is: $(printf '%s' "$steps" | tr '\n' ' ')"
}

test_setup_reads_each_of_its_parts_once() {
    setup_text
}

test_setup_names_a_missing_step_file_before_the_first_step() {
    local tmp
    tmp="$(new_fixture)"
    rm "$tmp/scripts/lib/setup/finish.sh"
    if run_setup "$tmp"; then
        fail "setup ran without one of its files"
    fi
    assert_contains "scripts/lib/setup/finish.sh is missing or not readable" "$tmp/out"
    assert_not_contains "Step 0" "$tmp/out"
    [ ! -e "$tmp/.env" ] || fail "setup wrote .env"
    [ ! -e "$tmp/data" ] || fail "setup created data directories"
}

install_windows_git_bash_stubs() {
    local tmp="$1"
    local fs_type="${2:-ntfs}"

    cat > "$tmp/bin/uname" <<'SH'
#!/usr/bin/env bash
echo "MINGW64_NT-10.0-26200"
SH
    chmod +x "$tmp/bin/uname"

    cat > "$tmp/bin/docker" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
case "$*" in
    "compose version"*)
        echo "5.0.0"
        ;;
    *)
        exit 0
        ;;
esac
SH
    chmod +x "$tmp/bin/docker"

    cat > "$tmp/bin/stat" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [ "$1" = "-f" ]; then
    echo "UNKNOWN (0x3e72eff)"
elif [ "$1" = "-c" ] && [ "${2:-}" = "%a" ]; then
    echo "644"
else
    /usr/bin/stat "$@"
fi
SH
    chmod +x "$tmp/bin/stat"

    cat > "$tmp/bin/df" <<SH
#!/usr/bin/env bash
printf 'Filesystem     Type  1K-blocks Used Available Use%% Mounted on\n'
printf 'D:             %s 1000000 500000 500000 50%% /d\n' "$fs_type"
SH
    chmod +x "$tmp/bin/df"

    cat > "$tmp/bin/id" <<'SH'
#!/usr/bin/env bash
case "${1:-}" in
    -u) echo "197609" ;;
    -g) echo "197121" ;;
    *) /usr/bin/id "$@" ;;
esac
SH
    chmod +x "$tmp/bin/id"

    cat > "$tmp/bin/openssl" <<'SH'
#!/usr/bin/env bash
set -euo pipefail
if [ "${1:-}" = "rand" ] && [ "${2:-}" = "-hex" ]; then
    bytes="${3:-16}"
    head -c "$bytes" /dev/zero | od -v -An -tx1 | tr -d ' \n'
    printf '\r\n'
    exit 0
fi
exit 1
SH
    chmod +x "$tmp/bin/openssl"
}

test_windows_git_bash_setup_handles_ntfs_crlf_and_container_user() {
    local tmp
    local warn_count
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_windows_git_bash_stubs "$tmp" "ntfs"

    run_setup "$tmp" --runtime docker

    assert_env "$tmp/.env" "SKADIA_CONTAINER_RUNTIME" "docker"
    assert_env "$tmp/.env" "SKADIA_CONTAINER_USER" "0:0"
    assert_env_matches "$tmp/.env" "JWT_SECRET" '^[0-9a-f]{64}$'
    assert_env_matches "$tmp/.env" "POSTGRES_PASSWORD" '^[0-9a-f]{32}$'
    assert_env_matches "$tmp/.env" "READONLY_PASSWORD" '^[0-9a-f]{32}$'
    assert_env_matches "$tmp/.env" "TILES_DB_PASSWORD" '^[0-9a-f]{32}$'
    if grep -q $'\r' "$tmp/.env"; then
        fail ".env contains CR characters after Windows Git Bash secret generation"
    fi
    assert_contains "Windows (MINGW64_NT-10.0-26200 / Git Bash) detected." "$tmp/out"
    assert_contains "Filesystem: Windows ntfs detected for SKADIA_DATA_ROOT." "$tmp/out"
    warn_count="$(grep -c "POSIX 0600 is not enforced by Windows filesystems" "$tmp/out" || true)"
    [ "$warn_count" = "1" ] || fail "expected 1 Windows mode warning, got $warn_count"
    assert_contains "MSYS_NO_PATHCONV=1" "$ROOT/scripts/init-garage.sh"
}

test_windows_git_bash_allows_refs_and_rejects_fat32_and_exfat() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_windows_git_bash_stubs "$tmp" "refs"
    run_setup "$tmp" --runtime docker
    assert_contains "Filesystem: Windows refs detected for SKADIA_DATA_ROOT." "$tmp/out"

    for unsafe_fs in fat32 exfat; do
        local tmp_bad
        tmp_bad="$(new_fixture)"
        install_windows_git_bash_stubs "$tmp_bad" "$unsafe_fs"
        if run_setup "$tmp_bad" --runtime docker; then
            rm -rf "$tmp_bad"
            fail "setup accepted unsafe Windows filesystem $unsafe_fs"
        fi
        assert_contains "unsafe filesystem $unsafe_fs" "$tmp_bad/out"
        rm -rf "$tmp_bad"
    done
}

test_linux_rejects_exfat_vfat_and_refs() {
    local unsafe_fs
    for unsafe_fs in exfat vfat refs; do
        local tmp
        tmp="$(new_fixture)"
        cat > "$tmp/bin/stat" <<SH
#!/usr/bin/env bash
set -euo pipefail
if [ "\$1" = "-f" ]; then
    echo "$unsafe_fs"
else
    /usr/bin/stat "\$@"
fi
SH
        chmod +x "$tmp/bin/stat"
        if run_setup "$tmp"; then
            rm -rf "$tmp"
            fail "Linux setup accepted unsafe filesystem $unsafe_fs"
        fi
        assert_contains "unsafe filesystem $unsafe_fs" "$tmp/out"
        rm -rf "$tmp"
    done
}

test_martin_waits_for_healthy_api_in_compose() {
    local martin_block
    martin_block="$(awk '/^  martin:/{flag=1; next} /^  [a-zA-Z0-9_-]+:/{flag=0} flag' "$ROOT/docker-compose.yml")"
    grep -Fq "api:" <<<"$martin_block" || fail "martin does not depend on api in docker-compose.yml"
    grep -Fq "condition: service_healthy" <<<"$martin_block" || fail "martin does not wait for service_healthy"
}

install_ram_stub_podman() {
    local tmp="$1"
    local mem_bytes="$2"
    cat > "$tmp/bin/podman" <<SH
#!/usr/bin/env bash
set -euo pipefail
case "\$*" in
    "compose version"*)
        echo "2.30.0"
        ;;
    "info --format"*)
        echo "$mem_bytes"
        ;;
    "unshare true"*|"unshare chown"*)
        exit 0
        ;;
    *)
        exit 0
        ;;
esac
SH
    chmod +x "$tmp/bin/podman"
}

test_setup_ram_aware_postgres_memory_tiers_for_full_and_core() {
    local case_spec ram_bytes profile want_sb want_ml want_ecs want_mwm
    for case_spec in \
        "4294967296:full:256MB:1536m:768MB:192MB" \
        "8589934592:full:512MB:2g:1GB:256MB" \
        "17179869184:full:2GB:4g:2GB:512MB" \
        "34359738368:full:4GB:8g:4GB:512MB" \
        "4294967296:core:256MB:1g:512MB:128MB" \
        "8589934592:core:512MB:2g:1GB:256MB" \
        "34359738368:core:1GB:2g:1GB:256MB"; do
        IFS=':' read -r ram_bytes profile want_sb want_ml want_ecs want_mwm <<< "$case_spec"
        local tmp
        tmp="$(new_fixture)"
        install_ram_stub_podman "$tmp" "$ram_bytes"
        cat > "$tmp/.env" <<ENV
SKADIA_DEPLOYMENT_PROFILE=$profile
ENV
        chmod 0600 "$tmp/.env"
        run_setup "$tmp"
        assert_env "$tmp/.env" "POSTGRES_SHARED_BUFFERS" "$want_sb"
        assert_env "$tmp/.env" "POSTGRES_MEM_LIMIT" "$want_ml"
        assert_env "$tmp/.env" "POSTGRES_EFFECTIVE_CACHE_SIZE" "$want_ecs"
        assert_env "$tmp/.env" "POSTGRES_MAINTENANCE_WORK_MEM" "$want_mwm"
        rm -rf "$tmp"
    done
}

test_setup_preserves_existing_custom_postgres_memory_settings() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_ram_stub_podman "$tmp" "4294967296"
    cat > "$tmp/.env" <<'ENV'
POSTGRES_SHARED_BUFFERS=768MB
POSTGRES_MEM_LIMIT=3g
ENV
    chmod 0600 "$tmp/.env"

    run_setup "$tmp"

    assert_env "$tmp/.env" "POSTGRES_SHARED_BUFFERS" "768MB"
    assert_env "$tmp/.env" "POSTGRES_MEM_LIMIT" "3g"
    assert_contains "PostgreSQL memory limits (shared_buffers=768MB, mem_limit=3g) — already configured, skipping." "$tmp/out"
}

test_reconfigure_keeps_own_database_values() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_ram_stub_podman "$tmp" 17179869184
    write_completed_local_env "$tmp/.env"
    sed -i 's/^\(POSTGRES_RANDOM_PAGE_COST\)=.*/\1=1.5/; s/^\(POSTGRES_EFFECTIVE_CACHE_SIZE\)=.*/\1=3GB/; s/^\(POSTGRES_SHARED_BUFFERS\)=.*/\1=768MB/; s/^\(POSTGRES_MEM_LIMIT\)=.*/\1=3g/' "$tmp/.env"
    grep '^POSTGRES_.*=.*[0-9]' "$tmp/.env" > "$tmp/before"

    # Reconfigure: mode, DB type Enter, profile, ML n, LLM n, storage, SMTP skip,
    # registration, admin skip.
    run_setup_interactive_input "$tmp" $'\n\n\nn\nn\n\n2\n\n2\n' --reconfigure
    ! grep -vxFf "$tmp/.env" "$tmp/before" || fail "Enter changed these database values"

    # Another disk type replaces its four values within the kept limit.
    run_setup_interactive_input "$tmp" $'\n2\n\nn\nn\n\n2\n\n2\n' --reconfigure
    assert_env "$tmp/.env" "POSTGRES_RANDOM_PAGE_COST" "4.0"
    assert_env "$tmp/.env" "POSTGRES_EFFECTIVE_CACHE_SIZE" "1536MB"
    assert_env "$tmp/.env" "POSTGRES_SHARED_BUFFERS" "768MB"
    assert_env "$tmp/.env" "POSTGRES_MEM_LIMIT" "3g"
}

test_new_database_values_fit_the_kept_memory_limit() {
    local tmp limit want_sb want_ecs want_mwm
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_ram_stub_podman "$tmp" 17179869184
    while read -r limit want_sb want_ecs want_mwm; do
        printf '%s\n' "POSTGRES_MEM_LIMIT=$limit" POSTGRES_RANDOM_PAGE_COST=4.0 > "$tmp/.env"
        run_setup "$tmp"
        assert_env "$tmp/.env" "POSTGRES_MEM_LIMIT" "$limit"
        assert_env "$tmp/.env" "POSTGRES_SHARED_BUFFERS" "$want_sb"
        assert_env "$tmp/.env" "POSTGRES_EFFECTIVE_IO_CONCURRENCY" "2"
        assert_env "$tmp/.env" "POSTGRES_EFFECTIVE_CACHE_SIZE" "$want_ecs"
        assert_env "$tmp/.env" "POSTGRES_MAINTENANCE_WORK_MEM" "$want_mwm"
    done <<'TXT'
1g 512MB 512MB 128MB
1610612736 768MB 768MB 192MB
2GiB 1GB 1GB 256MB
many 512MB 512MB 128MB
TXT
    assert_contains "Setup cannot tell how much memory POSTGRES_MEM_LIMIT=many allows" "$tmp/out"
}

test_interactive_port_collision_offers_fallback_and_updates_urls() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/bin/ss" <<'SH'
#!/usr/bin/env bash
printf 'LISTEN 0 128 127.0.0.1:8080 0.0.0.0:*\n'
SH
    chmod +x "$tmp/bin/ss"
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_MODE=compose-local
SKADIA_DEPLOYMENT_PROFILE=full
SKADIA_STORAGE_MODE=local
STORAGE_BACKEND=local
COMPOSE_PROFILES=full-local-data
POSTGRES_RANDOM_PAGE_COST=1.1
POSTGRES_EFFECTIVE_IO_CONCURRENCY=200
POSTGRES_EFFECTIVE_CACHE_SIZE=4GB
POSTGRES_MAINTENANCE_WORK_MEM=512MB
POSTGRES_SHARED_BUFFERS=2GB
POSTGRES_MEM_LIMIT=4g
REGISTRATION_MODE=invite
JWT_SECRET=existing-jwt
OAUTH_ENCRYPTION_KEY=existing-oauth
SKADIA_APP_PORT=8080
ENV
    chmod 0600 "$tmp/.env"

    # Interactive answers: SMTP (2), Admin (2), Port fallback (Enter -> accept 8088)
    run_setup_interactive_input "$tmp" $'2\n2\n\n'

    assert_env "$tmp/.env" "SKADIA_APP_PORT" "8088"
    assert_env "$tmp/.env" "APP_URL" "http://localhost:8088"
    assert_env "$tmp/.env" "FRONTEND_URL" "http://localhost:8088"
    assert_contains "Updated SKADIA_APP_PORT to 8088." "$tmp/out"
    assert_contains "Ports 8088 are free." "$tmp/out"
    assert_contains "http://localhost:8088" "$tmp/out"
}

test_quiet_port_collision_warns_without_changing_port() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/bin/ss" <<'SH'
#!/usr/bin/env bash
printf 'LISTEN 0 128 127.0.0.1:8080 0.0.0.0:*\n'
SH
    chmod +x "$tmp/bin/ss"

    run_setup "$tmp"

    assert_env "$tmp/.env" "SKADIA_APP_PORT" "8080"
    assert_env "$tmp/.env" "APP_URL" "http://localhost:8080"
    assert_contains "Port 8080 is already in use" "$tmp/out"
}

test_rerun_preserves_custom_app_port_in_compose_local_urls() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_APP_PORT=8088
ENV
    chmod 0600 "$tmp/.env"

    run_setup "$tmp"

    assert_env "$tmp/.env" "SKADIA_APP_PORT" "8088"
    assert_env "$tmp/.env" "APP_URL" "http://localhost:8088"
    assert_env "$tmp/.env" "FRONTEND_URL" "http://localhost:8088"
    assert_contains "Ports 8088 are free." "$tmp/out"
}

test_windows_netstat_port_check_is_locale_independent() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/bin/uname" <<'SH'
#!/usr/bin/env bash
echo "MINGW64_NT-10.0-26200"
SH
    chmod +x "$tmp/bin/uname"
    cat > "$tmp/bin/netstat" <<'SH'
#!/usr/bin/env bash
printf '  Proto  Lokale Adresse         Remoteadresse          Status           PID\r\n'
printf '  TCP    0.0.0.0:8080           0.0.0.0:0              ABHOEREN         1234\r\n'
SH
    chmod +x "$tmp/bin/netstat"

    run_setup "$tmp"

    assert_contains "Port 8080 is already in use" "$tmp/out"

    local tmp6
    tmp6="$(new_fixture)"
    cat > "$tmp6/bin/uname" <<'SH'
#!/usr/bin/env bash
echo "MINGW64_NT-10.0-26200"
SH
    chmod +x "$tmp6/bin/uname"
    cat > "$tmp6/bin/netstat" <<'SH'
#!/usr/bin/env bash
printf '  Proto  Lokale Adresse         Remoteadresse          Status           PID\r\n'
printf '  TCP    [::]:8080              [::]:0                 ABHOEREN         1234\r\n'
SH
    chmod +x "$tmp6/bin/netstat"

    run_setup "$tmp6"

    assert_contains "Port 8080 is already in use" "$tmp6/out"
    rm -rf "$tmp6"
}

# Baseline .env for an already completed compose-local full install; interactive
# runs against it only reach SMTP, registration (when unset), admin, and ports.
write_completed_local_env() {
    local file="$1"
    cat > "$file" <<'ENV'
SKADIA_DEPLOYMENT_MODE=compose-local
SKADIA_DEPLOYMENT_PROFILE=full
SKADIA_STORAGE_MODE=local
STORAGE_BACKEND=local
COMPOSE_PROFILES=full-local-data
POSTGRES_RANDOM_PAGE_COST=1.1
POSTGRES_EFFECTIVE_IO_CONCURRENCY=200
POSTGRES_EFFECTIVE_CACHE_SIZE=4GB
POSTGRES_MAINTENANCE_WORK_MEM=512MB
POSTGRES_SHARED_BUFFERS=2GB
POSTGRES_MEM_LIMIT=4g
JWT_SECRET=existing-jwt
OAUTH_ENCRYPTION_KEY=existing-oauth
SKADIA_APP_PORT=8080
ENV
    chmod 0600 "$file"
}

# Runs $3 before the command $2 of the fixture $1.
stub_command() {
    local dir="$1/bin" name="$2" real
    if [ -e "$dir/$name" ] && ! grep -q '^# stub_command$' "$dir/$name"; then mv "$dir/$name" "$dir/real-$name"; fi
    real="$dir/real-$name"
    [ -e "$real" ] || real="$(command -v "$name")"
    printf '#!/usr/bin/env bash\n# stub_command\n%s\nexec "%s" "$@"\n' "$3" "$real" > "$dir/$name"
    chmod +x "$dir/$name"
}

# Prints mode and content of the files setup installs, to compare two states.
setup_files_snapshot() {
    local file
    for file in .env garage/garage.toml traefik/dynamic/redirect.yml; do
        if [ -e "$1/$file" ]; then
            echo "== $file $(stat -c '%a' "$1/$file")"
            cat "$1/$file"
        else
            echo "== $file absent"
        fi
    done
}

assert_no_setup_leftovers() {
    [ -z "$(find "$1" -name '.env.setup.*' -o -name '.*.tmp.*')" ] || fail "leftovers: $(find "$1" -name '.*')"
}

# Compares the next steps after "Review .env" with stdin and their numbers with
# 2, 3, 4 ...
assert_next_steps() {
    local want
    want="$(awk '{ printf "    %d. %s\n", NR + 1, $0 }')"
    diff <(printf '%s\n' "$want") <(sed -n '/Review .env for/,/^$/p' "$1/out" | sed '1d;$d') || fail "unexpected next steps"
}

assert_setup_changed_nothing() {
    setup_files_snapshot "$1" > "$1/after"
    diff "$1/before" "$1/after" || fail "an unfinished setup run changed its files"
    assert_no_setup_leftovers "$1"
}

# Runs setup with the answers $2 and further arguments, ends stdin at the next
# question and checks that no question up to there found a changed file.
abort_setup_at_last_question() {
    local tmp="$1"
    local input="$2"
    shift 2
    setup_files_snapshot "$tmp" > "$tmp/before"
    {
        declare -f setup_files_snapshot
        cat <<'SH'
if [[ "$0" == */scripts/setup.sh ]]; then
    read() {
        if [[ "$1" == -*p ]]; then
            printf '%s\n' "$2" >> "$SETUP_TEST_DIR/asked"
            setup_files_snapshot "$SETUP_TEST_DIR" | diff "$SETUP_TEST_DIR/before" - > /dev/null \
                || printf '%s\n' "$2" >> "$SETUP_TEST_DIR/changed"
        fi
        builtin read "$@"
    }
fi
SH
    } > "$tmp/hook.sh"
    if SETUP_TEST_DIR="$tmp" BASH_ENV="$tmp/hook.sh" run_setup_interactive_input "$tmp" "$input" "$@"; then
        fail "setup finished although an answer was missing"
    fi
    [ ! -e "$tmp/changed" ] || fail "files changed before: $(cat "$tmp/changed")"
    [ "$(wc -l < "$tmp/asked")" -eq "$(($(wc -l <<<"$input")))" ] || fail "unexpected questions: $(cat "$tmp/asked")"
    assert_setup_changed_nothing "$tmp"
}

test_aborted_first_install_leaves_no_files() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_fake_init_garage "$tmp"

    # HTTPS server with Garage, SMTP and admin account; stops when the admin
    # password has to be repeated.
    abort_setup_at_last_question "$tmp" $'2\n1\nskadia.example.invalid\nops@example.invalid\n1\n1\nn\nn\n2\n1\nmail.example.invalid\n\nuser\nmailpass1\nfrom@example.invalid\n1\n1\n1\nadmin_1\nadmin@example.invalid\nlong-password-1\n'

    assert_contains "Confirm password" "$tmp/asked"
    [ ! -e "$tmp/.env" ] || fail "an aborted first install left .env"
}

test_aborted_reconfigure_keeps_the_finished_install() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_fake_init_garage "$tmp"
    printf '#!/usr/bin/env bash\necho "LISTEN 0 128 127.0.0.1:8080 0.0.0.0:*"\n' > "$tmp/bin/ss"
    write_completed_local_env "$tmp/.env"
    sed 's/^SKADIA_DEPLOYMENT_MODE=.*/SKADIA_DEPLOYMENT_MODE=compose-server/; s/^SKADIA_STORAGE_MODE=.*/SKADIA_STORAGE_MODE=s3-local-garage/; s/^STORAGE_BACKEND=.*/STORAGE_BACKEND=s3/' \
        "$tmp/.env" > "$tmp/new" && mv "$tmp/new" "$tmp/.env"
    cat >> "$tmp/.env" <<'ENV'
SKADIA_SERVER_TLS_MODE=letsencrypt
DOMAIN=skadia.example.invalid
ACME_EMAIL=ops@example.invalid
REGISTRATION_MODE=invite
S3_ENDPOINT=http://garage:3900
S3_ACCESS_KEY=old-access
S3_SECRET_KEY=old-secret
SKADIA_SETUP_STATE=complete
ENV
    printf 'edited = true\n' > "$tmp/garage/garage.toml"
    mkdir -p "$tmp/traefik/dynamic"
    printf '# Generated by scripts/setup.sh.\n' > "$tmp/traefik/dynamic/redirect.yml"
    # Not even a mode changes before the run is complete.
    chmod 0644 "$tmp/.env" "$tmp/garage/garage.toml"

    # Own proxy, external S3, open registration changed to approval; stops at
    # the question for another port.
    SKADIA_TEST_KEEP_ENV_MODE=true abort_setup_at_last_question "$tmp" $'2\n3\n\ny\n\n10.0.0.6\n\n\nn\nn\n3\nhttps://s3.example.invalid\neu-test-1\n\n\n\n\n\nnew-access\nnew-secret\n2\n2\ny\n2\n' --reconfigure
    assert_contains "Use alternative host port" "$tmp/asked"
    assert_contains "The input ended before all questions were answered." "$tmp/out"

    # The next run takes .env as the finished install it still is.
    SKADIA_TEST_KEEP_ENV_MODE=true run_setup_interactive_input "$tmp" $'2\n2\nkeep\nn\n'
    assert_not_contains "did not finish" "$tmp/out"
    assert_contains "Storage (s3-local-garage / backend s3) — already configured" "$tmp/out"
    assert_env "$tmp/.env" "S3_SECRET_KEY" "old-secret"
    assert_file_mode "$tmp/.env" 600
    [ "$(< "$tmp/garage/garage.toml")" = "edited = true" ] || fail "an edited garage.toml was changed"
    assert_file_mode "$tmp/garage/garage.toml" 600
}

test_storage_switch_replaces_all_files_at_the_end() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_fake_init_garage "$tmp"
    printf 'printf "state=%%s toml=%%s\\n" "$(grep ^SKADIA_SETUP_STATE .env)" "$(cat garage/garage.toml)" >> "$SKADIA_TEST_COMMAND_LOG"\n' >> "$tmp/scripts/init-garage.sh"
    write_completed_local_env "$tmp/.env"
    printf 'GARAGE_RPC_SECRET=current-rpc\nGARAGE_ADMIN_TOKEN=current-token\n' >> "$tmp/.env"
    printf 'rpc_secret = "old-rpc"\nadmin_token = "old-token"\n' > "$tmp/garage/garage.toml"
    mkdir -p "$tmp/traefik/dynamic"
    printf '# Generated by scripts/setup.sh.\n' > "$tmp/traefik/dynamic/redirect.yml"
    stub_command "$tmp" podman 'case "$*" in *" config") cp "$3" checked.env ;; esac'
    local answers=$'\n\n\nn\nn\n2\n2\n\n'

    abort_setup_at_last_question "$tmp" "$answers" --reconfigure

    run_setup_interactive_input "$tmp" "$answers"$'2\ny\n' --reconfigure
    assert_env "$tmp/.env" "STORAGE_BACKEND" "s3"
    assert_file_mode "$tmp/.env" 600
    assert_file_mode "$tmp/garage/garage.toml" 600
    [ ! -e "$tmp/traefik/dynamic/redirect.yml" ] || fail "the redirect of the HTTPS proxy was kept"
    assert_no_setup_leftovers "$tmp"
    # Compose checked exactly the new .env; Garage starts with the finished files.
    cmp "$tmp/checked.env" "$tmp/.env" || fail ".env is not the file Compose checked"
    assert_command_log_contains 'state=SKADIA_SETUP_STATE=complete toml=rpc_secret = "current-rpc"' "$tmp/commands.log"
}

# Runs setup in $1 in its own process group and sends it the signal $2 when its
# output contains $3. Setup gets the answers $4. Prints the exit status.
signal_setup() {
    local tmp="$1" signal="$2" text="$3" answers="${4:-}"
    local pid i status=0
    [ -p "$tmp/stdin" ] || mkfifo "$tmp/stdin"
    : > "$tmp/out"
    set -m
    SKADIA_TEST_COMMAND_LOG="$tmp/commands.log" PATH="$tmp/bin:$PATH" "$tmp/scripts/setup.sh" < "$tmp/stdin" > "$tmp/out" 2>&1 &
    pid=$!
    set +m
    exec 7> "$tmp/stdin"
    printf '%s' "$answers" >&7
    for ((i = 0; i < 300; i++)); do
        ! grep -Fq "$text" "$tmp/out" || break
        sleep 0.1
    done
    if [ "$i" -eq 300 ]; then
        signal=KILL
        echo -n "setup never printed '$text', "
    fi
    sleep 0.2
    kill -s "$signal" -- "-$pid" 2>/dev/null || true
    wait "$pid" || status=$?
    exec 7>&-
    echo "$status"
}

test_signals_end_setup_without_changes() {
    local tmp status
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    write_completed_local_env "$tmp/.env"
    printf 'REGISTRATION_MODE=invite\n' >> "$tmp/.env"
    setup_files_snapshot "$tmp" > "$tmp/before"

    status="$(signal_setup "$tmp" INT "2) Skip (configure later)")"
    [ "$status" = 130 ] || fail "SIGINT at a question: exit $status"
    assert_setup_changed_nothing "$tmp"

    status="$(signal_setup "$tmp" TERM "2) Skip (configure later)")"
    [ "$status" = 143 ] || fail "SIGTERM at a question: exit $status"
    assert_setup_changed_nothing "$tmp"

    # The render check discards stdout only.
    stub_command "$tmp" podman 'case "$*" in *" config") echo checking >&2; exec sleep 60 ;; esac'
    status="$(signal_setup "$tmp" INT "checking" $'2\n2\n')"
    [ "$status" = 130 ] || fail "SIGINT while a command runs: exit $status"
    assert_contains "Setup did not finish. .env, garage/garage.toml and the HTTPS redirect were not changed." "$tmp/out"
    assert_setup_changed_nothing "$tmp"
}

test_failure_before_the_replacement_changes_nothing() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_fake_init_garage "$tmp"
    printf '%s\n' SKADIA_STORAGE_MODE=s3-local-garage SKADIA_DEPLOYMENT_MODE=compose-server DOMAIN=skadia.example.invalid \
        'DATABASE_URL="postgres://skadia:skadia_dev_password@db/skadia"' > "$tmp/.env"
    chmod 0600 "$tmp/.env"
    printf 'edited = true\n' > "$tmp/garage/garage.toml"
    chmod 0644 "$tmp/garage/garage.toml"
    setup_files_snapshot "$tmp" > "$tmp/before"
    if run_setup "$tmp"; then fail "quiet setup accepted a public garage.toml"; fi
    assert_contains "garage/garage.toml permissions are 644; expected 600." "$tmp/out"
    assert_setup_changed_nothing "$tmp"

    chmod 0600 "$tmp/garage/garage.toml"
    setup_files_snapshot "$tmp" > "$tmp/before"
    stub_command "$tmp" mv 'if grep -q "^DATABASE_URL=" "${@: -2:1}" && ! grep -q skadia_dev_password "${@: -2:1}"; then exit 1; fi'
    if run_setup "$tmp"; then fail "setup went on although DATABASE_URL was not written"; fi
    assert_not_contains "POSTGRES_PASSWORD generated" "$tmp/out"
    assert_setup_changed_nothing "$tmp"
    stub_command "$tmp" mv ''

    stub_command "$tmp" podman 'case "$*" in *" config") exit 1 ;; esac'
    if run_setup "$tmp"; then fail "setup finished without a valid Compose configuration"; fi
    assert_contains "Compose configuration did not render" "$tmp/out"
    assert_setup_changed_nothing "$tmp"

    # Someone else edits .env while setup runs: an edit they undo has no
    # effect, any other one stays, also a blank line at the end.
    stub_command "$tmp" podman 'case "$*" in
        "compose version") cp .env undo; echo "TEMPORARY=1" >> .env ;;
        *" config") cat undo > .env; echo >> .env ;;
    esac'
    if run_setup "$tmp"; then fail "setup overwrote a blank line added while it ran"; fi
    assert_contains ".env was changed while setup was running" "$tmp/out"
    assert_not_contains "TEMPORARY" "$tmp/.env"
    sed '$d' "$tmp/.env" > "$tmp/new" && cat "$tmp/new" > "$tmp/.env"
    assert_setup_changed_nothing "$tmp"
    stub_command "$tmp" podman 'case "$*" in "compose version") grep -q OTHER .env || echo "OTHER=1" >> .env ;; esac'
    if run_setup "$tmp"; then fail "setup overwrote a change made while it ran"; fi
    assert_contains ".env was changed while setup was running" "$tmp/out"
    sed '/^DATABASE_URL/a OTHER=1' "$tmp/before" > "$tmp/new" && mv "$tmp/new" "$tmp/before"
    assert_setup_changed_nothing "$tmp"
}

test_files_that_cannot_be_put_in_place_stop_setup() {
    local tmp file
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_fake_init_garage "$tmp"
    printf '%s\n' SKADIA_STORAGE_MODE=s3-local-garage SKADIA_DEPLOYMENT_MODE=compose-server DOMAIN=skadia.example.invalid \
        ACME_EMAIL=ops@example.invalid > "$tmp/.env"
    if [ "$(id -u)" != 0 ]; then
        mkdir -p "$tmp/traefik/dynamic"
        printf 'own: true\n' > "$tmp/traefik/dynamic/redirect.yml"
        chmod 0444 "$tmp/traefik/dynamic/redirect.yml"
        chmod 0600 "$tmp/.env"
        setup_files_snapshot "$tmp" > "$tmp/before"
        if run_setup "$tmp"; then fail "setup replaced a read-only redirect.yml"; fi
        assert_contains "Cannot write traefik/dynamic/redirect.yml. .env was not changed" "$tmp/out"
        assert_setup_changed_nothing "$tmp"
        chmod 0644 "$tmp/traefik/dynamic/redirect.yml"
    fi

    # A garage.toml someone writes while setup runs is theirs.
    stub_command "$tmp" podman 'case "$*" in *" config") (umask 077; echo "own = true" > garage/garage.toml) ;; esac'
    run_setup "$tmp"
    assert_contains "own = true" "$tmp/garage/garage.toml"
    stub_command "$tmp" podman ''
    rm "$tmp/garage/garage.toml"

    if [ "$(id -u)" != 0 ]; then
        cp "$tmp/.env" "$tmp/https"
        sed 's/^SKADIA_DEPLOYMENT_MODE=.*/SKADIA_DEPLOYMENT_MODE=compose-local/' "$tmp/https" > "$tmp/.env"
        chmod 0555 "$tmp/traefik/dynamic"
        setup_files_snapshot "$tmp" > "$tmp/before"
        if run_setup "$tmp"; then chmod 0755 "$tmp/traefik/dynamic"; fail "setup left a redirect it had to remove"; fi
        chmod 0755 "$tmp/traefik/dynamic"
        assert_contains "Cannot write traefik/dynamic/redirect.yml. .env was not changed" "$tmp/out"
        assert_setup_changed_nothing "$tmp"
        cat "$tmp/https" > "$tmp/.env"
    fi

    stub_command "$tmp" mv 'if [ "${!#}" = garage/garage.toml ]; then exit 1; fi'
    if run_setup_args "$tmp" --quiet --init-garage; then fail "setup ignored a failed rename"; fi
    assert_contains ".env is already updated, but garage/garage.toml" "$tmp/out"
    assert_command_log_not_contains "init-garage" "$tmp/commands.log"
    assert_no_setup_leftovers "$tmp"

    # The next run brings the missing files up to date.
    stub_command "$tmp" mv ''
    run_setup "$tmp"
    assert_contains "rpc_secret = \"$(sed -n 's/^GARAGE_RPC_SECRET=//p' "$tmp/.env")\"" "$tmp/garage/garage.toml"
    assert_contains "https-redirect" "$tmp/traefik/dynamic/redirect.yml"

    # Links are refused as before, and their target keeps its mode.
    for file in garage/garage.toml .env; do
        mv "$tmp/$file" "$tmp/own"
        ln -s "$tmp/own" "$tmp/$file"
        chmod 0600 "$tmp/own"
        if run_setup "$tmp"; then
            fail "setup accepted a link as $file"
        fi
        assert_contains "$file permissions are" "$tmp/out"
        assert_file_mode "$tmp/own" 600
        [ -L "$tmp/$file" ] || fail "the link $file was replaced"
        mv "$tmp/own" "$tmp/$file"
    done
}

test_unfinished_env_of_an_earlier_version_reasks_install_decisions() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN

    # An aborted run used to leave .env like this.
    sed 's/^SKADIA_DEPLOYMENT_MODE=.*/SKADIA_DEPLOYMENT_MODE=compose-server/; s/^JWT_SECRET=.*/JWT_SECRET=existing-jwt/; s/^# SKADIA_SETUP_STATE=.*/SKADIA_SETUP_STATE=incomplete/' \
        "$tmp/.env.example" > "$tmp/.env"
    assert_env "$tmp/.env" "SKADIA_SETUP_STATE" "incomplete"

    # Answers: mode 1 (the default is the aborted run's choice), DB storage
    # type, profile, ML (default), local LLM (default), storage, SMTP,
    # registration, admin.
    run_setup_interactive_input "$tmp" $'1\n\n\n\n\n\n\n\n\n'

    assert_contains "The previous setup run did not finish" "$tmp/out"
    assert_contains "Deployment mode:" "$tmp/out"
    assert_contains "Optional services for the Full profile:" "$tmp/out"
    assert_contains "What storage backend do you want to use" "$tmp/out"
    assert_contains "Registration mode:" "$tmp/out"
    assert_not_contains "Deployment mode (compose-server) — already configured" "$tmp/out"
    assert_not_contains "Deployment profile (full) — already configured" "$tmp/out"
    assert_not_contains "Storage (local / backend local) — already configured" "$tmp/out"
    assert_not_contains "Registration mode (invite) — already configured" "$tmp/out"
    assert_not_contains "Storage backend changed" "$tmp/out"
    assert_env "$tmp/.env" "SKADIA_DEPLOYMENT_MODE" "compose-local"
    assert_env "$tmp/.env" "COMPOSE_PROFILES" "full-local-data,ml,llm"
    assert_env "$tmp/.env" "SKADIA_SETUP_STATE" "complete"
    assert_env "$tmp/.env" "JWT_SECRET" "existing-jwt"
}

test_quiet_fresh_setup_marks_complete_without_optional_services() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN

    run_setup "$tmp"

    assert_env "$tmp/.env" "SKADIA_SETUP_STATE" "complete"
    assert_env "$tmp/.env" "COMPOSE_PROFILES" "full-local-data"
}

test_interactive_admin_requires_email_and_valid_credentials() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    write_completed_local_env "$tmp/.env"
    printf 'REGISTRATION_MODE=invite\n' >> "$tmp/.env"

    # SMTP skip, admin create, invalid then valid username, invalid then valid
    # email, too-short password, then matching valid password.
    run_setup_interactive_input "$tmp" $'2\n1\nab\nadmin_one\nnot-an-email\nAdmin@example.org\nshort\nlongpassword1\nlongpassword1\n'

    assert_env "$tmp/.env" "BOOTSTRAP_ADMIN_USER" "admin_one"
    assert_env "$tmp/.env" "BOOTSTRAP_ADMIN_EMAIL" "admin@example.org"
    assert_env "$tmp/.env" "BOOTSTRAP_ADMIN_PASSWORD" "longpassword1"
    assert_contains "Invalid username" "$tmp/out"
    assert_contains "Enter a valid email address" "$tmp/out"
    assert_contains "Password must be at least 10 characters" "$tmp/out"
    assert_contains "sign in with admin@example.org" "$tmp/out"
    assert_contains "login with admin@example.org (username admin_one)" "$tmp/out"
    [ "$(grep -c '^BOOTSTRAP_ADMIN_USER=' "$tmp/.env")" = "1" ] || fail "BOOTSTRAP_ADMIN_USER duplicated"
}

test_existing_bootstrap_user_without_email_warns() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
BOOTSTRAP_ADMIN_USER=admin
BOOTSTRAP_ADMIN_PASSWORD=longpassword1
ENV

    run_setup "$tmp"

    assert_contains "BOOTSTRAP_ADMIN_USER is set without BOOTSTRAP_ADMIN_EMAIL" "$tmp/out"
    assert_contains "the API will refuse to start" "$tmp/out"
    assert_contains "incomplete: BOOTSTRAP_ADMIN_EMAIL missing" "$tmp/out"
}

test_existing_install_explains_earlier_bootstrap_login() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    mkdir -p "$tmp/data/postgres/base"
    cat > "$tmp/.env" <<'ENV'
BOOTSTRAP_ADMIN_USER=admin
POSTGRES_PASSWORD=existing-postgres-password
ENV

    run_setup "$tmp"

    assert_contains "signs in with admin@localhost" "$tmp/out"
    assert_not_contains "the API will refuse to start" "$tmp/out"
}

test_invalid_bootstrap_password_is_reported() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
BOOTSTRAP_ADMIN_USER=admin
BOOTSTRAP_ADMIN_EMAIL=owner@example.org
BOOTSTRAP_ADMIN_PASSWORD=short
ENV

    run_setup "$tmp"

    assert_contains "Bootstrap admin settings are invalid: Password must be at least 10 characters." "$tmp/out"
    assert_contains "invalid: fix BOOTSTRAP_ADMIN_* in .env" "$tmp/out"
}

test_env_value_and_admin_validation_helpers() {
    setup_text
    local fn
    fn="$(mktemp)"
    trap 'rm -f "$fn"' RETURN
    sed -n '/^ascii_matches() (/,/^)/p; /^byte_length() (/,/^)/p; /^env_value_safe() {/,/^}/p; /^admin_email_valid() {/,/^}/p; /^admin_username_valid() {/,/^}/p' "$SETUP_TEXT" > "$fn"
    (
        # shellcheck disable=SC1090
        source "$fn"
        env_value_safe 'correct-horse-battery' || fail "safe value rejected"
        for bad in 'pa$$word1234' 'abc #defghijk' "it's-a-secret" ' leading-space' 'back\slash12'; do
            if env_value_safe "$bad"; then fail "unsafe value accepted: $bad"; fi
        done
        admin_email_valid 'jane.doe@example.org' || fail "valid email rejected"
        for bad in 'a..b@example.org' 'a,b@example.org' 'admin@example.org.' 'admin@'; do
            if admin_email_valid "$bad"; then fail "invalid email accepted: $bad"; fi
        done
        admin_username_valid 'admin_1' || fail "valid username rejected"
        if LC_ALL=C.UTF-8 admin_username_valid $'\xc3\x84dmin'; then fail "non-ASCII username accepted"; fi
    )
}

test_compose_server_upgrade_infers_lan_http() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_MODE=compose-server
DOMAIN=skadia.example.invalid
TRAEFIK_TLS_ENABLED=false
COMPOSE_PROFILES=full-local-data,proxy
ENV

    run_setup "$tmp"

    assert_contains "detected 'lan-http'" "$tmp/out"
    assert_env "$tmp/.env" "SKADIA_SERVER_TLS_MODE" "lan-http"
    assert_env "$tmp/.env" "TRAEFIK_TLS_ENABLED" "false"
    assert_env "$tmp/.env" "APP_URL" "http://skadia.example.invalid"
}

test_quiet_tls_mode_from_environment() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_MODE=compose-server
DOMAIN=skadia.example.invalid
ENV

    SKADIA_SERVER_TLS_MODE=external-proxy run_setup "$tmp"

    assert_env "$tmp/.env" "SKADIA_SERVER_TLS_MODE" "external-proxy"
    assert_env "$tmp/.env" "COMPOSE_PROFILES" "full-local-data"
}

test_external_proxy_prompts_on_fresh_example_env() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN

    # mode 2, access mode 3, domain, HTTPS no, bind, invalid CIDR, valid CIDR,
    # then Enter for DB type, profile, ML, LLM, storage, SMTP, registration, admin.
    run_setup_interactive_input "$tmp" $'2\n3\nproxy.example.invalid\nn\n0.0.0.0\n10.0.0.5/0\n10.0.0.5\n\n\nn\nn\n\n\n\n\n'

    assert_env "$tmp/.env" "SKADIA_SERVER_TLS_MODE" "external-proxy"
    assert_env "$tmp/.env" "SKADIA_APP_BIND" "0.0.0.0"
    assert_env "$tmp/.env" "TRUSTED_PROXY_CIDRS" "10.0.0.5"
    assert_env "$tmp/.env" "APP_URL" "http://proxy.example.invalid"
    assert_contains "Enter IPs or CIDRs" "$tmp/out"
    assert_contains "usually bypass host firewall rules" "$tmp/out"
    assert_not_contains "The previous setup run did not finish" "$tmp/out"
    assert_env "$tmp/.env" "SKADIA_SETUP_STATE" "complete"
}

test_quiet_garage_init_failure_exits_nonzero() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_fake_init_garage "$tmp"
    printf 'exit 1\n' >> "$tmp/scripts/init-garage.sh"
    cat > "$tmp/.env" <<'ENV'
SKADIA_STORAGE_MODE=s3-local-garage
ENV

    if run_setup_args "$tmp" --quiet --init-garage; then
        fail "quiet setup ignored a failed Garage initialization"
    fi
    assert_contains "Garage initialization failed" "$tmp/out"
}

test_open_registration_without_smtp_offers_approval_mode() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    write_completed_local_env "$tmp/.env"

    # SMTP skip, registration open (2), accept switch to approval (Enter), admin skip.
    run_setup_interactive_input "$tmp" $'2\n2\n\n\n'

    assert_env "$tmp/.env" "REGISTRATION_MODE" "approval"
    assert_contains "Open registration sends verification emails, but SMTP is not configured." "$tmp/out"
}

test_quiet_open_registration_without_smtp_warns() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
REGISTRATION_MODE=open
ENV

    run_setup "$tmp"

    assert_env "$tmp/.env" "REGISTRATION_MODE" "open"
    assert_contains "REGISTRATION_MODE=open without SMTP" "$tmp/out"
}

test_proxy_static_config_takes_acme_email_from_env() {
    # Traefik reads its static configuration from one source only: a mounted
    # traefik.yml would silently replace the flags, including the .env address.
    assert_contains '- --certificatesresolvers.letsencrypt.acme.email=${ACME_EMAIL:-}' "$ROOT/docker-compose.yml"
    assert_not_contains ':/etc/traefik/traefik.yml' "$ROOT/docker-compose.yml"
}

test_public_domain_choice_advises_against_internet_access() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN

    # mode 2, access mode 1 (public domain), domain, ACME email, then Enter
    # for DB type and profile, ML n, LLM n, Enter for storage, SMTP,
    # registration and admin.
    run_setup_interactive_input "$tmp" $'2\n1\nskadia.example.invalid\nacme@example.invalid\n\n\nn\nn\n\n\n\n\n'

    assert_env "$tmp/.env" "SKADIA_SERVER_TLS_MODE" "letsencrypt"
    assert_contains "Making Skadia reachable from the internet is not recommended at this stage, see SECURITY.md." "$tmp/out"
}

test_quiet_public_domain_from_env_advises_against_internet_access() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_MODE=compose-server
SKADIA_SERVER_TLS_MODE=letsencrypt
DOMAIN=skadia.example.invalid
ACME_EMAIL=acme@example.invalid
ENV

    run_setup "$tmp"

    assert_env "$tmp/.env" "APP_URL" "https://skadia.example.invalid"
    assert_contains "Making Skadia reachable from the internet is not recommended at this stage, see SECURITY.md." "$tmp/out"
}

test_local_and_development_modes_do_not_mention_internet_access() {
    local tmp
    local mode
    for mode in compose-local development; do
        tmp="$(new_fixture)"
        write_completed_local_env "$tmp/.env"
        sed -i "s/^SKADIA_DEPLOYMENT_MODE=compose-local$/SKADIA_DEPLOYMENT_MODE=$mode/" "$tmp/.env"
        printf 'REGISTRATION_MODE=invite\n' >> "$tmp/.env"

        run_setup "$tmp"

        assert_env "$tmp/.env" "SKADIA_DEPLOYMENT_MODE" "$mode"
        assert_not_contains "reachable from the internet is not recommended" "$tmp/out"
        rm -rf "$tmp"
    done
}

test_compose_server_lan_http_mode_uses_plain_http_proxy() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    mkdir -p "$tmp/traefik/dynamic"
    printf '%s\n' '# Generated by scripts/setup.sh. The setup script may replace or remove this file.' > "$tmp/traefik/dynamic/redirect.yml"
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_MODE=compose-server
SKADIA_SERVER_TLS_MODE=lan-http
DOMAIN=192.168.1.20
ENV

    run_setup "$tmp"

    assert_env "$tmp/.env" "APP_URL" "http://192.168.1.20"
    assert_env "$tmp/.env" "FRONTEND_URL" "http://192.168.1.20"
    assert_env "$tmp/.env" "TRAEFIK_ENTRYPOINT" "web"
    assert_env "$tmp/.env" "TRAEFIK_TLS_ENABLED" "false"
    assert_env "$tmp/.env" "TRAEFIK_CERTRESOLVER" ""
    assert_env "$tmp/.env" "SKADIA_APP_BIND" "127.0.0.1"
    assert_env "$tmp/.env" "COMPOSE_PROFILES" "full-local-data,proxy"
    [ ! -f "$tmp/traefik/dynamic/redirect.yml" ] || fail "lan-http kept the HTTPS redirect"
    assert_contains "Ports 80, 8080 are free." "$tmp/out"
    assert_contains "Plain HTTP" "$tmp/out"
    assert_not_contains "reachable from the internet is not recommended" "$tmp/out"
}

test_compose_server_external_proxy_mode_disables_bundled_proxy() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_MODE=compose-server
SKADIA_SERVER_TLS_MODE=external-proxy
DOMAIN=skadia.example.invalid
SKADIA_APP_BIND=0.0.0.0
TRUSTED_PROXY_CIDRS=10.0.0.5
COMPOSE_PROFILES=full-local-data,proxy
ENV

    run_setup "$tmp"

    assert_env "$tmp/.env" "APP_URL" "https://skadia.example.invalid"
    assert_env "$tmp/.env" "SKADIA_APP_BIND" "0.0.0.0"
    assert_env "$tmp/.env" "TRUSTED_PROXY_CIDRS" "10.0.0.5"
    assert_env "$tmp/.env" "TRAEFIK_TLS_ENABLED" "false"
    assert_env "$tmp/.env" "COMPOSE_PROFILES" "full-local-data"
    assert_contains "Ports 8080 are free." "$tmp/out"
    assert_not_contains "reachable from the internet is not recommended" "$tmp/out"
}

test_compose_server_rejects_unknown_tls_mode() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cat > "$tmp/.env" <<'ENV'
SKADIA_DEPLOYMENT_MODE=compose-server
SKADIA_SERVER_TLS_MODE=selfsigned
DOMAIN=skadia.example.invalid
ENV

    if run_setup "$tmp"; then
        fail "setup accepted an unknown SKADIA_SERVER_TLS_MODE"
    fi
    assert_contains "SKADIA_SERVER_TLS_MODE must be letsencrypt, lan-http, or external-proxy" "$tmp/out"
}

test_compose_override_requires_opt_in_and_is_added_to_compose_file() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    printf 'services: {}\n' > "$tmp/docker-compose.override.yml"

    if run_setup "$tmp"; then
        fail "setup accepted an override file without opt-in"
    fi
    assert_contains "docker-compose.override.yml is present but not enabled." "$tmp/out"

    SKADIA_ALLOW_COMPOSE_OVERRIDE=true run_setup "$tmp"
    assert_env "$tmp/.env" "COMPOSE_FILE" "docker-compose.yml:docker-compose.override.yml"
    assert_env "$tmp/.env" "COMPOSE_PATH_SEPARATOR" ":"

    # Later runs keep the deliberate opt-in without the environment flag.
    run_setup "$tmp"
    assert_env "$tmp/.env" "COMPOSE_FILE" "docker-compose.yml:docker-compose.override.yml"

    # Removing the override file falls back to the base file.
    rm -f "$tmp/docker-compose.override.yml"
    run_setup "$tmp"
    assert_env "$tmp/.env" "COMPOSE_FILE" "docker-compose.yml"
}

test_secure_env_set_does_not_duplicate_commented_keys() {
    local tmp
    tmp="$(mktemp -d)"
    trap 'rm -rf "$tmp"' RETURN
    printf '# COMPOSE_PROFILES=full-local-data,ml,llm\nCOMPOSE_PROFILES=full-local-data\n' > "$tmp/active.env"
    printf '# FOO=first-example\n# FOO=second-example\n' > "$tmp/commented.env"
    chmod 0600 "$tmp/active.env" "$tmp/commented.env"
    (
        # shellcheck source=scripts/lib/secure_env.sh
        source "$ROOT/scripts/lib/secure_env.sh"
        secure_env_set "$tmp/active.env" "COMPOSE_PROFILES" "full-local-data,s3" true
        secure_env_set "$tmp/commented.env" "FOO" "bar" true
    )

    [ "$(grep -c '^COMPOSE_PROFILES=' "$tmp/active.env")" = "1" ] || fail "active key duplicated"
    assert_env "$tmp/active.env" "COMPOSE_PROFILES" "full-local-data,s3"
    assert_contains "# COMPOSE_PROFILES=full-local-data,ml,llm" "$tmp/active.env"
    [ "$(grep -c '^FOO=' "$tmp/commented.env")" = "1" ] || fail "commented key activated more than once"
    assert_contains "# FOO=second-example" "$tmp/commented.env"
}

test_secure_env_set_collapses_duplicates_and_keeps_crlf() {
    local tmp
    tmp="$(mktemp -d)"
    trap 'rm -rf "$tmp"' RETURN
    printf 'A=1\r\nKEY=old\r\nB=2\r\nKEY=older\r\n' > "$tmp/crlf.env"
    chmod 0600 "$tmp/crlf.env"
    (
        # shellcheck source=scripts/lib/secure_env.sh
        source "$ROOT/scripts/lib/secure_env.sh"
        secure_env_set "$tmp/crlf.env" "KEY" "new" true
    )

    [ "$(grep -c '^KEY=' "$tmp/crlf.env")" = "1" ] || fail "duplicate active keys were kept"
    [ "$(grep -c $'\r$' "$tmp/crlf.env")" = "3" ] || fail "CRLF line endings were not kept"
    grep -q $'^KEY=new\r$' "$tmp/crlf.env" || fail "KEY was not replaced"
}

test_secure_env_get_reads_quotes_and_comments() {
    local tmp
    tmp="$(mktemp -d)"
    trap 'rm -rf "$tmp"' RETURN
    # Text after "=", expected value.
    local cases=(
        'plain' 'plain'            'a#b' 'a#b'                '#x' '#x'
        'a #b' 'a'                 '  a b  # c # d' 'a b'     $'a\t#b' 'a'
        'abc  ' 'abc'              '' ''                      '   ' ''
        ' # note' ''               '""' ''                    "'' # note" ''
        '"a # b"  # c' 'a # b'     '" a "' ' a '              "'a\$b\\'" 'a$b\'
        '"a\"b"' 'a"b'             '"a\\"' 'a\'               '"\\\$b\"" # "x"' '\$b"'
        '$HOME/x' '$HOME/x'        'a\b' 'a\b'                'a"b"' 'a"b"'
        'abc' 'abc'                $'crlf\r' 'crlf'           $'"cr lf" # c\r' 'cr lf'
        # Not fully understood: unchanged.
        '"open' '"open'            "'open # x" "'open # x"    '"a\nb"' '"a\nb"'
        '"a" b' '"a" b'            "'it\\'s'" "'it\\'s'"      '"a\"' '"a\"'
    )
    (
        # shellcheck source=scripts/lib/secure_env.sh
        source "$ROOT/scripts/lib/secure_env.sh"
        local i got
        for ((i = 0; i < ${#cases[@]}; i += 2)); do
            printf 'OTHER_KEY=x\nKEY=%s\nLAST=y\n' "${cases[i]}" > "$tmp/.env"
            got="$(secure_env_get "$tmp/.env" KEY)"
            [ "$got" = "${cases[i + 1]}" ] || fail "KEY=${cases[i]} reads as '$got', want '${cases[i + 1]}'"
            # The CR belongs to the line ending, not to the text.
            [ "$(secure_env_get_raw "$tmp/.env" KEY)" = "${cases[i]%$'\r'}" ] || fail "KEY=${cases[i]}: raw text differs"
            if secure_env_is_set "$tmp/.env" KEY; then got="set"; else got=""; fi
            [ "$got" = "${cases[i + 1]:+set}" ] || fail "KEY=${cases[i]} is_set: '$got'"
        done
        [ -z "$(secure_env_get "$tmp/.env" MISSING)" ] || fail "a missing key has a value"
        if secure_env_is_set "$tmp/missing" KEY; then fail "a key in a missing file is set"; fi
    )
}

test_secure_env_set_keeps_the_line_of_an_unchanged_value() {
    local tmp
    tmp="$(mktemp -d)"
    trap 'rm -rf "$tmp"' RETURN
    (
        # shellcheck source=scripts/lib/secure_env.sh
        source "$ROOT/scripts/lib/secure_env.sh"
        local text
        install -m 0600 /dev/null "$tmp/.env"
        for text in 'KEY="a b"  # note' "KEY='a b'" 'KEY=a b   # note'; do
            printf '%s\n' "$text" > "$tmp/.env"
            secure_env_set "$tmp/.env" KEY 'a b' true
            [ "$(< "$tmp/.env")" = "$text" ] || fail "'$text' became '$(< "$tmp/.env")'"
            secure_env_set "$tmp/.env" KEY 'c&\d' true
            [ "$(< "$tmp/.env")" = 'KEY=c&\d' ] || fail "wrong new value: $(< "$tmp/.env")"
        done
        # Repeated lines become one, written as the first.
        printf 'KEY="a # b"\r\nKEY="a # b"\r\n' > "$tmp/.env"
        secure_env_set "$tmp/.env" KEY 'a # b' true
        [ "$(< "$tmp/.env")" = $'KEY="a # b"\r' ] || fail "repeated lines became $(< "$tmp/.env")"
        # Compose could take the comment for the value.
        printf 'KEY=  # note\n' > "$tmp/.env"
        secure_env_set "$tmp/.env" KEY '' true
        [ "$(< "$tmp/.env")" = 'KEY=' ] || fail "comment kept behind an empty value: $(< "$tmp/.env")"
        secure_env_set "$tmp/.env" NEW '' true
        [ "$(< "$tmp/.env")" = $'KEY=\nNEW=' ] || fail "an empty new key was not written: $(< "$tmp/.env")"
    )
}

test_setup_understands_quoted_and_commented_values() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_fake_init_garage "$tmp"
    cat > "$tmp/lines" <<'ENV'
SKADIA_DEPLOYMENT_PROFILE='full'
SKADIA_DATA_ROOT="./my data"  # moved
STORAGE_BACKEND="s3"
SKADIA_S3_PROVIDER=local-garage  # compatibility hint: local-garage | external
S3_ENDPOINT='http://garage:3900'
S3_BUCKET="own-originals" # photos
COMPOSE_FILE="docker-compose.yml"
S3_ACCESS_KEY="abc\n"
GARAGE_RPC_SECRET="quoted-rpc"
GARAGE_ADMIN_TOKEN='quoted&token'
GARAGE_SECRET_KEY='abc$HOME'
OAUTH_ENCRYPTION_KEY="original" # keep
REGISTRATION_MODE=approval # ask me first
ENV
    cp "$tmp/lines" "$tmp/.env"
    cat >> "$tmp/.env" <<'ENV'
DATABASE_URL="postgres://skadia:skadia_dev_password@${DB_HOST}/skadia"  # local
JWT_SECRET=  # not chosen yet
ENCRYPTION_KEY=""
SETTINGS_ENCRYPTION_KEY=""
ENV

    run_setup "$tmp"

    if grep -vxFf "$tmp/.env" "$tmp/lines"; then
        fail "setup rewrote lines whose value did not change"
    fi
    assert_env "$tmp/.env" "SKADIA_STORAGE_MODE" "s3-local-garage"
    assert_env "$tmp/.env" "COMPOSE_PROFILES" "full-local-data,s3"
    assert_env_matches "$tmp/.env" "JWT_SECRET" '^[0-9a-f]{64}$'
    assert_env "$tmp/.env" "ENCRYPTION_KEY" '"original" # keep'
    assert_env "$tmp/.env" "SETTINGS_ENCRYPTION_KEY" '""'
    assert_env_matches "$tmp/.env" "DATABASE_URL" '^"postgres://skadia:[0-9a-f]{32}@\$\{DB_HOST\}/skadia"  # local$'
    # Copied as written, so Compose reads the same value from both keys.
    assert_env "$tmp/.env" "S3_SECRET_KEY" "'abc\$HOME'"
    assert_env "$tmp/.env" "GARAGE_ACCESS_KEY" '"abc\n"'
    assert_contains 'rpc_secret = "quoted-rpc"' "$tmp/garage/garage.toml"
    assert_contains 'admin_token = "quoted&token"' "$tmp/garage/garage.toml"
    [ -d "$tmp/my data/garage/meta" ] || fail "the quoted data root was not used"
    assert_contains "Registration mode (approval)" "$tmp/out"
}

test_new_install_gets_one_encryption_key() {
    local tmp key
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN

    run_setup "$tmp"

    assert_env_matches "$tmp/.env" "ENCRYPTION_KEY" '^[0-9a-f]{64}$'
    for key in {OAUTH,LLM,KOMOOT,SETTINGS}_ENCRYPTION_KEY{,_FILE}; do
        assert_no_env_key "$tmp/.env" "$key"
    done
    assert_env "$tmp/.env" "ENCRYPTION_KEY_PREVIOUS" ""

    cp "$tmp/.env" "$tmp/before"
    run_setup "$tmp"
    diff <(grep ENCRYPTION_KEY "$tmp/before") <(grep ENCRYPTION_KEY "$tmp/.env") || fail "a second run changed the keys"
}

# Runs setup with the lines $1 in .env and expects the lines $2 as the only
# encryption keys afterwards.
check_encryption_keys() {
    local tmp
    tmp="$(new_fixture)"
    printf '%s\n' "$1" > "$tmp/.env"
    run_setup "$tmp"
    diff <(printf '%s\n' "$2" | sort) <(grep -E '^[A-Z_]*ENCRYPTION_KEY[A-Z_]*=.' "$tmp/.env" | tr -d '\r' | sort) \
        || fail "wrong encryption keys for: $1"
    cp "$tmp/out" "$TMPDIR/out"
    rm -rf "$tmp"
}

test_older_encryption_key_in_use_is_taken_over() {
    local lines i
    local order=(SETTINGS_ENCRYPTION_KEY OAUTH_ENCRYPTION_KEY LLM_ENCRYPTION_KEY KOMOOT_ENCRYPTION_KEY)
    lines=""
    for ((i = 3; i >= 0; i--)); do
        lines+="${order[i]}=key$i"$'\n'
        check_encryption_keys "${lines%$'\n'}" "${lines}ENCRYPTION_KEY=key$i"
        assert_contains "ENCRYPTION_KEY taken over from ${order[i]}." "$TMPDIR/out"
        assert_contains "convert older encrypted values" "$TMPDIR/out"
        assert_not_contains "key$i" "$TMPDIR/out"
        assert_not_contains "ENCRYPTION_KEY already set" "$TMPDIR/out"
    done
    check_encryption_keys $'OAUTH_ENCRYPTION_KEY=oauth\r\nLLM_ENCRYPTION_KEY=llm\r' \
        $'OAUTH_ENCRYPTION_KEY=oauth\nLLM_ENCRYPTION_KEY=llm\nENCRYPTION_KEY=oauth'
    check_encryption_keys 'LLM_ENCRYPTION_KEY=llm # $5' $'LLM_ENCRYPTION_KEY=llm # $5\nENCRYPTION_KEY=llm # $5'
}

test_encryption_key_file_is_taken_over_as_file() {
    # As in the API, a file counts before the value next to it.
    check_encryption_keys $'OAUTH_ENCRYPTION_KEY=oauth\nOAUTH_ENCRYPTION_KEY_FILE=/run/oauth\nLLM_ENCRYPTION_KEY=llm' \
        $'OAUTH_ENCRYPTION_KEY=oauth\nOAUTH_ENCRYPTION_KEY_FILE=/run/oauth\nLLM_ENCRYPTION_KEY=llm\nENCRYPTION_KEY_FILE=/run/oauth'
    check_encryption_keys $'SETTINGS_ENCRYPTION_KEY=settings\nOAUTH_ENCRYPTION_KEY_FILE=/run/oauth' \
        $'SETTINGS_ENCRYPTION_KEY=settings\nOAUTH_ENCRYPTION_KEY_FILE=/run/oauth\nENCRYPTION_KEY=settings'
    check_encryption_keys 'KOMOOT_ENCRYPTION_KEY_FILE=/run/komoot' $'KOMOOT_ENCRYPTION_KEY_FILE=/run/komoot\nENCRYPTION_KEY_FILE=/run/komoot'
}

test_encryption_key_in_use_is_never_replaced() {
    local lines
    for lines in $'ENCRYPTION_KEY=new\nENCRYPTION_KEY_PREVIOUS=old' $'ENCRYPTION_KEY_FILE=/run/new\nLLM_ENCRYPTION_KEY=llm'; do
        check_encryption_keys "$lines" "$lines"
        assert_contains "ENCRYPTION_KEY already set." "$TMPDIR/out"
    done
}

test_unclear_encryption_key_is_left_to_the_administrator() {
    local lines
    # Compose resolves a reference at the place where it is written.
    for lines in 'SETTINGS_ENCRYPTION_KEY=${OAUTH_ENCRYPTION_KEY}' 'LLM_ENCRYPTION_KEY_FILE=${SECRETS_DIR}/llm'; do
        check_encryption_keys "$lines" "$lines"
        assert_contains "${lines%%=*} refers to another variable" "$TMPDIR/out"
    done
    export SETTINGS_ENCRYPTION_KEY=from-shell
    check_encryption_keys 'LLM_ENCRYPTION_KEY=llm' 'LLM_ENCRYPTION_KEY=llm'
    assert_contains "SETTINGS_ENCRYPTION_KEY is set in this shell" "$TMPDIR/out"
    assert_not_contains "from-shell" "$TMPDIR/out"
    check_encryption_keys 'ENCRYPTION_KEY=own' 'ENCRYPTION_KEY=own'
    assert_not_contains "SETTINGS_ENCRYPTION_KEY is set in this shell" "$TMPDIR/out"
    assert_contains "ENCRYPTION_KEY already set." "$TMPDIR/out"
    export ENCRYPTION_KEY_FILE=/run/other
    check_encryption_keys 'ENCRYPTION_KEY=own' 'ENCRYPTION_KEY=own'
    assert_contains "ENCRYPTION_KEY_FILE is set in this shell" "$TMPDIR/out"
    unset ENCRYPTION_KEY_FILE
    # An empty override can change which of the older keys was in use.
    export SETTINGS_ENCRYPTION_KEY=""
    lines=$'SETTINGS_ENCRYPTION_KEY=unused\nOAUTH_ENCRYPTION_KEY=active'
    check_encryption_keys "$lines" "$lines"
    assert_contains "SETTINGS_ENCRYPTION_KEY is set in this shell" "$TMPDIR/out"
    export SETTINGS_ENCRYPTION_KEY=same
    check_encryption_keys 'SETTINGS_ENCRYPTION_KEY=same' $'SETTINGS_ENCRYPTION_KEY=same\nENCRYPTION_KEY=same'
}

test_generated_encryption_key_for_an_existing_database_warns() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    mkdir -p "$tmp/data/postgres/base"
    run_setup "$tmp"
    assert_env_matches "$tmp/.env" "ENCRYPTION_KEY" '^[0-9a-f]{64}$'
    assert_contains "add it as ENCRYPTION_KEY_PREVIOUS" "$tmp/out"
}

test_encryption_key_in_the_template_keeps_the_questions() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    sed 's/^ENCRYPTION_KEY=$/ENCRYPTION_KEY=own/' "$tmp/.env.example" > "$tmp/.env"

    run_setup_interactive_input "$tmp" "" || true

    assert_contains "Deployment mode:" "$tmp/out"
    assert_not_contains "already configured" "$tmp/out"
}

test_setup_refuses_different_definitions_of_a_key() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    printf 'OAUTH_ENCRYPTION_KEY=""\nDOMAIN=same\nOAUTH_ENCRYPTION_KEY=  "original"\nDOMAIN=same\r\nS3_REGION=a\n  S3_REGION=b\n# DOMAIN=example\n' > "$tmp/.env"
    cp "$tmp/.env" "$tmp/before"

    if run_setup "$tmp"; then fail "setup accepted two values for one key"; fi

    assert_contains "more than once in different ways: OAUTH_ENCRYPTION_KEY S3_REGION" "$tmp/out"
    assert_not_contains "original" "$tmp/out"
    cmp "$tmp/before" "$tmp/.env" || fail "setup changed .env"
    [ ! -e "$tmp/data" ] || fail "setup created data directories"
}

test_setup_refuses_secrets_it_cannot_read() {
    local tmp line key
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    for line in ' ENCRYPTION_KEY=original' 'export ENCRYPTION_KEY=original' 'JWT_SECRET = original' \
        'S3_ACCESS_KEY: original' 'export ENCRYPTION_KEY_PREVIOUS=original' $'\tLLM_ENCRYPTION_KEY_FILE=original'; do
        printf 'export OWN_SETTING=x\n# export SMTP_PASSWORD=x\nDATABASE_URL=a:b\n%s\n' "$line" > "$tmp/.env"
        cp "$tmp/.env" "$tmp/before"
        key="${line#export }"
        key="$(printf '%s' "$key" | tr -d ' \t' | sed 's/[=:].*//')"

        if run_setup "$tmp"; then fail "setup accepted: $line"; fi

        assert_contains "in a way this script does not read: $key" "$tmp/out"
        assert_not_contains "original" "$tmp/out"
        cmp "$tmp/before" "$tmp/.env" || fail "setup changed .env"
    done

    printf '\xef\xbb\xbfENCRYPTION_KEY=original\n' > "$tmp/.env"
    if run_setup "$tmp"; then fail "setup accepted a byte order mark"; fi
    assert_contains ".env starts with a byte order mark" "$tmp/out"
}

test_init_garage_refuses_secrets_it_cannot_read() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    cp "$ROOT/scripts/init-garage.sh" "$tmp/scripts/init-garage.sh"
    printf ' S3_SECRET_KEY=original\n' > "$tmp/.env"
    cp "$tmp/.env" "$tmp/before"

    if PATH="$tmp/bin:$PATH" bash "$tmp/scripts/init-garage.sh" > "$tmp/out" 2>&1; then
        fail "init-garage.sh accepted a line it cannot read"
    fi

    assert_contains "in a way this script does not read: S3_SECRET_KEY" "$tmp/out"
    cmp "$tmp/before" "$tmp/.env" || fail "init-garage.sh changed .env"
}

new_compose_fixture() {
    local tmp
    tmp="$(mktemp -d)"
    mkdir -p "$tmp/scripts/lib" "$tmp/bin"
    cp "$ROOT/scripts/compose.sh" "$tmp/scripts/compose.sh"
    cp "$ROOT/scripts/lib/"*.sh "$tmp/scripts/lib/"
    chmod +x "$tmp/scripts/compose.sh"
    for runtime in podman docker; do
        cat > "$tmp/bin/$runtime" <<SH
#!/usr/bin/env bash
printf '$runtime MSYS_NO_PATHCONV=%s %s\n' "\${MSYS_NO_PATHCONV:-}" "\$*" >> "\$SKADIA_TEST_COMMAND_LOG"
exit 0
SH
        chmod +x "$tmp/bin/$runtime"
    done
    printf '%s\n' "$tmp"
}

test_compose_wrapper_uses_configured_runtime_and_path_guard() {
    local tmp
    tmp="$(new_compose_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    printf 'SKADIA_CONTAINER_RUNTIME="podman"  # installed\n' > "$tmp/.env"
    chmod 0600 "$tmp/.env"

    SKADIA_TEST_COMMAND_LOG="$tmp/commands.log" PATH="$tmp/bin:$PATH" "$tmp/scripts/compose.sh" exec -T postgres true

    assert_command_log_contains "podman MSYS_NO_PATHCONV=1 compose exec -T postgres true" "$tmp/commands.log"
    assert_command_log_not_contains "docker MSYS_NO_PATHCONV" "$tmp/commands.log"
}

test_compose_wrapper_auto_runtime_matches_setup_order() {
    local tmp
    tmp="$(new_compose_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    printf 'SKADIA_CONTAINER_RUNTIME=auto\n' > "$tmp/.env"
    chmod 0600 "$tmp/.env"

    SKADIA_TEST_COMMAND_LOG="$tmp/commands.log" PATH="$tmp/bin:$PATH" "$tmp/scripts/compose.sh" ps

    assert_command_log_contains "docker MSYS_NO_PATHCONV= compose ps" "$tmp/commands.log"
}

test_compose_wrapper_parses_subcommand() {
    local tmp
    tmp="$(new_compose_fixture)"
    trap 'rm -rf "$tmp"' RETURN

    # Words such as "up" inside exec arguments are not a start command.
    SKADIA_TEST_COMMAND_LOG="$tmp/commands.log" PATH="$tmp/bin:$PATH" "$tmp/scripts/compose.sh" exec api sh -c 'echo up'
    assert_command_log_contains "compose exec api sh -c echo up" "$tmp/commands.log"

    # Global options before the subcommand are skipped; restart also needs .env.
    for args in "--profile s3 up -d" "-f docker-compose.yml restart api"; do
        # shellcheck disable=SC2086
        if SKADIA_TEST_COMMAND_LOG="$tmp/commands.log" PATH="$tmp/bin:$PATH" "$tmp/scripts/compose.sh" $args > "$tmp/out" 2>&1; then
            fail "compose.sh ran '$args' without .env"
        fi
        assert_contains "Run ./scripts/setup.sh first" "$tmp/out"
    done

    printf 'SKADIA_CONTAINER_RUNTIME=podman\nSKADIA_SETUP_STATE=incomplete\n' > "$tmp/.env"
    chmod 0600 "$tmp/.env"
    SKADIA_TEST_COMMAND_LOG="$tmp/commands.log" PATH="$tmp/bin:$PATH" "$tmp/scripts/compose.sh" up -d > "$tmp/out" 2>&1
    assert_contains "setup has not finished" "$tmp/out"
}

test_compose_wrapper_reports_missing_runtime() {
    local tmp
    tmp="$(new_compose_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    rm -f "$tmp/bin/docker"
    printf '#!/usr/bin/env bash\nexit 1\n' > "$tmp/bin/podman"
    chmod +x "$tmp/bin/podman"
    printf 'SKADIA_CONTAINER_RUNTIME=podman\n' > "$tmp/.env"
    chmod 0600 "$tmp/.env"

    if SKADIA_TEST_COMMAND_LOG="$tmp/commands.log" PATH="$tmp/bin:/usr/bin:/bin" "$tmp/scripts/compose.sh" ps > "$tmp/out" 2>&1; then
        fail "compose.sh succeeded without a compose plugin"
    fi
    assert_contains "'podman compose' is not available" "$tmp/out"
}

test_compose_wrapper_refuses_to_start_without_env() {
    local tmp
    tmp="$(new_compose_fixture)"
    trap 'rm -rf "$tmp"' RETURN

    if SKADIA_TEST_COMMAND_LOG="$tmp/commands.log" PATH="$tmp/bin:$PATH" "$tmp/scripts/compose.sh" up -d --build > "$tmp/out" 2>&1; then
        fail "compose.sh started services without .env"
    fi
    assert_contains "Run ./scripts/setup.sh first" "$tmp/out"
    [ ! -f "$tmp/.env" ] || fail "compose.sh created a partial .env"
}

test_compose_wrapper_refreshes_build_metadata_with_private_env() {
    local tmp
    tmp="$(new_compose_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    printf 'SKADIA_CONTAINER_RUNTIME=podman\n# SKADIA_BUILD_TIME=unknown\n' > "$tmp/.env"
    chmod 0644 "$tmp/.env"

    (cd "$tmp" && SKADIA_TEST_COMMAND_LOG="$tmp/commands.log" PATH="$tmp/bin:$PATH" ./scripts/compose.sh up -d --build)

    assert_env_matches "$tmp/.env" "SKADIA_BUILD_TIME" '^[0-9]{4}-[0-9]{2}-[0-9]{2}T'
    [ "$(grep -c 'SKADIA_BUILD_TIME=' "$tmp/.env")" = "1" ] || fail "SKADIA_BUILD_TIME duplicated"
    assert_file_mode "$tmp/.env" "600"
}

test_compose_wrapper_creates_missing_offline_map_dir() {
    local tmp
    tmp="$(new_compose_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    printf 'SKADIA_CONTAINER_RUNTIME=podman\nSKADIA_DATA_ROOT=./data\n' > "$tmp/.env"
    chmod 0600 "$tmp/.env"
    mkdir -p "$tmp/data"

    # Commands that start no container leave the data root alone.
    SKADIA_TEST_COMMAND_LOG="$tmp/commands.log" PATH="$tmp/bin:$PATH" "$tmp/scripts/compose.sh" ps
    SKADIA_TEST_COMMAND_LOG="$tmp/commands.log" PATH="$tmp/bin:$PATH" "$tmp/scripts/compose.sh" build api
    [ ! -e "$tmp/data/offline-map" ] || fail "compose.sh created the offline map directory without starting containers"

    # An upgraded installation without the directory starts.
    SKADIA_TEST_COMMAND_LOG="$tmp/commands.log" PATH="$tmp/bin:$PATH" "$tmp/scripts/compose.sh" up -d > "$tmp/out" 2>&1
    [ -d "$tmp/data/offline-map" ] || fail "compose.sh up did not create data/offline-map"
    [ "$(stat -c '%a' "$tmp/data/offline-map")" = "755" ] || fail "data/offline-map mode is not 755"
    assert_contains "Created the missing offline map directory" "$tmp/out"
    assert_command_log_contains "compose up -d" "$tmp/commands.log"

    # An existing directory is left as it is.
    chmod 0700 "$tmp/data/offline-map"
    SKADIA_TEST_COMMAND_LOG="$tmp/commands.log" PATH="$tmp/bin:$PATH" "$tmp/scripts/compose.sh" up -d > "$tmp/out" 2>&1
    [ "$(stat -c '%a' "$tmp/data/offline-map")" = "700" ] || fail "compose.sh changed an existing directory"
    assert_not_contains "Created the missing" "$tmp/out"

    # OFFLINE_MAP_HOST_PATH wins over the data root, from .env and from the environment.
    printf 'OFFLINE_MAP_HOST_PATH=./maps/offline\n' >> "$tmp/.env"
    SKADIA_TEST_COMMAND_LOG="$tmp/commands.log" PATH="$tmp/bin:$PATH" "$tmp/scripts/compose.sh" run --rm api true > "$tmp/out" 2>&1
    [ -d "$tmp/maps/offline" ] || fail "compose.sh did not create OFFLINE_MAP_HOST_PATH from .env"
    OFFLINE_MAP_HOST_PATH="$tmp/env-maps" SKADIA_TEST_COMMAND_LOG="$tmp/commands.log" PATH="$tmp/bin:$PATH" "$tmp/scripts/compose.sh" restart api > "$tmp/out" 2>&1
    [ -d "$tmp/env-maps" ] || fail "compose.sh did not create OFFLINE_MAP_HOST_PATH from the environment"

    # Nothing else of the data root is created: the database directory needs setup.sh.
    [ ! -e "$tmp/data/postgres" ] || fail "compose.sh created the database directory"
}

install_fake_init_garage() {
    local tmp="$1"
    cat > "$tmp/scripts/init-garage.sh" <<'SH'
#!/usr/bin/env bash
printf 'init-garage runtime=%s args=%s\n' "${SKADIA_CONTAINER_RUNTIME:-}" "$*" >> "$SKADIA_TEST_COMMAND_LOG"
SH
    chmod +x "$tmp/scripts/init-garage.sh"
    mkdir -p "$tmp/garage"
    cat > "$tmp/garage/garage.toml.template" <<'TOML'
rpc_secret = "${GARAGE_RPC_SECRET}"
admin_token = "${GARAGE_ADMIN_TOKEN}"
TOML
}

test_quiet_local_garage_runs_init_only_with_flag() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_fake_init_garage "$tmp"
    cat > "$tmp/.env" <<'ENV'
SKADIA_STORAGE_MODE=s3-local-garage
ENV

    run_setup "$tmp"
    assert_command_log_not_contains "init-garage" "$tmp/commands.log"
    assert_contains "2. Initialize Garage: ./scripts/init-garage.sh --start" "$tmp/out"

    run_setup_args "$tmp" --quiet --init-garage
    assert_command_log_contains "init-garage runtime=podman args=--start" "$tmp/commands.log"
    assert_contains "Garage initialized." "$tmp/out"
    assert_not_contains "Initialize Garage:" "$tmp/out"
}

# Asks one question with the functions of setup.sh. $1 is the input, the rest is
# the call. Prints the hints and then the answer.
ask_with_input() (
    warn() { echo "hint"; }
    error() { echo "error: $*"; }
    # shellcheck source=scripts/lib/prompts.sh
    source "$ROOT/scripts/lib/prompts.sh"
    "${@:2}" < <(printf '%s' "$1") || exit
    echo "$ANSWER"
)

test_questions_accept_only_valid_answers() {
    local ended=$'\nerror: The input ended before all questions were answered.'
    expect() { # INPUT WANT CALL...
        local got status=0
        got="$(ask_with_input "$1" "${@:3}")" || status=$?
        [ "$got" = "$2" ] || fail "$(printf '%q ' "${@:3}") with $(printf '%q' "$1"): $got"
        [[ "$2" != *"$ended" && "$status" = 0 || "$2" = *"$ended" && "$status" = 1 ]] || fail "exit $status after $(printf '%q' "$1")"
    }
    expect $'\n' b ask_choice Q b a b c
    expect $'\n' a ask_choice Q other a b c
    expect $'q\n0\n4\n22\n1 2\n3\n' $'hint\nhint\nhint\nhint\nhint\nc' ask_choice Q b a b c
    expect $'2\r\n' b ask_choice Q "" a b
    expect "2" b ask_choice Q "" a b
    expect "" "$ended" ask_choice Q "" a b
    expect $'9\n' $'hint\n'"$ended" ask_choice Q "" a b

    expect $'\n' n ask_yes_no Q n
    expect $'\n' y ask_yes_no Q y
    expect $'1\nja\nYES\n' $'hint\nhint\ny' ask_yes_no Q n
    expect $'No\n' n ask_yes_no Q y

    expect $'\n' "old value" ask_value Q "old value"
    expect $'\nnew value\n' $'hint\nnew value' ask_value Q "" not_empty H
    expect $'a\\b $c\n' 'a\b $c' ask_value Q old
    not_old() { [ "$1" != "old" ]; }
    expect $'\n\nnew\n' hint ask_value Q old not_old H
}

test_invalid_answers_are_asked_again() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_fake_init_garage "$tmp"

    # One or more invalid answers before the valid one: mode, access mode,
    # domain, DB type, profile, ML, LLM, storage, SMTP, registration, admin; the
    # last answer has no line break.
    run_setup_interactive_input "$tmp" $'4\n2\nlan\n2\n\nlocalhost\n192.168.1.20\nssd\n2\nfull\n1\n1\ny\nmaybe\nn\nq\n4\n2\nno\n2\n0\n3\nno\n2\nwhat\nn'

    assert_env "$tmp/.env" "SKADIA_SERVER_TLS_MODE" "lan-http"
    assert_env "$tmp/.env" "DOMAIN" "192.168.1.20"
    assert_env "$tmp/.env" "POSTGRES_RANDOM_PAGE_COST" "4.0"
    assert_env "$tmp/.env" "COMPOSE_PROFILES" "full-local-data,s3,ml,proxy"
    assert_env "$tmp/.env" "SKADIA_STORAGE_MODE" "s3-local-garage"
    assert_env "$tmp/.env" "REGISTRATION_MODE" "approval"
    assert_contains "Enter a number from 1 to 3, or press Enter for 1." "$tmp/out"
}

test_enter_keeps_the_configured_values() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    printf 'file-secret\n' > "$tmp/secret"
    # STORAGE_BACKEND alone selects external S3 here, and the API uses no path
    # style URLs because S3_FORCE_PATH_STYLE is missing.
    cat > "$tmp/before" <<ENV
SKADIA_DEPLOYMENT_MODE=compose-server
SKADIA_SERVER_TLS_MODE=external-proxy
SKADIA_DEPLOYMENT_PROFILE=full
DOMAIN=skadia.example.invalid
APP_URL=http://skadia.example.invalid
SKADIA_APP_BIND=10.0.0.5
TRUSTED_PROXY_CIDRS=10.0.0.6
COMPOSE_PROFILES=full-local-data,ml
POSTGRES_RANDOM_PAGE_COST=4.0
JWT_SECRET=existing-jwt
STORAGE_BACKEND=s3
S3_ENDPOINT=https://s3.example.invalid
S3_REGION=eu-test-1
S3_BUCKET=own-originals
S3_ACCESS_KEY="own key"
S3_SECRET_KEY_FILE=$tmp/secret
GDPR_ARTIFACT_BACKEND=local
SMTP_HOST=mail.example.invalid
SMTP_PORT=465
SMTP_PASSWORD='mail \$ecret'
SMTP_TLS=ssl
REGISTRATION_MODE=approval
ENV
    cp "$tmp/before" "$tmp/.env"

    # Enter at every question; the last line answers the admin account.
    run_setup_interactive_input "$tmp" $'\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n\n2' --reconfigure

    ! grep -vxFf "$tmp/.env" "$tmp/before" || fail "Enter changed these values"
    assert_env "$tmp/.env" "SKADIA_STORAGE_MODE" "s3-external"
    assert_env "$tmp/.env" "S3_FORCE_PATH_STYLE" "false"
    assert_contains "mail.example.invalid:465 (ssl, unchanged)" "$tmp/out"
    assert_not_contains "ecret'" "$tmp/out"
    assert_not_contains "file-secret" "$tmp/out"
}

test_quiet_reconfigure_keeps_the_decisions() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_fake_init_garage "$tmp"
    cat > "$tmp/before" <<'ENV'
SKADIA_DEPLOYMENT_MODE=compose-server
SKADIA_SERVER_TLS_MODE=external-proxy
SKADIA_DEPLOYMENT_PROFILE=full
DOMAIN=skadia.example.invalid
COMPOSE_PROFILES=full-local-data,s3
STORAGE_BACKEND=s3
S3_ENDPOINT=http://garage:3900
S3_ACCESS_KEY=own-key
S3_SECRET_KEY=own-secret
REGISTRATION_MODE=approval
ENV
    cp "$tmp/before" "$tmp/.env"
    run_setup_args "$tmp" --quiet --reconfigure
    ! grep -vxFf "$tmp/.env" "$tmp/before" || fail "these values were changed"
    assert_env "$tmp/.env" "SKADIA_STORAGE_MODE" "s3-local-garage"
    assert_not_contains "migrate-storage" "$tmp/out"

    # Without a registration mode the default applies.
    printf '%s\n' SKADIA_DEPLOYMENT_MODE=development SKADIA_DEPLOYMENT_PROFILE=full SKADIA_STORAGE_MODE=s3-external \
        S3_ENDPOINT=https://s3.example.invalid S3_REGION=eu-test-1 S3_ACCESS_KEY=own-key S3_SECRET_KEY=own-secret > "$tmp/before"
    cp "$tmp/before" "$tmp/.env"
    run_setup_args "$tmp" --quiet --reconfigure
    ! grep -vxFf "$tmp/.env" "$tmp/before" || fail "these values were changed"
    assert_env "$tmp/.env" "REGISTRATION_MODE" "invite"
}

test_reconfigure_suggests_open_registration_and_smtp_fields() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    printf '%s\n' STORAGE_BACKEND=s3 S3_ENDPOINT=http://garage:3900 GDPR_ARTIFACT_BACKEND=s3 REGISTRATION_MODE=open \
        SMTP_PORT=2525 SMTP_USERNAME=user SMTP_PASSWORD=mailpass1 SMTP_FROM=from@example.invalid SMTP_TLS=none \
        BOOTSTRAP_ADMIN_EMAIL=admin@example.invalid > "$tmp/.env"

    # Mode, DB type, profile, ML n, LLM n, storage 1 (local), SMTP skip,
    # registration Enter, keep open Enter, admin skip.
    run_setup_interactive_input "$tmp" $'\n\n\nn\nn\n1\n2\n\n\n2\n' --reconfigure
    assert_env "$tmp/.env" "REGISTRATION_MODE" "open"
    assert_env "$tmp/.env" "GDPR_ARTIFACT_BACKEND" "auto"

    # Storage stays local; SMTP: new host, everything else Enter; admin skip.
    sed -i 's/^REGISTRATION_MODE=.*/REGISTRATION_MODE=approval/; s/^GDPR_ARTIFACT_BACKEND=.*/GDPR_ARTIFACT_BACKEND=s3/' "$tmp/.env"
    run_setup_interactive_input "$tmp" $'\n\n\nn\nn\n\n1\nmail.example.invalid\n\n\n\n\n\n\n2\n' --reconfigure
    assert_env "$tmp/.env" "GDPR_ARTIFACT_BACKEND" "s3"
    assert_env "$tmp/.env" "SMTP_USERNAME" "user"
    assert_env "$tmp/.env" "SMTP_PASSWORD" "mailpass1"
    assert_env "$tmp/.env" "SMTP_FROM" "from@example.invalid"
    assert_contains "mail.example.invalid:2525 (none)" "$tmp/out"
    assert_contains "set SMTP_ALLOW_UNENCRYPTED_AUTH=true in .env" "$tmp/out"
    assert_contains "unchanged — BOOTSTRAP_ADMIN_* in .env" "$tmp/out"
    assert_not_contains "create in browser (first user becomes admin)" "$tmp/out"
}

test_new_secret_replaces_its_file_reference() {
    local tmp secret
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    printf 'file-secret\n' > "$tmp/secret"
    cat > "$tmp/.env" <<ENV
SKADIA_STORAGE_MODE=s3-external
S3_ENDPOINT=https://s3.example.invalid
S3_REGION=eu-test-1
S3_ACCESS_KEY_FILE=$tmp/secret
GARAGE_SECRET_KEY=external-secret
SMTP_HOST=mail.example.invalid
SMTP_USERNAME=user
SMTP_PASSWORD_FILE=$tmp/secret
BOOTSTRAP_ADMIN_USER=admin_one
BOOTSTRAP_ADMIN_EMAIL=admin@example.invalid
BOOTSTRAP_ADMIN_PASSWORD_FILE=/run/secrets/admin
ENV

    # Mode, DB type, profile, ML n, LLM n, storage, endpoint, region, three
    # buckets, offline map, path style, new access key, secret key Enter; SMTP:
    # host, port, username, new password, from, TLS; registration; admin:
    # username, email and password Enter.
    run_setup_interactive_input "$tmp" $'\n\n\nn\nn\n\n\n\n\n\n\n\n\nnew-access\n\n1\n\n\n\nnew-mailpass\nfrom@example.invalid\n\n\n1\n\n\n\n' --reconfigure

    assert_env "$tmp/.env" "S3_ACCESS_KEY" "new-access"
    assert_env "$tmp/.env" "S3_ACCESS_KEY_FILE" ""
    assert_env "$tmp/.env" "GARAGE_SECRET_KEY" "external-secret"
    assert_no_env_key "$tmp/.env" "S3_SECRET_KEY"
    assert_env "$tmp/.env" "SMTP_PASSWORD" "new-mailpass"
    assert_env "$tmp/.env" "SMTP_PASSWORD_FILE" ""
    assert_env "$tmp/.env" "BOOTSTRAP_ADMIN_PASSWORD_FILE" "/run/secrets/admin"
    assert_no_env_key "$tmp/.env" "BOOTSTRAP_ADMIN_PASSWORD"
    assert_not_contains "stay at the old location" "$tmp/out"
    for secret in file-secret external-secret new-access new-mailpass; do
        assert_not_contains "$secret" "$tmp/out"
    done
}

test_garage_keys_are_not_suggested_for_external_s3() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    printf '%s\n' SKADIA_STORAGE_MODE=s3-local-garage S3_ACCESS_KEY=garage-access GARAGE_SECRET_KEY=garage-secret \
        SMTP_HOST=mail.example.invalid SMTP_USERNAME=user SMTP_PASSWORD_FILE=/run/secrets/smtp \
        BOOTSTRAP_ADMIN_PASSWORD_FILE=/run/secrets/admin > "$tmp/.env"

    # Mode, DB type, profile, ML n, LLM n, storage 3 (external), endpoint, region,
    # three buckets, offline map, path style, access key and secret key each Enter
    # and then a new one; SMTP: host, port, no username, password, from, TLS;
    # registration; admin: username, email, new password twice.
    run_setup_interactive_input "$tmp" $'\n\n\nn\nn\n3\nhttps://s3.example.invalid\n\n\n\n\n\n\n\nnew-access\n\nnew-secret\n1\n\n\n-\n\n\n\n\n1\nadmin_one\nadmin@example.invalid\nnew-adminpass\nnew-adminpass\n' --reconfigure

    assert_contains "Access key is required." "$tmp/out"
    assert_contains "Secret key is required." "$tmp/out"
    assert_env "$tmp/.env" "S3_ACCESS_KEY" "new-access"
    assert_env "$tmp/.env" "S3_SECRET_KEY" "new-secret"
    assert_env "$tmp/.env" "SMTP_USERNAME" ""
    assert_env "$tmp/.env" "SMTP_PASSWORD_FILE" ""
    assert_env "$tmp/.env" "BOOTSTRAP_ADMIN_PASSWORD" "new-adminpass"
    assert_env "$tmp/.env" "BOOTSTRAP_ADMIN_PASSWORD_FILE" ""
    assert_contains "Files stored so far stay at the old location" "$tmp/out"
}

test_interactive_local_garage_offers_init() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_fake_init_garage "$tmp"
    write_completed_local_env "$tmp/.env"
    sed -i 's/^SKADIA_STORAGE_MODE=local$/SKADIA_STORAGE_MODE=s3-local-garage/; s/^STORAGE_BACKEND=local$/STORAGE_BACKEND=s3/' "$tmp/.env"
    printf 'REGISTRATION_MODE=invite\n' >> "$tmp/.env"

    # SMTP skip, admin skip, Garage init now (Enter = yes).
    run_setup_interactive_input "$tmp" $'2\n2\n\n'

    assert_command_log_contains "init-garage runtime=podman args=--start" "$tmp/commands.log"
    assert_env "$tmp/.env" "COMPOSE_PROFILES" "full-local-data,s3"
}

test_new_garage_keys_need_the_initialization() {
    local tmp status key
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    install_fake_init_garage "$tmp"
    write_completed_local_env "$tmp/.env"
    sed -i 's/^SKADIA_STORAGE_MODE=.*/SKADIA_STORAGE_MODE=s3-local-garage/; s/^STORAGE_BACKEND=.*/STORAGE_BACKEND=s3/' "$tmp/.env"
    printf '%s\n' REGISTRATION_MODE=invite GARAGE_ACCESS_KEY=own-key GARAGE_SECRET_KEY=own-secret >> "$tmp/.env"
    mkdir -p "$tmp/data/garage/meta"
    : > "$tmp/data/garage/meta/cluster_layout"
    cp "$tmp/.env" "$tmp/own-keys"

    # SMTP skip, admin skip, Garage init Enter: no for keys Garage knows. They are
    # not shown as generated.
    run_setup_interactive_input "$tmp" $'2\n2\n\n'
    assert_env "$tmp/.env" "S3_SECRET_KEY" "own-secret"
    assert_contains "Skipped — Garage was initialized before." "$tmp/out"
    assert_not_contains "S3_SECRET_KEY  " "$tmp/out"
    assert_not_contains "own-secret" "$tmp/out"

    # New keys; n at the initialization.
    grep -v '^GARAGE_.*_KEY=' "$tmp/own-keys" > "$tmp/.env"
    run_setup_interactive_input "$tmp" $'2\n2\nn\n'
    assert_contains "2. Initialize Garage: ./scripts/init-garage.sh --start" "$tmp/out"

    # The answers end at the initialization, and then Ctrl+C there: .env is
    # already replaced, so the summary still appears.
    grep -v '^GARAGE_.*_KEY=' "$tmp/own-keys" > "$tmp/.env"
    if run_setup_interactive_input "$tmp" $'2\n2\n'; then fail "setup succeeded without the last answer"; fi
    assert_contains "Skadia Configuration Saved" "$tmp/out"
    assert_not_contains "Skadia Setup Complete" "$tmp/out"
    assert_contains "2. Initialize Garage: ./scripts/init-garage.sh --start" "$tmp/out"
    key="$(grep '^S3_SECRET_KEY=' "$tmp/.env" | cut -d= -f2-)"
    assert_contains "= $key" "$tmp/out"

    grep -v '^GARAGE_.*_KEY=' "$tmp/own-keys" > "$tmp/.env"
    status="$(signal_setup "$tmp" INT "the API will fail to start until this is done" $'2\n2\n')"
    [ "$status" = 130 ] || fail "SIGINT at the initialization: exit $status"
    assert_contains "2. Initialize Garage: ./scripts/init-garage.sh --start" "$tmp/out"
}

test_external_s3_interactive_prompts_for_settings() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    write_completed_local_env "$tmp/.env"
    printf 'REGISTRATION_MODE=invite\n' >> "$tmp/.env"

    # Reconfigure: mode, DB type, profile, ML n, LLM n, storage 3 (external),
    # endpoint, region, bucket, exports, imports, offline map, path style,
    # access key, secret, SMTP skip, registration, admin skip.
    run_setup_interactive_input "$tmp" $'\n\n\nn\nn\n3\nhttps://s3.example.invalid\neu-test-1\n\n\n\n\n\naccess-id\nsecret-value\n2\n\n2\n' --reconfigure

    assert_env "$tmp/.env" "SKADIA_STORAGE_MODE" "s3-external"
    assert_env "$tmp/.env" "S3_ENDPOINT" "https://s3.example.invalid"
    assert_env "$tmp/.env" "S3_REGION" "eu-test-1"
    assert_env "$tmp/.env" "S3_BUCKET" "skadia-originals"
    assert_env "$tmp/.env" "S3_BUCKET_EXPORTS" "skadia-exports"
    assert_env "$tmp/.env" "S3_BUCKET_OFFLINE_MAP" "skadia-offline-map"
    assert_env "$tmp/.env" "S3_FORCE_PATH_STYLE" "true"
    assert_env "$tmp/.env" "S3_ACCESS_KEY" "access-id"
    assert_env "$tmp/.env" "S3_SECRET_KEY" "secret-value"
    assert_env "$tmp/.env" "COMPOSE_PROFILES" "full-local-data"
    assert_not_contains "External S3 requires" "$tmp/out"
}

test_garage_selection_defaults_offline_map_bucket() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    write_completed_local_env "$tmp/.env"
    printf 'REGISTRATION_MODE=invite\n' >> "$tmp/.env"

    # Reconfigure: mode, DB type, profile, ML n, LLM n, storage 2 (local
    # Garage), SMTP skip, registration, admin skip, Garage init n.
    run_setup_interactive_input "$tmp" $'\n\n\nn\nn\n2\n2\n\n2\nn\n' --reconfigure

    assert_env "$tmp/.env" "SKADIA_STORAGE_MODE" "s3-local-garage"
    assert_env "$tmp/.env" "S3_BUCKET_EXPORTS" "skadia-exports"
    assert_env "$tmp/.env" "S3_BUCKET_OFFLINE_MAP" "skadia-offline-map"
}

test_ml_prompt_no_longer_claims_s3_requirement() {
    setup_text
    assert_not_contains "photo embeddings require S3" "$SETUP_TEXT"
    assert_contains '"CMD", "ollama", "list"' "$ROOT/docker-compose.yml"
    assert_not_contains "ghcr.io/berriai/litellm" "$ROOT/docker-compose.yml"
    assert_not_contains '"curl", "-sf", "http://localhost:11434/api/tags"' "$ROOT/docker-compose.yml"
    assert_not_contains '"curl", "-sf", "http://localhost:4000/health"' "$ROOT/docker-compose.yml"
    assert_contains 'BOOTSTRAP_ADMIN_EMAIL: ${BOOTSTRAP_ADMIN_EMAIL:-}' "$ROOT/docker-compose.yml"
    assert_not_contains "kubernetes-deployment.md" "$SETUP_TEXT"
    assert_not_contains "howto-storage-backend-migration.md" "$SETUP_TEXT"
}

test_setup_warns_when_legacy_litellm_config_exists() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    mkdir -p "$tmp/data/litellm"
    printf 'model_list: []\n' > "$tmp/data/litellm/config.yaml"

    run_setup "$tmp"

    assert_contains "litellm/config.yaml detected" "$tmp/out"
    assert_contains "--remove-orphans" "$tmp/out"
}

test_profile_install_rejects_a_directory_in_place_of_the_lookup_file() {
    local dir
    dir="$(mktemp -d)"
    mkdir -p "$dir/src" "$dir/dest/lookups.dat"
    printf -- '---lookupversion:11\n' >"$dir/src/lookups.dat"
    if sh "$ROOT/config/brouter/install-profiles.sh" "$dir/src" "$dir/dest" 2>"$dir/err"; then
        fail "a directory in place of lookups.dat was accepted"
    fi
    assert_contains "is not a regular file" "$dir/err"
    [ -z "$(ls -A "$dir/dest/lookups.dat")" ] || fail "lookups.dat was written into the directory"
}

# Runs the install script of the fixture $1 with a command $2 that fails.
install_brouter_profiles_without() {
    mkdir -p "$1/bin"
    printf '#!/bin/sh\nexit 1\n' > "$1/bin/$2"
    chmod +x "$1/bin/$2"
    PATH="$1/bin:$PATH" install_brouter_profiles "$1"
}

test_profile_install_names_a_file_it_cannot_write() {
    local dir
    dir="$(new_brouter_profiles_fixture)"
    if install_brouter_profiles_without "$dir" cp 2>"$dir/err"; then
        fail "a failed copy was accepted"
    fi
    assert_contains "ERROR: cannot write $dir/dest/lookups.dat" "$dir/err"
    [ -z "$(ls -A "$dir/dest")" ] || fail "files left: $(ls -A "$dir/dest")"
}

test_profile_install_goes_on_with_the_old_lookup_file_it_cannot_replace() {
    local dir
    dir="$(new_brouter_profiles_fixture)"
    printf '%s\n' '---lookupversion:10' > "$dir/dest/lookups.dat"
    cp "$dir/src/"*.brf "$dir/dest/"
    install_brouter_profiles_without "$dir" cp 2>"$dir/err" || fail "a usable lookups.dat stops the start"
    assert_contains "WARNING: cannot write $dir/dest/lookups.dat" "$dir/err"
    assert_contains "lookupversion:10" "$dir/dest/lookups.dat"
    [ -z "$(find "$dir/dest" -name '.install-profiles.*')" ] || fail "a temporary file is left"

    printf '%s\n' 'damaged' > "$dir/dest/lookups.dat"
    if install_brouter_profiles_without "$dir" cp 2>"$dir/err"; then
        fail "a damaged lookups.dat was accepted"
    fi
    assert_contains "ERROR: cannot write $dir/dest/lookups.dat" "$dir/err"
}

test_profile_install_adds_only_missing_files_on_request() {
    local dir
    dir="$(new_brouter_profiles_fixture)"
    printf '%s\n' '---lookupversion:10' > "$dir/dest/lookups.dat"
    sh "$ROOT/config/brouter/install-profiles.sh" --missing-only "$dir/src" "$dir/dest" "$dir/segments"
    [ "$(cat "$dir/dest/lookups.dat")" = '---lookupversion:10' ] || fail "lookups.dat was replaced"
    assert_contains "shipped mtb" "$dir/dest/mtb.brf"
    rm "$dir/dest/lookups.dat"
    sh "$ROOT/config/brouter/install-profiles.sh" --missing-only "$dir/src" "$dir/dest" "$dir/segments"
    cmp "$dir/src/lookups.dat" "$dir/dest/lookups.dat" || fail "a missing lookups.dat was not added"
}

test_profile_install_reports_only_files_others_cannot_read() {
    local dir
    dir="$(new_brouter_profiles_fixture)"
    install_brouter_profiles "$dir"
    printf 'segment' > "$dir/segments/E0_N0.rd5"
    printf 'segment' > "$dir/segments/E5_N0.rd5"
    chmod 0644 "$dir/segments/E0_N0.rd5"
    chmod 0640 "$dir/segments/E5_N0.rd5"
    # Like files of another owner: their permissions cannot be changed.
    install_brouter_profiles_without "$dir" chmod 2>"$dir/err"
    [ "$(cat "$dir/err")" = "Could not make $dir/segments/E5_N0.rd5 readable for the BRouter user." ] \
        || fail "reported: $(cat "$dir/err")"
}

# Prepares $1 for brouter-build-segments.sh with a builder stub that writes
# the segment E5_N45 and a cp stub that logs its targets.
prepare_segment_build() {
    mkdir -p "$1/scripts" "$1/bin" "$1/data/brouter/profiles"
    cp "$ROOT/scripts/brouter-build-segments.sh" "$1/scripts/"
    touch "$1/data/brouter/brouter-server-all.jar" "$1/data/brouter/profiles/lookups.dat" "$1/map.osm.pbf"
    printf '#!/bin/sh\ncase "$*" in *WayLinker*) echo segment > segments/E5_N45.rd5 ;; esac\n' > "$1/bin/java"
    printf '#!/bin/sh\necho "$2" >> "%s/copies"\nexec "%s" "$@"\n' "$1" "$(command -v cp)" > "$1/bin/cp"
    chmod +x "$1/bin/java" "$1/bin/cp"
}

# A segment gets its final name only when it is complete, also when the
# working directory is on another file system.
test_segment_build_copies_to_a_temporary_name() {
    local dir
    dir="$(mktemp -d)"
    prepare_segment_build "$dir"
    (umask 077 && JAVA_HOME='' PATH="$dir/bin:$PATH" bash "$dir/scripts/brouter-build-segments.sh" "$dir/map.osm.pbf" > "$dir/out")
    [[ "$(cat "$dir/copies")" == "$dir/data/brouter/segments/E5_N45."*.rd5.tmp ]] || fail "copied to $(cat "$dir/copies")"
    local files="" f
    for f in "$dir/data/brouter/segments"/* "$dir/data/brouter/segments"/.[!.]*; do
        [ -e "$f" ] && [ "$f" != "$dir/data/brouter/segments/.E5_N45.rd5.lock" ] && files+="${f##*/} "
    done
    [ "$files" = "E5_N45.rd5 " ] || fail "files: $(ls -A "$dir/data/brouter/segments")"
    assert_file_mode "$dir/data/brouter/segments/E5_N45.rd5" 644
    if command -v flock >/dev/null 2>&1; then
        # Readable for the API, also under a strict umask of the caller.
        assert_file_mode "$dir/data/brouter/segments/.E5_N45.rd5.lock" 644
    fi
}

# The move of a built segment takes the lock file the API uses for the tile;
# where locking fails, the segment still moves.
test_segment_build_moves_under_the_tile_lock() {
    local dir status
    for status in 0 1; do
        dir="$(mktemp -d)"
        prepare_segment_build "$dir"
        printf '#!/bin/sh\necho "$1" >> "%s/locks"\n[ %s = 0 ] || exit 1\nshift\nexec "$@"\n' "$dir" "$status" > "$dir/bin/flock"
        chmod +x "$dir/bin/flock"
        JAVA_HOME='' PATH="$dir/bin:$PATH" bash "$dir/scripts/brouter-build-segments.sh" "$dir/map.osm.pbf" > "$dir/out"
        [ "$(cat "$dir/locks")" = "$dir/data/brouter/segments/.E5_N45.rd5.lock" ] || fail "locked: $(cat "$dir/locks")"
        [ "$(cat "$dir/data/brouter/segments/E5_N45.rd5")" = segment ] || fail "flock exit $status: segment not moved"
        [ "$(ls "$dir/data/brouter/segments")" = E5_N45.rd5 ] || fail "flock exit $status: files: $(ls -A "$dir/data/brouter/segments")"
    done
}

# Prepares $1 with the download script and a compose stub that logs its calls;
# "exec" answers with status $2.
prepare_segment_download() {
    mkdir -p "$1/scripts"
    cp "$ROOT/scripts/brouter-download-segments.sh" "$1/scripts/"
    printf '#!/bin/sh\necho "$*" >> "%s/calls"\ncase "$1" in exec) exit %s ;; esac\n' "$1" "$2" >"$1/scripts/compose.sh"
    chmod +x "$1/scripts/compose.sh"
}

test_segment_download_uses_the_running_api() {
    local dir
    dir="$(mktemp -d)"
    prepare_segment_download "$dir" 0
    bash "$dir/scripts/brouter-download-segments.sh" dach
    [ "$(cat "$dir/calls")" = "exec -T api true
exec -T api /api brouter-segments dach" ] || fail "calls: $(cat "$dir/calls")"
}

test_segment_download_installs_the_lookup_file_first() {
    local dir
    dir="$(mktemp -d)"
    prepare_segment_download "$dir" 1
    bash "$dir/scripts/brouter-download-segments.sh"
    [ "$(cat "$dir/calls")" = "exec -T api true
run --rm --no-deps brouter-profile-init
run --rm --no-deps -T api /api brouter-segments alps" ] || fail "calls: $(cat "$dir/calls")"
}

test_segment_download_rejects_an_unknown_region() {
    local dir
    dir="$(mktemp -d)"
    prepare_segment_download "$dir" 0
    if bash "$dir/scripts/brouter-download-segments.sh" nowhere 2>/dev/null; then
        fail "unknown region accepted"
    fi
    [ ! -e "$dir/calls" ] || fail "compose called for an unknown region"
}

DATABASE_LOGIN_KEYS='^(API|MAPWORK|ML)_DATABASE_URL=|^SKADIA_ACCOUNT_MODE='

test_new_installation_gets_own_database_logins() {
    local tmp login
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    run_setup "$tmp"
    for login in API:api MAPWORK:mapwork ML:ml; do
        assert_env_matches "$tmp/.env" "${login%:*}_DATABASE_URL" "^postgres://skadia_${login#*:}_skadia:[0-9a-f]{32}@postgres:5432/skadia[?]sslmode=disable\$"
    done
    [ "$(grep -E '_DATABASE_URL=postgres://skadia_(api|mapwork|ml)_' "$tmp/.env" | cut -d: -f3 | sort -u | wc -l)" = 3 ] || fail "logins share a password"
    assert_env "$tmp/.env" "SKADIA_ACCOUNT_MODE" "strict"
    assert_not_contains "@postgres:5432" "$tmp/out"

    grep -E "$DATABASE_LOGIN_KEYS" "$tmp/.env" > "$tmp/before"
    run_setup "$tmp"
    grep -E "$DATABASE_LOGIN_KEYS" "$tmp/.env" | diff "$tmp/before" - || fail "a further setup changed the database logins"

    # An update never changes an installation that has a database already.
    printf 'POSTGRES_PASSWORD=synthetic\n' > "$tmp/.env"
    run_setup "$tmp"
    ! grep -qE "$DATABASE_LOGIN_KEYS" "$tmp/.env" || fail "setup changed the database logins of an existing installation"
}

test_database_logins_change_and_return() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    if run_setup_args "$tmp" --database-logins own; then fail "changed logins without .env"; fi
    assert_contains "There is no .env" "$tmp/out"
    if run_setup_args "$tmp" --database-logins; then fail "accepted no target"; fi
    assert_contains "must be own or owner" "$tmp/out"

    printf '%s\n' '# my notes' "POSTGRES_PASSWORD='s\$ecret&#/\\1 \"x\"'" 'MY_OWN=1  # stays' '# SKADIA_ACCOUNT_MODE=off' '' '  INDENTED=2' > "$tmp/.env"
    cp "$tmp/.env" "$tmp/start"
    stub_command "$tmp" podman 'if [ "${2:-}" = "--env-file" ] && [ "$4" != exec ]; then grep -c "^API_DATABASE_URL=postgres" "$3" >> drafts || true; fi
        grep -c "^API_DATABASE_URL=" .env >> installed || true; [ -z "${API_DATABASE_URL+x}" ] || touch leaked'
    : > "$tmp/commands.log"
    API_DATABASE_URL=other run_setup_args "$tmp" --database-logins own
    grep -o 'build api\|run .*' "$tmp/commands.log" > "$tmp/steps"
    printf '%s\n' 'build api' 'run --rm -T api-setup /api setup -check ' 'run --rm -T api-setup ' | diff - "$tmp/steps" || fail "unexpected steps"
    [ "$(sort -u "$tmp/drafts")" = 1 ] || fail "a step ran without the new logins"
    [ "$(sort -u "$tmp/installed")" = 0 ] || fail ".env changed before the logins were tried"
    [ ! -e "$tmp/leaked" ] || fail "the shell hides the new logins from Compose"
    ! grep -qE '[0-9a-f]{32}' "$tmp/out" "$tmp/commands.log" || fail "a password is visible"
    assert_env "$tmp/.env" "SKADIA_ACCOUNT_MODE" "strict"
    assert_file_mode "$tmp/.env" "600"
    grep -vE "$DATABASE_LOGIN_KEYS" "$tmp/.env" | diff <(grep -v SKADIA_ACCOUNT_MODE "$tmp/start") - || fail "other lines changed"

    cp "$tmp/.env" "$tmp/own"
    run_setup_args "$tmp" --database-logins=own
    diff "$tmp/own" "$tmp/.env" || fail "a repeated change set other passwords"

    # The way back works without a runtime and a database.
    stub_command "$tmp" podman 'exit 1'
    run_setup_args "$tmp" --database-logins owner
    assert_contains "The own logins keep their passwords" "$tmp/out"
    assert_contains "SKADIA_ACCOUNT_MODE is off" "$tmp/out"
    assert_env "$tmp/.env" "SKADIA_ACCOUNT_MODE" "off"
    [ "$(grep -cE '^(API|MAPWORK|ML)_DATABASE_URL=$' "$tmp/.env")" = 3 ] || fail "a login of a service is left"
    grep -vE "$DATABASE_LOGIN_KEYS" "$tmp/.env" | diff <(grep -v SKADIA_ACCOUNT_MODE "$tmp/start") - || fail "other lines changed on the way back"

    # With the database it also removes the passwords of the own logins.
    stub_command "$tmp" podman ''
    : > "$tmp/commands.log"
    run_setup_args "$tmp" --database-logins owner
    [ "$(grep 'exec -T postgres psql' "$tmp/commands.log" | tr -d '\\' | grep -oE 'skadia_[a-z]+_skadia PASSWORD NULL' | wc -l)" = 3 ] || fail "a login keeps its password"
    assert_not_contains "keep their passwords" "$tmp/out"

    # Without own logins there is nothing to change back in .env.
    printf 'POSTGRES_PASSWORD=synthetic\nSKADIA_ACCOUNT_MODE=report\n' > "$tmp/.env"
    cp "$tmp/.env" "$tmp/before"
    run_setup_args "$tmp" --database-logins owner
    diff "$tmp/before" "$tmp/.env" || fail "the way back changed an installation without own logins"

    # A link to the installation gives Compose no other directory names.
    ln -s "$tmp" "$tmp/link"
    stub_command "$tmp" podman 'echo "$PWD" >> directories'
    run_setup_args "$tmp/link" --database-logins own
    [ "$(sort -u "$tmp/directories")" = "$(cd "$tmp" && pwd -P)" ] || fail "Compose ran in: $(sort -u "$tmp/directories")"
    assert_env_matches "$tmp/.env" "API_DATABASE_URL" '^postgres://skadia_api_skadia:'
}

test_database_logins_change_uses_the_compose_files_of_the_installation() {
    local tmp
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    printf 'POSTGRES_PASSWORD=synthetic\n' > "$tmp/.env"
    cp "$tmp/.env" "$tmp/start"
    printf 'services: {}\n' > "$tmp/docker-compose.override.yml"
    stub_command "$tmp" podman '[ "${2:-}" != "--env-file" ] || echo "$COMPOSE_FILE" >> files'
    if run_setup_args "$tmp" --database-logins own; then fail "ignored an override file"; fi
    assert_contains "SKADIA_ALLOW_COMPOSE_OVERRIDE=true ./scripts/setup.sh --database-logins own" "$tmp/out"
    [ ! -e "$tmp/files" ] || fail "Compose ran without the override file"
    diff "$tmp/start" "$tmp/.env" || fail ".env changed"

    SKADIA_ALLOW_COMPOSE_OVERRIDE=true run_setup_args "$tmp" --database-logins own
    [ "$(sort -u "$tmp/files")" = "docker-compose.yml:docker-compose.override.yml" ] || fail "Compose ran with: $(sort -u "$tmp/files")"
    assert_env "$tmp/.env" "COMPOSE_FILE" "docker-compose.yml:docker-compose.override.yml"
    run_setup_args "$tmp" --database-logins owner

    printf 'POSTGRES_PASSWORD=synthetic\nCOMPOSE_FILE=other.yml\n' > "$tmp/.env"
    if run_setup_args "$tmp" --database-logins own; then fail "accepted unknown Compose files"; fi
    assert_contains "Custom COMPOSE_FILE is set to 'other.yml'." "$tmp/out"
}

test_database_logins_change_stops_without_a_trace() {
    local tmp step
    tmp="$(new_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    printf 'POSTGRES_PASSWORD=synthetic\n' > "$tmp/.env"
    cp "$tmp/.env" "$tmp/start"
    # The database has processes of its own, which are no running service.
    stub_command "$tmp" podman "case \"\$*\" in *pg_stat_activity*\"backend_type = 'client backend'\"*) echo 2 ;; esac"
    if run_setup_args "$tmp" --database-logins own; then fail "went on next to running services"; fi
    assert_contains "(2 connections)" "$tmp/out"
    ! grep -q 'build api' "$tmp/commands.log" || fail "built the image next to running services"
    diff "$tmp/start" "$tmp/.env" || fail ".env changed next to running services"
    for step in 'build api' '-check' 'api-setup'; do
        stub_command "$tmp" podman "case \"\$*\" in *'$step') exit 1 ;; esac"
        if run_setup_args "$tmp" --database-logins own; then fail "went on after a failure at $step"; fi
        diff "$tmp/start" "$tmp/.env" || fail ".env changed although $step failed"
        ! compgen -G "$tmp/.env.setup.*" >/dev/null || fail "a draft with passwords is left after $step"
    done
    stub_command "$tmp" podman 'case "$*" in *api-setup) echo OTHER=1 >> .env ;; esac'
    if run_setup_args "$tmp" --database-logins own; then fail "overwrote a change made meanwhile"; fi
    assert_contains ".env was changed while setup was running" "$tmp/out"
    assert_env "$tmp/.env" "OTHER" "1"
}

test_compose_gives_the_owner_login_only_to_the_setup() {
    local file="$ROOT/docker-compose.yml" owner='postgres://skadia:${POSTGRES_PASSWORD}@'
    [ "$(grep -cF "$owner" "$file")" = 3 ] || fail "unexpected use of the login of the database owner"
    assert_contains "DATABASE_URL: \${API_DATABASE_URL:-$owner" "$file"
    assert_contains "DATABASE_URL: \${ML_DATABASE_URL:-$owner" "$file"
    grep -qF "      DATABASE_URL: $owner" < <(awk '/^  api-setup:/{on=1;next} /^  [a-z]/{on=0} on' "$file") || fail "the setup has no login of the owner"
}

test_compose_wrapper_runs_operator_commands_as_owner() {
    local tmp
    tmp="$(new_compose_fixture)"
    trap 'rm -rf "$tmp"' RETURN
    printf 'SKADIA_CONTAINER_RUNTIME=podman\nAPI_DATABASE_URL=postgres://api\nMAPWORK_DATABASE_URL=postgres://mapwork\nML_DATABASE_URL=postgres://ml\n' > "$tmp/.env"
    chmod 0600 "$tmp/.env"
    printf '#!/bin/sh\necho "${API_DATABASE_URL-unset} ${MAPWORK_DATABASE_URL-unset} ${ML_DATABASE_URL-unset} $*" >> "%s/seen"\n' "$tmp" > "$tmp/bin/podman"
    for args in "run --rm api /api import" "run --rm api-setup" "up -d"; do
        # shellcheck disable=SC2086
        PATH="$tmp/bin:$PATH" "$tmp/scripts/compose.sh" $args > "$tmp/out" 2>&1
    done
    assert_contains "   compose run --rm api /api import" "$tmp/seen"
    assert_contains "unset unset unset compose run --rm api-setup" "$tmp/seen"
    assert_contains "unset unset unset compose up -d" "$tmp/seen"
}

# Runs one test and prints its output unless it passes, also when the run is
# interrupted while the test is still going.
run_test() {
    current_test="$1"
    trap '[ -e "$run_dir/$current_test.passed" ] || { echo "--- $current_test did not pass:"; cat "$run_dir/$current_test.log"; } >&3' EXIT
    export TMPDIR="$run_dir/$1"
    # setup.sh takes keys of the shell into account.
    unset {,SETTINGS_,OAUTH_,LLM_,KOMOOT_}ENCRYPTION_KEY{,_FILE}
    "$1"
    touch "$run_dir/$1.passed"
}

# Ends the tests that are still going when the run is interrupted, and removes
# the directories of all tests.
end_run() {
    local pid
    for pid in $(jobs -rp); do
        kill -TERM -- "-$pid" 2>/dev/null || true
    done
    wait
    rm -rf "$run_dir"
}

# Runs the given tests, each in its own process and four at a time
# (SKADIA_SETUP_TEST_JOBS overrides the number). Every test builds its own
# fixture directory, so the order does not matter. A failed test does not
# stop the others.
run_tests() {
    local limit="${SKADIA_SETUP_TEST_JOBS:-4}"
    local name failed=0
    [[ "$limit" =~ ^[1-9][0-9]*$ ]] || fail "SKADIA_SETUP_TEST_JOBS is not a positive number: $limit"
    run_dir="$(mktemp -d)"
    trap end_run EXIT
    trap 'exit 130' INT
    trap 'exit 143' TERM
    # With job control each test leads its own process group, so end_run also
    # reaches the processes a test has started.
    set -m
    for name in "$@"; do
        while [ "$(jobs -rp | wc -l)" -ge "$limit" ]; do
            wait -n || true
        done
        mkdir "$run_dir/$name"
        run_test "$name" 3>&2 </dev/null >"$run_dir/$name.log" 2>&1 &
    done
    wait
    for name in "$@"; do
        [ -e "$run_dir/$name.passed" ] || failed=$((failed + 1))
    done
    [ "$failed" -eq 0 ] || fail "$failed of $# setup internal tests"
}

# Every test_* function above is a test. Arguments select single tests by name.
mapfile -t tests < <(compgen -A function test_)
[ "${#tests[@]}" -gt 0 ] || fail "no setup internal tests found"
if [ "$#" -gt 0 ]; then
    for name in "$@"; do
        [[ " ${tests[*]} " == *" $name "* ]] || fail "no such setup internal test: $name"
    done
    mapfile -t tests < <(printf '%s\n' "$@" | sort -u)
fi
run_tests "${tests[@]}"

echo "setup internal tests passed (${#tests[@]})"
