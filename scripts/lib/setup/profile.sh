#!/usr/bin/env bash
# Step 8 of setup.sh: deployment profile and the memory of the database.
# shellcheck disable=SC2034  # variables shared with other parts of setup.sh
set -euo pipefail

# ─── Step 8: Deployment profile ───────────────────────────────────────────────

step "Step 8: Deployment profile"

profile_summary() {
    local profile="$1"
    case "$profile" in
        core)
            echo "Core includes: uploads/imports, media, GDPR, BRouter/RD5, heuristic lifts, AI agent"
            echo "Core excludes: local OSM import, BadRouter, DEM, Coverage, offline maps, ML pipelines"
            ;;
        *)
            echo "Full includes: Core plus local OSM import, BadRouter, DEM, Coverage, offline maps, and optional ML pipelines"
            echo "Full excludes: local LLM containers unless the llm profile is enabled; storage-specific local path actions on S3"
            ;;
    esac
}

_deployment_profile_already_set=false
if ! $RECONFIG && env_is_set "SKADIA_DEPLOYMENT_PROFILE" && ! should_prompt_fresh_example_decision "SKADIA_DEPLOYMENT_PROFILE"; then
    skipped "Deployment profile ($(env_get SKADIA_DEPLOYMENT_PROFILE))"
    _deployment_profile_already_set=true
    DEPLOYMENT_PROFILE="$(env_get "SKADIA_DEPLOYMENT_PROFILE")"
fi

if ! $_deployment_profile_already_set; then
    DEPLOYMENT_PROFILE="full"
    if ! $QUIET; then
        echo ""
        echo "Deployment profile:"
        echo "  1) Full (default) — all local geodata/routing features when data is present"
        echo "  2) Core — reduced install without local OSM, BadRouter, DEM, Coverage, offline maps, or ML pipelines"
        echo ""
        profile_summary "full"
        echo ""
        profile_summary "core"
        echo ""
        ask_choice "Deployment profile" "$(env_get "SKADIA_DEPLOYMENT_PROFILE")" full core
        DEPLOYMENT_PROFILE="$ANSWER"
    fi
    env_set "SKADIA_DEPLOYMENT_PROFILE" "$DEPLOYMENT_PROFILE"
fi

case "$DEPLOYMENT_PROFILE" in
    core)
        env_set "COMPOSE_FILE" "$COMPOSE_FILE_VALUE"
        env_set "OSM_DATA_DIR" "/data/disabled/osm"
        env_set "DEM_DATA_DIR" "/data/disabled/dem"
        env_set "ROUTING_GRAPH_PATH" "/data/disabled/routing/graph.bin"
        env_set "TILES_DIR" "/data/disabled/tiles"
        env_set "OFFLINE_MAP_DIR" "/data/disabled/offline-map"
        env_set "BADROUTER_PROFILE_DIR" "/data/disabled/badrouter"
        env_set "OSM_HOST_PATH" "$DATA_ROOT/disabled/osm"
        env_set "DEM_HOST_PATH" "$DATA_ROOT/disabled/dem"
        env_set "ROUTING_HOST_PATH" "$DATA_ROOT/disabled/routing"
        env_set "TILES_HOST_PATH" "$DATA_ROOT/disabled/tiles"
        env_set "OFFLINE_MAP_HOST_PATH" "$DATA_ROOT/disabled/offline-map"
        env_set "BADROUTER_CONFIG_HOST_PATH" "$DATA_ROOT/disabled/badrouter"
        DEPLOYMENT_PROFILE_LABEL="Core"
        ;;
    full|"")
        DEPLOYMENT_PROFILE="full"
        env_set "SKADIA_DEPLOYMENT_PROFILE" "full"
        env_set "COMPOSE_FILE" "$COMPOSE_FILE_VALUE"
        env_set "OSM_DATA_DIR" ""
        env_set "DEM_DATA_DIR" ""
        env_set "ROUTING_GRAPH_PATH" ""
        env_set "TILES_DIR" ""
        env_set "OFFLINE_MAP_DIR" ""
        env_set "BADROUTER_PROFILE_DIR" ""
        env_set "OSM_HOST_PATH" ""
        env_set "DEM_HOST_PATH" ""
        env_set "ROUTING_HOST_PATH" ""
        env_set "TILES_HOST_PATH" ""
        env_set "OFFLINE_MAP_HOST_PATH" ""
        env_set "BADROUTER_CONFIG_HOST_PATH" ""
        DEPLOYMENT_PROFILE_LABEL="Full"
        ;;
    *)
        error "SKADIA_DEPLOYMENT_PROFILE must be core or full, got '$DEPLOYMENT_PROFILE'"
        exit 1
        ;;
