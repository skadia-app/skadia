#!/usr/bin/env bash
# Skadia — Initial Setup Script
#
# Run before first `podman compose up -d`.
# Safe to re-run — skips already-configured steps.
# On upgrade, setup copies the active encryption key to ENCRYPTION_KEY.
# Convert older stored values with a version that reads both formats first.
#
# Usage:
#   ./scripts/setup.sh              # interactive
#   ./scripts/setup.sh --quiet      # non-interactive (CI/automation)
#   ./scripts/setup.sh --reconfigure  # re-ask all questions (generated secrets are kept; no effect with --quiet)
#   ./scripts/setup.sh --quiet --init-garage  # also initialize local Garage S3 without prompting
#   ./scripts/setup.sh --database-logins own    # only give the API and the ML service their own database logins
#   ./scripts/setup.sh --database-logins owner  # only go back to the login of the database owner
#
# This file reads the arguments and prepares the run. The steps are in
# scripts/lib/setup, in the order of SETUP_STEPS.
# shellcheck disable=SC2034  # variables used by the parts in scripts/lib/setup

set -euo pipefail

# Bash 5.2 and later replace an "&" in ${text//old/new} with the matched text.
# Passwords and tokens have to go in as they are.
shopt -u patsub_replacement 2>/dev/null || true

QUIET=false
RECONFIG=false
INIT_GARAGE_FLAG=false
CLI_TARGET=""
CLI_RUNTIME=""
CLI_DATABASE_LOGINS=""
while [ "$#" -gt 0 ]; do
    arg="$1"
    case "$arg" in
        --quiet)       QUIET=true ;;
        --reconfigure) RECONFIG=true ;;
        --init-garage) INIT_GARAGE_FLAG=true ;;
        --target)
            shift
            CLI_TARGET="${1:-}"
            ;;
        --target=*)    CLI_TARGET="${arg#--target=}" ;;
        --runtime)
            shift
            CLI_RUNTIME="${1:-}"
            ;;
        --runtime=*)   CLI_RUNTIME="${arg#--runtime=}" ;;
        --database-logins|--database-logins=*)
            if [ "$arg" = "--database-logins" ]; then
                shift
                arg="${1:-}"
            fi
            CLI_DATABASE_LOGINS="${arg#--database-logins=}"
            case "$CLI_DATABASE_LOGINS" in
                own|owner) ;;
                *)
                    echo "ERROR: --database-logins must be own or owner; got '$CLI_DATABASE_LOGINS'" >&2
                    exit 1
                    ;;
            esac
            ;;
        *)
            echo "ERROR: unknown argument: $arg" >&2
            exit 1
            ;;
    esac
    shift
done

# A quiet run asks nothing, so there is nothing to decide again. It keeps every
# decision in .env and only fills in what is missing.
RECONFIG_IGNORED=false
if $QUIET && $RECONFIG; then
    RECONFIG=false
    RECONFIG_IGNORED=true
fi

# Optional environment override for quiet server installs.
SKADIA_SERVER_TLS_MODE_FROM_ENV="${SKADIA_SERVER_TLS_MODE:-}"

# The path without links, as in compose.sh: Compose replaces the containers of
# services whose directories have another name.
PROJECT_ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd -P)"
cd "$PROJECT_ROOT"

# shellcheck source=scripts/lib/secure_env.sh
source "$PROJECT_ROOT/scripts/lib/secure_env.sh"
# shellcheck source=scripts/lib/runtime.sh
source "$PROJECT_ROOT/scripts/lib/runtime.sh"
# shellcheck source=scripts/lib/secret_gen.sh
source "$PROJECT_ROOT/scripts/lib/secret_gen.sh"
# shellcheck source=scripts/lib/storage_config.sh
source "$PROJECT_ROOT/scripts/lib/storage_config.sh"
# shellcheck source=scripts/lib/prompts.sh
source "$PROJECT_ROOT/scripts/lib/prompts.sh"
# shellcheck source=scripts/lib/setup/common.sh
source "$PROJECT_ROOT/scripts/lib/setup/common.sh"
# shellcheck source=scripts/lib/setup/files.sh
source "$PROJECT_ROOT/scripts/lib/setup/files.sh"
# shellcheck source=scripts/lib/setup/database_logins.sh
source "$PROJECT_ROOT/scripts/lib/setup/database_logins.sh"

# Setup collects all values in a draft and replaces .env once, after the last
# check (install_setup_files). SETUP_ENV is the file values are read from and
# written to. The private draft directory is removed however the run ends.
SETUP_ENV=".env"
SETUP_DRAFT_DIR=""
SUMMARY_PENDING=false

# When Git Bash was launched from Explorer or PowerShell, its window closes as
# soon as the script ends, including after an error, and the output would never
# be seen. Pause on exit in interactive Windows sessions.
finish_setup() {
    local status=$?
    [ -z "$SETUP_DRAFT_DIR" ] || rm -rf "$SETUP_DRAFT_DIR" || true
    if [ "$SETUP_ENV" != ".env" ]; then
        warn "Setup did not finish. .env, garage/garage.toml and the HTTPS redirect were not changed." || true
    elif $SUMMARY_PENDING; then
        echo ""
        warn "Setup stopped before Garage was initialized. The configuration is saved." || true
        print_summary "Skadia Configuration Saved" || true
    fi
    if ! $QUIET && secure_env_is_windows_bash && [ -t 0 ]; then
        echo ""
        read -rp "Press Enter to close this window..." _close_window || true
    fi
    return "$status"
}
trap finish_setup EXIT

