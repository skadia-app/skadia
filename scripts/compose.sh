#!/usr/bin/env bash
set -euo pipefail

ROOT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
cd "$ROOT_DIR"

# shellcheck source=scripts/lib/secure_env.sh
source "$ROOT_DIR/scripts/lib/secure_env.sh"
# shellcheck source=scripts/lib/runtime.sh
source "$ROOT_DIR/scripts/lib/runtime.sh"

ENV_FILE="${SKADIA_ENV_FILE:-.env}"

env_get_file() {
    [ -f "$ENV_FILE" ] || return 0
    secure_env_get "$ENV_FILE" "$1"
}

env_set_file() {
    secure_env_set "$ENV_FILE" "$1" "$2" "false"
}

refresh_build_metadata() {
    if git rev-parse --is-inside-work-tree >/dev/null 2>&1; then
        env_set_file SKADIA_GIT_COMMIT "$(git rev-parse --short=12 HEAD 2>/dev/null || printf unknown)"
        env_set_file SKADIA_GIT_COMMIT_TIME "$(git show -s --format=%cI HEAD 2>/dev/null || printf unknown)"
    else
        env_set_file SKADIA_GIT_COMMIT unknown
        env_set_file SKADIA_GIT_COMMIT_TIME unknown
    fi
    env_set_file SKADIA_BUILD_TIME "$(date -u +%Y-%m-%dT%H:%M:%SZ)"
}

# compose_subcommand ARGS... — prints the first compose subcommand, skipping
# global options and their values (for example "-f file --profile s3 up").
compose_subcommand() {
    while [ "$#" -gt 0 ]; do
        case "$1" in
            -f|--file|-p|--project-name|--profile|--env-file|--project-directory|--ansi|--progress|--parallel)
                [ "$#" -ge 2 ] || return 0
                shift 2
                ;;
            -*) shift ;;
            *)
                printf '%s\n' "$1"
                return 0
                ;;
        esac
    done
}

SUBCOMMAND="$(compose_subcommand "$@")"

needs_build_metadata_refresh() {
    case "$SUBCOMMAND" in
        build) return 0 ;;
        up) ;;
        *) return 1 ;;
    esac
    for arg in "$@"; do
        case "$arg" in
            --build|--always-recreate-deps) return 0 ;;
        esac
    done
    return 1
}

starts_or_builds_services() {
    case "$SUBCOMMAND" in
        up|build|run|create|start|restart|watch) return 0 ;;
    esac
    return 1
}

creates_or_starts_containers() {
    case "$SUBCOMMAND" in
        up|run|create|start|restart|watch) return 0 ;;
    esac
    return 1
}

# ensure_api_data_dirs RUNTIME — creates bind-mount sources of the api service
# that a newer release added, so the first start after an upgrade does not fail
# on a missing directory (Podman does not create missing bind sources). Only
# directories that need nothing but write access for the API belong here; the
# database, message-queue and object-store directories need setup.sh (nocow,
# ownership) and are never created here.
ensure_api_data_dirs() {
    local runtime="$1"
    local data_root
    local dir
    data_root="${SKADIA_DATA_ROOT:-$(env_get_file SKADIA_DATA_ROOT)}"
    data_root="${data_root:-./data}"
    dir="${OFFLINE_MAP_HOST_PATH:-$(env_get_file OFFLINE_MAP_HOST_PATH)}"
    dir="${dir:-$data_root/offline-map}"
    [ -e "$dir" ] && return 0
    if ! mkdir -p "$dir"; then
        echo "ERROR: cannot create the offline map directory $dir; create it, or run ./scripts/setup.sh." >&2
        exit 1
    fi
    if ! skadia_make_api_writable "$dir" 0755 "$runtime"; then
        echo "WARNING: created $dir but could not make it writable for the API; run ./scripts/setup.sh." >&2
        return 0
    fi
    echo "Created the missing offline map directory $dir." >&2
}

if starts_or_builds_services; then
    if [ ! -f "$ENV_FILE" ]; then
        echo "ERROR: $ENV_FILE not found. Run ./scripts/setup.sh first." >&2
        exit 1
    fi
    if [ "$(env_get_file SKADIA_SETUP_STATE)" = "incomplete" ]; then
        echo "WARNING: setup has not finished for $ENV_FILE. Run ./scripts/setup.sh to complete it." >&2
    fi
fi

requested="${SKADIA_CONTAINER_RUNTIME:-}"
if [ -z "$requested" ] || [ "$requested" = "auto" ]; then
    requested="$(env_get_file SKADIA_CONTAINER_RUNTIME)"
fi
if ! runtime="$(skadia_resolve_runtime "${requested:-auto}" "$(env_get_file DOCKER_SOCKET)")"; then
    echo "ERROR: SKADIA_CONTAINER_RUNTIME must be auto, docker, or podman; got '$requested'." >&2
    exit 1
fi
if [ -z "$runtime" ]; then
    echo "ERROR: $(skadia_runtime_unavailable_message "${requested:-auto}")" >&2
    exit 127
fi

if needs_build_metadata_refresh "$@"; then
    refresh_build_metadata
fi

if creates_or_starts_containers; then
    ensure_api_data_dirs "$runtime"
fi

# exec and run pass container-side paths (for example /garage) that Git Bash /
# MSYS2 would rewrite into Windows paths. Other subcommands keep the normal
# conversion so host paths such as -f /c/... still resolve.
case "$SUBCOMMAND" in
    exec|run)
        export MSYS_NO_PATHCONV=1
        export MSYS2_ARG_CONV_EXCL='*'
        ;;
esac

# A command that an operator runs in the api service (migrate-storage, import)
# works on the whole installation and needs the login of the database owner.
# The environment wins over .env, so the service gets no login of its own here,
# and api-setup, which starts before it, has nothing to set up.
if [ "$SUBCOMMAND" = "run" ] && [[ " $* " == *" api "* ]]; then
    export API_DATABASE_URL="" MAPWORK_DATABASE_URL="" ML_DATABASE_URL=""
fi
exec "$runtime" compose "$@"