esac
profile_summary "$DEPLOYMENT_PROFILE"

detect_available_ram_mib() {
    local mem_bytes=""
    local mem_mib=""

    if [ "$RUNTIME" = "docker" ]; then
        mem_bytes="$("$RUNTIME" info --format '{{.MemTotal}}' 2>/dev/null | tr -d '\r\n ' || true)"
    elif [ "$RUNTIME" = "podman" ]; then
        mem_bytes="$("$RUNTIME" info --format '{{.Host.MemTotal}}' 2>/dev/null | tr -d '\r\n ' || true)"
    fi
    if [[ "$mem_bytes" =~ ^[0-9]+$ ]] && [ "$mem_bytes" -gt 0 ]; then
        echo $(( mem_bytes / 1048576 ))
        return 0
    fi

    if [ -r /proc/meminfo ]; then
        mem_mib="$(awk '/^MemTotal:/ { printf "%d", int($2 / 1024) }' /proc/meminfo 2>/dev/null || true)"
        if [[ "$mem_mib" =~ ^[0-9]+$ ]] && [ "$mem_mib" -gt 0 ]; then
            echo "$mem_mib"
            return 0
        fi
    fi

    if command -v free >/dev/null 2>&1; then
        mem_mib="$(free -m 2>/dev/null | awk '/^Mem:/ { print $2 }' || true)"
        if [[ "$mem_mib" =~ ^[0-9]+$ ]] && [ "$mem_mib" -gt 0 ]; then
            echo "$mem_mib"
            return 0
        fi
    fi

    if command -v sysctl >/dev/null 2>&1; then
        mem_bytes="$(sysctl -n hw.memsize 2>/dev/null | tr -d '\r\n ' || true)"
        if [[ "$mem_bytes" =~ ^[0-9]+$ ]] && [ "$mem_bytes" -gt 0 ]; then
            echo $(( mem_bytes / 1048576 ))
            return 0
        fi
    fi

    echo ""
}

_pg_ram_mib="$(detect_available_ram_mib)"
if [ "$DEPLOYMENT_PROFILE" = "core" ]; then
    if [ -n "$_pg_ram_mib" ] && [ "$_pg_ram_mib" -le 4096 ]; then
        _pg_shared_buffers_default="256MB"
        _pg_mem_limit_default="1g"
    elif [ -n "$_pg_ram_mib" ] && [ "$_pg_ram_mib" -le 8192 ]; then
        _pg_shared_buffers_default="512MB"
        _pg_mem_limit_default="2g"
    else
        _pg_shared_buffers_default="1GB"
        _pg_mem_limit_default="2g"
    fi
else
    if [ -n "$_pg_ram_mib" ] && [ "$_pg_ram_mib" -le 4096 ]; then
        _pg_shared_buffers_default="256MB"
        _pg_mem_limit_default="1536m"
    elif [ -n "$_pg_ram_mib" ] && [ "$_pg_ram_mib" -le 8192 ]; then
        _pg_shared_buffers_default="512MB"
        _pg_mem_limit_default="2g"
    elif [ -n "$_pg_ram_mib" ] && [ "$_pg_ram_mib" -le 16384 ]; then
        _pg_shared_buffers_default="2GB"
        _pg_mem_limit_default="4g"
    else
        _pg_shared_buffers_default="4GB"
        _pg_mem_limit_default="8g"
    fi
