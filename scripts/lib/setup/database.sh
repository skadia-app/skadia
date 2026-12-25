#!/usr/bin/env bash
# Step 7 of setup.sh: database values that depend on the disk.
# shellcheck disable=SC2034  # variables shared with other parts of setup.sh
set -euo pipefail

# ─── Step 7: Database tuning ──────────────────────────────────────────────────

step "Step 7: Database tuning"

_db_tuning_done=false
# The database values written in this run. The others may be the user's own.
_db_written=""
_db_type_before=""
case "$(env_get "POSTGRES_RANDOM_PAGE_COST")" in
    "") ;;
    4|4.0) _db_type_before="hdd" ;;
    *) _db_type_before="nvme" ;;
esac
if [ -f docker-compose.override.yml ] && grep -q "random_page_cost" docker-compose.override.yml 2>/dev/null; then
    warn "docker-compose.override.yml contains legacy PostgreSQL command tuning."
    warn "Compose replaces the whole postgres command when command is overridden;"
    warn "move these settings to POSTGRES_* variables in .env to keep the base safety flags."
fi

if ! $RECONFIG \
    && env_is_set "POSTGRES_RANDOM_PAGE_COST" \
    && env_is_set "POSTGRES_EFFECTIVE_IO_CONCURRENCY" \
    && env_is_set "POSTGRES_EFFECTIVE_CACHE_SIZE" \
    && env_is_set "POSTGRES_MAINTENANCE_WORK_MEM"; then
    skipped "Database tuning ($(env_get POSTGRES_RANDOM_PAGE_COST), $(env_get POSTGRES_EFFECTIVE_CACHE_SIZE))"
    _db_tuning_done=true
fi

if ! $_db_tuning_done; then
    DB_STORAGE_TYPE="${_db_type_before:-nvme}"
    if ! $QUIET; then
        echo ""
        echo "What type of storage does your database use?"
        echo "  1) NVMe/SSD (recommended)"
        echo "  2) HDD"
        echo ""
        echo "Note: SSD/NVMe is strongly recommended. HDD could experience significant"
        echo "performance issues with OSM import and routing features."
        echo ""
        ask_choice "Storage type" "$_db_type_before" nvme hdd
        DB_STORAGE_TYPE="$ANSWER"
    fi

    if [ "$DB_STORAGE_TYPE" = "hdd" ]; then
        _rpc=4.0; _eic=2; _ecs="2GB"; _mwm="256MB"
        _label="HDD"
    else
        _rpc=1.1; _eic=200; _ecs="4GB"; _mwm="512MB"
        _label="NVMe/SSD"
    fi

    for _db_default in "POSTGRES_RANDOM_PAGE_COST=$_rpc" "POSTGRES_EFFECTIVE_IO_CONCURRENCY=$_eic" \
        "POSTGRES_EFFECTIVE_CACHE_SIZE=$_ecs" "POSTGRES_MAINTENANCE_WORK_MEM=$_mwm"; do
        _db_key="${_db_default%%=*}"
        if ! env_is_set "$_db_key" || [ "${_db_type_before:-$DB_STORAGE_TYPE}" != "$DB_STORAGE_TYPE" ]; then
            env_set "$_db_key" "${_db_default#*=}"
            _db_written+=" $_db_key"
        fi
    done
fi
if [ -n "$_db_written" ]; then
    ok "Database tuning written to .env ($_label profile)."
    DB_TUNING_LABEL="$_label optimized"
else
    $_db_tuning_done || ok "Database tuning in .env stays unchanged ($_label)."
    DB_TUNING_LABEL="already configured"
fi
