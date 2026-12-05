#!/usr/bin/env bash
# Host directory for DEM files, matching the api container mount in
# docker-compose.yml: DEM_HOST_PATH, otherwise ${SKADIA_DATA_ROOT:-./data}/dem.
# Values come from the environment first, then from .env.
set -euo pipefail

# skadia_dem_env_value PROJECT_ROOT KEY — environment value, else the .env value
# without surrounding quotes or a trailing CR.
skadia_dem_env_value() {
    local project_root="$1"
    local key="$2"
    local value="${!key-}"
    if [ -z "$value" ] && [ -f "$project_root/.env" ]; then
        value="$(grep -m 1 "^${key}=" "$project_root/.env" 2>/dev/null | cut -d= -f2- || true)"
    fi
    value="${value%$'\r'}"
    case "$value" in
        \"*\") value="${value#\"}"; value="${value%\"}" ;;
        \'*\') value="${value#\'}"; value="${value%\'}" ;;
    esac
    printf '%s\n' "$value"
}

# skadia_dem_host_dir PROJECT_ROOT — absolute DEM directory on the host.
skadia_dem_host_dir() {
    local project_root="$1"
    local dir
    dir="$(skadia_dem_env_value "$project_root" DEM_HOST_PATH)"
    if [ -z "$dir" ]; then
        dir="$(skadia_dem_env_value "$project_root" SKADIA_DATA_ROOT)"
        dir="${dir:-./data}"
        dir="${dir%/}/dem"
    fi
    case "$dir" in
        /*) ;;
        *) dir="$project_root/${dir#./}" ;;
    esac
    printf '%s\n' "${dir%/}"
}
