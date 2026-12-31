#!/usr/bin/env bash
# Steps 0 and 1 of setup.sh: operating system, container runtime, git hooks.
# shellcheck disable=SC2034  # variables shared with other parts of setup.sh
set -euo pipefail

# ─── Step 0: OS Detection ─────────────────────────────────────────────────────

step "Step 0: OS Detection"

OS="$(uname -s)"
WSL=false

case "$OS" in
    Linux)
        if grep -qi microsoft /proc/version 2>/dev/null; then
            WSL=true
            info "WSL2 detected."
            if grep -qE '^/mnt/[A-Za-z]/' <<<"$PROJECT_ROOT"; then
                warn "Your project is on the Windows filesystem (/mnt/<drive>/)."
                warn "Move your project to the Linux filesystem for acceptable I/O performance."
                warn "Recommended: mv '$PROJECT_ROOT' ~/skadia && cd ~/skadia"
                if ! $QUIET; then
                    ask_yes_no "Continue anyway?" n
                    [ "$ANSWER" = "y" ] || exit 1
                fi
            else
                ok "Project is on Linux filesystem — WSL2 performance is acceptable."
            fi
        else
            ok "Linux detected."
        fi
        ;;
    Darwin)
        warn "macOS detected. The standard compose workflow is supported on Linux; macOS should be treated as experimental."
        ;;
    MINGW*|MSYS*|CYGWIN*)
        info "Windows ($OS / Git Bash) detected."
        warn "Running directly on Windows host drives uses Docker Desktop bind mounts (slower I/O and no POSIX file modes)."
        warn "For best PostgreSQL durability and I/O performance, consider cloning into a native WSL2 Linux filesystem (e.g. ~/skadia)."
        ;;
    *)
        warn "Unknown OS: $OS — proceeding anyway."
        ;;
esac

# ─── Step 1: Prerequisites ────────────────────────────────────────────────────

step "Step 1: Prerequisites"

RUNTIME=""
REQUESTED_RUNTIME="${CLI_RUNTIME:-${SKADIA_CONTAINER_RUNTIME:-}}"
if [ -z "$REQUESTED_RUNTIME" ]; then
    REQUESTED_RUNTIME="$(env_get "SKADIA_CONTAINER_RUNTIME")"
fi
REQUESTED_RUNTIME="${REQUESTED_RUNTIME:-auto}"
case "$REQUESTED_RUNTIME" in
    auto|"") ;;
    docker|podman) ;;
    *)
        error "SKADIA_CONTAINER_RUNTIME must be auto, docker, or podman; got '$REQUESTED_RUNTIME'"
        exit 1
        ;;
esac

_existing_socket_hint="$(env_get "DOCKER_SOCKET")"
RUNTIME="$(skadia_resolve_runtime "$REQUESTED_RUNTIME" "$_existing_socket_hint" || true)"

if [ -z "$RUNTIME" ]; then
    error "$(skadia_runtime_unavailable_message "$REQUESTED_RUNTIME")"
    exit 1
fi
ok "Using: $RUNTIME compose ($($RUNTIME compose version --short 2>/dev/null || echo 'unknown'))"

if ! skadia_secret_generator_available; then
    error "No random generator found. Install OpenSSL (recommended) or xxd/coreutils od, then re-run setup."
    exit 1
fi
if ! command -v openssl >/dev/null 2>&1; then
    warn "openssl not found — using a /dev/urandom fallback for secret generation."
fi

SKADIA_SELECTED_CONTAINER_RUNTIME="$RUNTIME"
SKADIA_SELECTED_CONTAINER_USER="$(id -u):$(id -g)"
if secure_env_is_windows_bash && [ "$RUNTIME" = "docker" ]; then
    SKADIA_SELECTED_CONTAINER_USER="0:0"
fi
SKADIA_SELECTED_DOCKER_SOCKET=""
SKADIA_SELECTED_API_USERNS_MODE=""
SKADIA_SELECTED_ML_USERNS_MODE=""
SKADIA_SELECTED_VOLUME_OPTS_RW_PRIVATE=""
SKADIA_SELECTED_VOLUME_OPTS_RW_SHARED=""
SKADIA_SELECTED_VOLUME_OPTS_RO_PRIVATE=":ro"
SKADIA_SELECTED_VOLUME_OPTS_RO_SHARED=":ro"
if command -v getenforce >/dev/null 2>&1; then
    _selinux_state="$(getenforce 2>/dev/null || true)"
    if [ "$_selinux_state" = "Enforcing" ] || [ "$_selinux_state" = "Permissive" ]; then
        SKADIA_SELECTED_VOLUME_OPTS_RW_PRIVATE=":Z"
        SKADIA_SELECTED_VOLUME_OPTS_RW_SHARED=":z"
        SKADIA_SELECTED_VOLUME_OPTS_RO_PRIVATE=":ro,Z"
        SKADIA_SELECTED_VOLUME_OPTS_RO_SHARED=":ro,z"
    fi
