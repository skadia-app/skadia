#!/usr/bin/env bash
# Shared container-runtime detection for setup.sh, compose.sh, and init-garage.sh,
# and the permission setup of data directories the API containers write.
#
# Resolution order (identical in every script):
#   1. explicit request (CLI flag or SKADIA_CONTAINER_RUNTIME in the environment)
#   2. SKADIA_CONTAINER_RUNTIME from .env (written by setup.sh)
#   3. auto: podman when DOCKER_SOCKET points at a podman socket, then docker, then podman
set -euo pipefail

skadia_runtime_has_compose() {
    local runtime="$1"
    command -v "$runtime" >/dev/null 2>&1 && "$runtime" compose version >/dev/null 2>&1
}

# skadia_resolve_runtime REQUESTED [SOCKET_HINT]
# Prints docker or podman, or nothing when no usable runtime with a compose plugin exists.
# Returns 2 when REQUESTED is not auto/docker/podman.
skadia_resolve_runtime() {
    local requested="${1:-auto}"
    local socket_hint="${2:-}"

    case "$requested" in
        ""|auto)
            if [[ "$socket_hint" == *podman* ]] && skadia_runtime_has_compose podman; then
                printf 'podman\n'
            elif skadia_runtime_has_compose docker; then
                printf 'docker\n'
            elif skadia_runtime_has_compose podman; then
                printf 'podman\n'
            fi
            ;;
        docker|podman)
            if skadia_runtime_has_compose "$requested"; then
                printf '%s\n' "$requested"
            fi
            ;;
        *)
            return 2
            ;;
    esac
}

# skadia_runtime_unavailable_message REQUESTED
# Explains why skadia_resolve_runtime found nothing: runtime missing or compose plugin missing.
skadia_runtime_unavailable_message() {
    local requested="${1:-auto}"
    case "$requested" in
        docker|podman)
            if command -v "$requested" >/dev/null 2>&1; then
                printf "'%s compose' is not available. Install the compose plugin for %s.\n" "$requested" "$requested"
            else
                printf '%s was requested via SKADIA_CONTAINER_RUNTIME but is not installed.\n' "$requested"
            fi
            ;;
        *)
            if command -v docker >/dev/null 2>&1 || command -v podman >/dev/null 2>&1; then
                printf 'docker or podman is installed, but neither has a working compose plugin. Install the compose plugin.\n'
            else
                printf 'Neither docker nor podman is installed. Install one of them first.\n'
            fi
            ;;
    esac
}

# skadia_docker_host_kind
# Prints which kind of Docker daemon runs the containers: desktop, rootless,
# userns (it maps user numbers), system (an ordinary one on this machine) or
# unknown. Returns 1 when the daemon does not answer.
skadia_docker_host_kind() {
    local system kernel
    system="$(docker info --format '{{.OperatingSystem}} {{.SecurityOptions}} {{.KernelVersion}}' 2>/dev/null)" || return 1
    kernel="$(uname -r)"
    case "${system,,}" in
        *"docker desktop"*) printf 'desktop\n' ;;
        *name=rootless*) printf 'rootless\n' ;;
        *name=userns*) printf 'userns\n' ;;
        # Another kernel means another machine or a virtual one.
        *" ["*"] ${kernel,,}") printf 'system\n' ;;
        *) printf 'unknown\n' ;;
    esac
}

# skadia_container_user_numbers RUNTIME
# Prints how the containers of RUNTIME see the user numbers of this machine:
# same, unshare ("RUNTIME unshare" shows them as a container does), desktop
# (Docker Desktop) or unknown, also when the runtime does not answer.
skadia_container_user_numbers() {
    local runtime="$1"
    # Podman also answers this behind the name docker, Docker does not.
    case "$("$runtime" info --format '{{.Host.ServiceIsRemote}} {{.Host.Security.Rootless}}' 2>/dev/null || true)" in
        "false true") printf 'unshare\n'; return 0 ;;
        "false false") printf 'same\n'; return 0 ;;
    esac
    if [ "$runtime" = "docker" ]; then
        case "$(skadia_docker_host_kind || true)" in
            system) printf 'same\n'; return 0 ;;
            desktop) printf 'desktop\n'; return 0 ;;
        esac
    fi
    printf 'unknown\n'
}

# skadia_make_api_writable PATH MODE RUNTIME
# Gives PATH the MODE that lets the host user and the API/ML containers (keep-id
# under rootless Podman) write it. A directory owned by a rootless-Podman sub-UID
# is handed back to the host user through `podman unshare`. Returns 1 when
# neither works.
skadia_make_api_writable() {
    local path="$1"
    local mode="$2"
    local runtime="${3:-}"
    if chmod "$mode" "$path" 2>/dev/null; then
        return 0
    fi
    if [ "$runtime" = "podman" ] && podman unshare true &>/dev/null; then
        if podman unshare chown 0:0 "$path" 2>/dev/null && podman unshare chmod "$mode" "$path" 2>/dev/null; then
            return 0
        fi
    fi
    return 1
}