fi

_pg_mem_updated=false
if ! env_is_set "POSTGRES_SHARED_BUFFERS"; then
    env_set "POSTGRES_SHARED_BUFFERS" "$_pg_shared_buffers_default"
    _db_written+=" POSTGRES_SHARED_BUFFERS"
    _pg_mem_updated=true
fi
if ! env_is_set "POSTGRES_MEM_LIMIT"; then
    env_set "POSTGRES_MEM_LIMIT" "$_pg_mem_limit_default"
    _pg_mem_updated=true
fi
_pg_ml_effective="$(env_get "POSTGRES_MEM_LIMIT")"

# memory_mib VALUE — prints a memory size such as 1536m, 2GB or 2147483648
# (bytes) in MiB, rounded down, or nothing if it is not one.
memory_mib() {
    local mib
    [[ "${1,,}" =~ ^([0-9]{1,12})(\.[0-9]+)?(([kmgt])i?b?|b)?$ ]] || return 0
    mib="$((10#${BASH_REMATCH[1]}))"
    case "${BASH_REMATCH[4]}" in
        t) mib=$((mib * 1048576)) ;;
        g) mib=$((mib * 1024)) ;;
        m) ;;
        k) mib=$((mib / 1024)) ;;
        *) mib=$((mib / 1048576)) ;;
    esac
    if [ "$mib" -gt 0 ]; then echo "$mib"; fi
}

# New values have to fit the memory limit, which may be the user's own, or
# CREATE INDEX / VACUUM can OOM-kill PostgreSQL.
_pg_limit_mib="$(memory_mib "$_pg_ml_effective")"
if [ -n "$_db_written" ] && [ -z "$_pg_limit_mib" ]; then
    _pg_limit_mib=1024
    warn "Setup cannot tell how much memory POSTGRES_MEM_LIMIT=$_pg_ml_effective allows and chooses new database values for 1 GiB."
fi
for _db_share in POSTGRES_SHARED_BUFFERS:2 POSTGRES_EFFECTIVE_CACHE_SIZE:2 POSTGRES_MAINTENANCE_WORK_MEM:8; do
    _db_key="${_db_share%:*}"
    [[ "$_db_written " == *" $_db_key "* ]] || continue
    _db_max=$((_pg_limit_mib / ${_db_share#*:}))
    if [ "$(memory_mib "$(env_get "$_db_key")")" -gt "$_db_max" ]; then
        env_set "$_db_key" "$( ((_db_max % 1024)) && echo "${_db_max}MB" || echo "$((_db_max / 1024))GB")"
    fi
done
_pg_sb_effective="$(env_get "POSTGRES_SHARED_BUFFERS")"
if $_pg_mem_updated; then
    if [ -n "$_pg_ram_mib" ]; then
        _pg_ram_gib=$(( (_pg_ram_mib + 512) / 1024 ))
        ok "PostgreSQL memory defaults set for ~${_pg_ram_gib} GiB RAM ($DEPLOYMENT_PROFILE profile): shared_buffers=${_pg_sb_effective}, mem_limit=${_pg_ml_effective}."
    else
        ok "PostgreSQL memory defaults set ($DEPLOYMENT_PROFILE profile): shared_buffers=${_pg_sb_effective}, mem_limit=${_pg_ml_effective}."
    fi
else
    skipped "PostgreSQL memory limits (shared_buffers=${_pg_sb_effective}, mem_limit=${_pg_ml_effective})"
fi
DB_TUNING_LABEL="${DB_TUNING_LABEL:-configured} (shared_buffers=${_pg_sb_effective}, mem_limit=${_pg_ml_effective})"