# The files with the steps, in the order in which they run. A missing one has to
# show before the first question.
SETUP_STEPS=(
    system
    data_dirs
    env_file
    access
    database
    profile
    services
    graphics
    storage
    compose_profiles
    accounts
    ports
    finish
)
for _setup_step in "${SETUP_STEPS[@]}"; do
    if [ ! -r "$PROJECT_ROOT/scripts/lib/setup/$_setup_step.sh" ]; then
        error "scripts/lib/setup/$_setup_step.sh is missing or not readable. Update or restore the Skadia files, then run setup again."
        exit 1
    fi
done

# The state all decisions are based on, to notice a change by someone else.
SETUP_DRAFT_DIR="$(umask 077 && mktemp -d .env.setup.XXXXXXXXXX)"
if [ -f .env ]; then
    secure_env_install_from_example .env "$SETUP_DRAFT_DIR/before"
    SETUP_ENV="$SETUP_DRAFT_DIR/before"
fi

SECURE_ENV_LABEL=".env" secure_env_require_unique_keys "$SETUP_ENV"
SECURE_ENV_LABEL=".env" secure_env_require_readable_secrets "$SETUP_ENV"

if [ -n "$CLI_DATABASE_LOGINS" ]; then
    change_database_logins "$CLI_DATABASE_LOGINS"
    exit 0
fi

# ─── Intro ────────────────────────────────────────────────────────────────────

echo ""
echo -e "${BOLD}Skadia Initial Setup${NC}"
echo "───────────────────────────────────────────────────────────────────────────"
echo "Experienced users: You can skip this wizard and configure .env directly."
echo "See .env.example for all available options."
echo "This script is safe to re-run — it skips already-configured steps."
if $RECONFIG; then
    echo -e "${YELLOW}--reconfigure: all prompts will be re-asked (generated secrets are kept).${NC}"
elif $RECONFIG_IGNORED; then
    echo "--reconfigure has no effect with --quiet: no questions are asked, your previous choices stay."
fi
echo "───────────────────────────────────────────────────────────────────────────"
echo ""

DEPLOYMENT_TARGET="${CLI_TARGET:-${SKADIA_DEPLOYMENT_TARGET:-}}"
if [ -z "$DEPLOYMENT_TARGET" ]; then
    DEPLOYMENT_TARGET="$(env_get "SKADIA_DEPLOYMENT_TARGET")"
fi
DEPLOYMENT_TARGET="${DEPLOYMENT_TARGET:-compose}"

case "$DEPLOYMENT_TARGET" in
    compose) ;;
    kubernetes)
        echo "Kubernetes deployment is planned but not supported by scripts/setup.sh yet."
        echo "This target requires separate manifests, persistent-volume sizing, ingress, and secret management."
        exit 1
        ;;
    *)
        error "SKADIA_DEPLOYMENT_TARGET must be compose or kubernetes; got '$DEPLOYMENT_TARGET'"
        exit 1
        ;;
esac

SKADIA_DATA_ROOT_VALUE=""
if [ "${SKADIA_DATA_ROOT+x}" = "x" ]; then
    SKADIA_DATA_ROOT_VALUE="$SKADIA_DATA_ROOT"
elif env_key_exists "SKADIA_DATA_ROOT"; then
    SKADIA_DATA_ROOT_VALUE="$(env_get "SKADIA_DATA_ROOT")"
else
    SKADIA_DATA_ROOT_VALUE="./data"
fi
if [ -z "$SKADIA_DATA_ROOT_VALUE" ]; then
    error "SKADIA_DATA_ROOT must not be empty."
    exit 1
fi
if path_contains_parent_traversal "$SKADIA_DATA_ROOT_VALUE"; then
    error "SKADIA_DATA_ROOT must not contain parent-directory traversal: $SKADIA_DATA_ROOT_VALUE"
    exit 1
fi
DATA_ROOT="${SKADIA_DATA_ROOT_VALUE%/}"
if [ -z "$DATA_ROOT" ]; then
    DATA_ROOT="/"
fi
DATA_ROOT_CANONICAL="$(canonicalize_path "$SKADIA_DATA_ROOT_VALUE")"
PROJECT_ROOT_CANONICAL="$(canonicalize_path "$PROJECT_ROOT")"
case "$DATA_ROOT_CANONICAL" in
    "/")
        error "SKADIA_DATA_ROOT must not point at the filesystem root."
        exit 1
        ;;
esac
if [ "$DATA_ROOT_CANONICAL" = "$PROJECT_ROOT_CANONICAL" ]; then
    error "SKADIA_DATA_ROOT must not point at the repository root."
    exit 1
fi

# ─── Steps ────────────────────────────────────────────────────────────────────
# The steps run in this shell: each one uses the answers of the steps before it.
# A step file must not end with a command that may fail, such as
# "[ ... ] && ...", because "set -e" would then end setup here. Do not append
# "|| ..." to "source" either: that switches "set -e" off inside the file.

for _setup_step in "${SETUP_STEPS[@]}"; do
    # shellcheck source=/dev/null
    source "$PROJECT_ROOT/scripts/lib/setup/$_setup_step.sh"
done