fi
case "$RUNTIME" in
    docker)
        _existing_docker_socket="$(env_get "DOCKER_SOCKET")"
        if [[ "${DOCKER_HOST:-}" == unix://* ]]; then
            SKADIA_SELECTED_DOCKER_SOCKET="${DOCKER_HOST#unix://}"
        elif [ -n "$_existing_docker_socket" ]; then
            SKADIA_SELECTED_DOCKER_SOCKET="$_existing_docker_socket"
        else
            SKADIA_SELECTED_DOCKER_SOCKET="/var/run/docker.sock"
        fi
        ;;
    podman)
        _podman_socket="${XDG_RUNTIME_DIR:-/run/user/$(id -u)}/podman/podman.sock"
        SKADIA_SELECTED_DOCKER_SOCKET="$_podman_socket"
        if [ "$(id -u)" != "0" ]; then
            SKADIA_SELECTED_API_USERNS_MODE="keep-id"
            SKADIA_SELECTED_ML_USERNS_MODE="keep-id"
        fi
        ;;
esac

# Activate local git hooks (.githooks/pre-commit + helper hooks). Catches
# secrets, personal fitness tracks, public-surface privacy slips, and internal
# workflow wording before they reach the remote. CI runs the generic rules from
# .github/workflows/pre-commit-guard.yml; per-clone private patterns stay local.
# A repository where scripts/dev/install-guard.sh installed the guard (it
# records skadia.guard.installRecord in the repository's own config file)
# keeps core.hooksPath unset: git runs the guard's hook stubs only then.
activate_git_hooks() {
    (
        unset GIT_DIR GIT_WORK_TREE GIT_COMMON_DIR GIT_INDEX_FILE GIT_OBJECT_DIRECTORY \
            GIT_ALTERNATE_OBJECT_DIRECTORIES GIT_CONFIG GIT_NAMESPACE GIT_REPLACE_REF_BASE GIT_PREFIX
        local root=$1 common_dir top current scope installed=0 effective
        if ! top=$(git -C "$root" rev-parse --show-toplevel 2>/dev/null); then
            info "Not a git checkout — skipping git hook activation."
            return 0
        fi
        if [[ ! $top -ef $root ]]; then
            warn "git hooks: run setup from the intended checkout root."
            return 1
        fi
        if [[ ! -x $root/.githooks/pre-commit || ! -x $root/.githooks/public-content-guard || ! -x $root/.githooks/commit-msg ]]; then
            warn ".githooks/pre-commit, .githooks/public-content-guard, or .githooks/commit-msg not found or not executable — git hooks NOT activated."
            return 0
        fi
        # Git Bash and macOS do not have it.
        if ! command -v flock >/dev/null; then
            warn "git hooks: flock not found. Install the package util-linux on Linux or macOS, then run setup again. Git Bash does not offer it; use WSL there."
            return 1
        fi
        if ! common_dir=$(git -C "$root" rev-parse --path-format=absolute --git-common-dir) ||
            [[ $common_dir != /* || ! -f $common_dir/config || ! -r $common_dir/config ]]; then
            warn "git hooks: cannot read common git directory or configuration for $root. Check the checkout and retry."
            return 1
        fi
        # Share the installer's directory lock through the config write.
        local guard_lock
        if ! exec {guard_lock}<"$common_dir" || ! flock -n "$guard_lock"; then
            warn "git hooks: cannot lock $common_dir. Check flock and retry after other hook changes finish."
            return 1
        fi
        # Any value, including an empty one, reserves the installed route.
        if git config --file "$common_dir/config" --get skadia.guard.installRecord >/dev/null; then
            installed=1
        elif [[ $? != 1 ]]; then
            warn "git hooks: cannot read record skadia.guard.installRecord in $common_dir/config. Check the configuration and retry."
            return 1
        fi
        if current=$(git -C "$root" config --show-scope --get core.hooksPath); then
            scope=${current%%$'\t'*}
            current=${current#*$'\t'}
        elif [[ $? == 1 ]]; then
            scope=''
        else
            warn "git hooks: cannot read path core.hooksPath for $root. Check the configuration and retry."
            return 1
        fi
        if ((installed)); then
            effective=$(git -C "$root" rev-parse --path-format=absolute --git-path hooks) || effective=''
            if [[ ! $effective -ef $common_dir/hooks ]]; then
                warn "git hooks: git runs the hooks in ${effective:-an unknown directory}, so git ignores the hooks scripts/dev/install-guard.sh installed; left as it is."
            elif [[ -n $scope ]]; then
                warn "git hooks: strict mode rejects core.hooksPath even when it points at $effective."
            else
                skipped "git hooks (installed by scripts/dev/install-guard.sh; core.hooksPath stays unset)"
                return 0
            fi
            warn "Inspect the hook settings with scripts/dev/install-guard.sh --doctor from the checkout root."
            return 0
        fi
        if [[ $scope == worktree || $scope == command ]]; then
            warn "git hooks: $scope setting core.hooksPath=$current overrides repository settings. Check that setting and retry."
            return 0
        fi
        unset GIT_CONFIG_PARAMETERS GIT_CONFIG_COUNT
        if [[ $current != .githooks ]]; then
            git config --file "$common_dir/config" core.hooksPath .githooks || {
                warn "git hooks: cannot write $common_dir/config. Check permissions and retry."
                return 1
            }
        fi
        if ! effective=$(git -C "$root" rev-parse --path-format=absolute --git-path hooks) ||
            [[ ! $effective -ef $root/.githooks ]]; then
            warn "git hooks: cannot verify activation in $root/.githooks. Check core.hooksPath and retry."
            return 1
        fi
        if [[ $current == .githooks ]]; then
            skipped "git hooks (core.hooksPath=.githooks)"
        else
            ok "git hooks activated (core.hooksPath=.githooks)"
        fi
    )
}
# Only contributors need the hooks, so a failure must not end setup.
GIT_HOOKS_FAILED=false
if ! activate_git_hooks "$PROJECT_ROOT"; then
    GIT_HOOKS_FAILED=true
    warn "Setup continues without the git hooks. They are only needed to contribute changes to Skadia."
fi
