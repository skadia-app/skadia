#!/usr/bin/env bash
# Steps 2 and 3 of setup.sh: data directories and their filesystem.
set -euo pipefail

prepare_private_runtime_dir() {
    local dir="$1"
    prepare_api_writable_runtime_path "$dir" 0700
}

prepare_optional_runtime_dirs() {
    local d
    local optional_dirs=()

    if [ "$DEPLOYMENT_PROFILE" = "full" ]; then
        optional_dirs+=(
            "$DATA_ROOT/routing"
            "$DATA_ROOT/osm"
            "$DATA_ROOT/dem"
            "$DATA_ROOT/ml"
            "$DATA_ROOT/ollama"
            "$DATA_ROOT/models"
            "$DATA_ROOT/tiles"
            "$DATA_ROOT/offline-map"
            "$DATA_ROOT/profiles/badrouter"
        )
    fi
    if $GARAGE_INIT_REQUIRED; then
        optional_dirs+=(
            "$DATA_ROOT/garage/meta"
            "$DATA_ROOT/garage/data"
        )
    fi

    for d in "${optional_dirs[@]}"; do
        mkdir -p "$d"
    done

    if [ "$DEPLOYMENT_PROFILE" = "full" ]; then
        prepare_api_writable_runtime_path "$DATA_ROOT/ml" 0755
        prepare_api_writable_runtime_path "$DATA_ROOT/offline-map" 0755
    fi

    if [ -f "$DATA_ROOT/litellm/config.yaml" ]; then
        warn "Legacy $DATA_ROOT/litellm/config.yaml detected — LiteLLM has been removed and this file may contain old plaintext LLM API keys."
        warn "Remove it and any orphaned container with: rm -rf \"$DATA_ROOT/litellm\" (or: podman unshare rm -rf \"$DATA_ROOT/litellm\" if owned by a rootless sub-UID) && podman compose up -d --remove-orphans (rotate exposed provider keys)."
    fi

    if $GARAGE_INIT_REQUIRED && [ "${FS_TYPE:-}" = "btrfs" ]; then
        if check_nocow "$DATA_ROOT/garage/meta"; then
            ok "$DATA_ROOT/garage/meta — nocow already set."
        elif set_nocow "$DATA_ROOT/garage/meta"; then
            ok "$DATA_ROOT/garage/meta — nocow set."
        else
            error "$DATA_ROOT/garage/meta — failed to set nocow. Run manually:"
            error "  sudo chattr +C $(canonicalize_path "$DATA_ROOT/garage/meta")"
            exit 1
        fi
    fi
}

prepare_api_writable_runtime_path() {
    local path="$1"
    local mode="$2"
    if skadia_make_api_writable "$path" "$mode" "$RUNTIME"; then
        return
    fi

    error "Cannot make $path writable for the host user and API/ML keep-id containers."
    error "Check ownership manually, then re-run setup. With rootless Podman, this usually repairs it:"
    error "  podman unshare chown 0:0 $path && chmod $mode $path"
    exit 1
}

seed_brouter_profiles() {
    local src="$PROJECT_ROOT/config/brouter/profiles"
    local dest="$DATA_ROOT/brouter/profiles"

    [ -d "$src" ] || return 0
    [ "$(canonicalize_path "$src")" != "$(canonicalize_path "$dest")" ] || return 0
    # An existing lookups.dat stays: the router of the previous release may
    # still use it. The brouter-profile-init container replaces it.
    if ! sh "$PROJECT_ROOT/config/brouter/install-profiles.sh" --missing-only "$src" "$dest" "$DATA_ROOT/brouter/segments"; then
        warn "The BRouter files in $dest are not complete. The brouter-profile-init container tries again at the next start; if the error above remains, the API and BRouter do not start."
    fi
}

# ─── Step 2: Data Directories ─────────────────────────────────────────────────

step "Step 2: Data directories"

dirs=(
    "$DATA_ROOT/postgres"
    "$DATA_ROOT/brouter/segments"
    "$DATA_ROOT/brouter/profiles"
    "$DATA_ROOT/shadow-fs"
    "$DATA_ROOT/hotfolder"
    "$DATA_ROOT/library"
    "$DATA_ROOT/exports"
    "$DATA_ROOT/imports"
    "$DATA_ROOT/nats"
    "$DATA_ROOT/disabled/osm"
    "$DATA_ROOT/disabled/dem"
    "$DATA_ROOT/disabled/routing"
    "$DATA_ROOT/disabled/tiles"
    "$DATA_ROOT/disabled/offline-map"
    "$DATA_ROOT/disabled/badrouter"
)
for d in "${dirs[@]}"; do
    mkdir -p "$d"
done
prepare_api_writable_runtime_path "$DATA_ROOT/library" 0755
prepare_private_runtime_dir "$DATA_ROOT/exports"
prepare_private_runtime_dir "$DATA_ROOT/imports"
seed_brouter_profiles
ok "Data directories ready."

# ─── Step 3: Filesystem checks ────────────────────────────────────────────────

step "Step 3: Filesystem checks"

DB_DIRS=("$DATA_ROOT/postgres" "$DATA_ROOT/nats")

detect_fs_type() {
    local path="$1"
    local fs_type=""
    if command -v stat &>/dev/null; then
        fs_type="$(stat -f -c %T "$path" 2>/dev/null || echo "")"
    fi
    if [ -z "$fs_type" ] || [[ "$fs_type" == UNKNOWN* ]] || [ "$fs_type" = "unknown" ]; then
        if secure_env_is_windows_bash && command -v df &>/dev/null; then
            fs_type="$(df -PT "$path" 2>/dev/null | awk 'NR==2 {print tolower($2)}' || echo "")"
        fi
    fi
    echo "${fs_type:-unknown}"
}

check_nocow() {
    local path="$1"
    if ! command -v lsattr &>/dev/null; then return 2; fi
    local attrs
    attrs=$(lsattr -d "$path" 2>/dev/null) || return 2
    # Match only the attribute field; the path after it may contain a "C".
    [[ "${attrs%%[[:space:]]*}" == *C* ]] && return 0 || return 1
}

set_nocow() {
    local path="$1"
    chattr +C "$path" 2>/dev/null && return 0
    sudo chattr +C "$path" 2>/dev/null && return 0
    return 1
}

db_dir_has_existing_files() {
    local path="$1"
    local entries
    entries="$(find "$path" -mindepth 1 -maxdepth 3 2>/dev/null || true)"
    [[ -n "$entries" ]]
}

print_btrfs_existing_data_migration_hint() {
    local dir="$1"
    error "$dir already contains database files without nocow."
    error "chattr +C only affects new files; migrate the existing database files into a nocow directory before continuing."
    error "Stop Skadia, create a new directory with chattr +C, copy the database files there, then swap it into place."
}

FS_TYPE=$(detect_fs_type "$DATA_ROOT/")

case "$FS_TYPE" in
    btrfs)
        info "Filesystem: btrfs detected."
        info "PostgreSQL on btrfs requires nocow (Copy-on-Write disabled) to prevent"
        info "data corruption on crash or OOM. See: https://wiki.postgresql.org/wiki/Btrfs"

        NOCOW_NEEDED=false
        EXISTING_DB_WITHOUT_NOCOW=false
        for dir in "${DB_DIRS[@]}"; do
            if check_nocow "$dir"; then
                ok "$dir — nocow already set."
            elif db_dir_has_existing_files "$dir"; then
                print_btrfs_existing_data_migration_hint "$dir"
                EXISTING_DB_WITHOUT_NOCOW=true
            else
                NOCOW_NEEDED=true
                warn "$dir — nocow NOT set."
            fi
        done

        if $EXISTING_DB_WITHOUT_NOCOW; then
            exit 1
        fi

        if $NOCOW_NEEDED; then
            info "Setting nocow on database directories..."
            FAILED=false
            for dir in "${DB_DIRS[@]}"; do
                if ! check_nocow "$dir" 2>/dev/null; then
                    if set_nocow "$dir"; then
                        ok "$dir — nocow set."
                    else
                        error "$dir — failed to set nocow. Run manually:"
                        error "  sudo chattr +C $(canonicalize_path "$dir")"
                        FAILED=true
                    fi
                fi
            done

            if $FAILED; then
                echo ""
                error "Some directories could not be configured."
                error "PostgreSQL on btrfs WITHOUT nocow WILL corrupt data on OOM or crash."
                if [ -d "$DATA_ROOT/postgres/data" ]; then
                    warn "$DATA_ROOT/postgres/ already contains data. chattr +C only affects NEW files."
                    warn "To fix existing data:"
                    warn "  1. podman compose stop postgres"
                    warn "  2. sudo mkdir $DATA_ROOT/postgres-new && sudo chattr +C $DATA_ROOT/postgres-new"
                    warn "  3. sudo cp -a $DATA_ROOT/postgres/. $DATA_ROOT/postgres-new/"
                    warn "  4. sudo mv $DATA_ROOT/postgres $DATA_ROOT/postgres-old && sudo mv $DATA_ROOT/postgres-new $DATA_ROOT/postgres"
                    warn "  5. podman compose start postgres"
                    warn "  6. After verification: sudo rm -rf $DATA_ROOT/postgres-old"
                fi
                if $QUIET; then
                    exit 1
                fi
                if ! $QUIET; then
                    ask_yes_no "Continue anyway?" n
                    [ "$ANSWER" = "y" ] || exit 1
                fi
            fi
        else
            ok "All database directories have nocow set."
        fi
        ;;
    ext*|xfs|tmpfs)
        ok "Filesystem: $FS_TYPE — no special configuration needed."
        ;;
    zfs)
        warn "Filesystem: ZFS detected."
        warn "For PostgreSQL on ZFS, set recordsize=8K on the dataset:"
        warn "  zfs set recordsize=8K <pool>/skadia/postgres"
        warn "See: https://wiki.postgresql.org/wiki/ZFS"
        ;;
    ntfs|ntfs3|refs)
        if secure_env_is_windows_bash; then
            warn "Filesystem: Windows $FS_TYPE detected for SKADIA_DATA_ROOT."
            warn "Docker Desktop bind mounts on Windows drives work, but a native WSL2 Linux filesystem (ext4) offers better I/O performance and PostgreSQL crash durability."
        elif [ "${SKADIA_ALLOW_UNSAFE_DATA_ROOT:-false}" = "true" ]; then
            warn "Unsafe database filesystem override accepted for SKADIA_DATA_ROOT on $FS_TYPE."
        else
            error "SKADIA_DATA_ROOT is on unsafe filesystem $FS_TYPE for database storage."
            error "Use a native Linux filesystem (ext4, xfs, or btrfs with nocow), or set SKADIA_ALLOW_UNSAFE_DATA_ROOT=true after accepting the durability risk."
            exit 1
        fi
        ;;
    msdos|vfat|fat|fat32|exfat|fuseblk|nfs|nfs4|cifs|smb2|9p|fuse.sshfs|sshfs)
        if [ "${SKADIA_ALLOW_UNSAFE_DATA_ROOT:-false}" = "true" ]; then
            warn "Unsafe database filesystem override accepted for SKADIA_DATA_ROOT on $FS_TYPE."
        else
            error "SKADIA_DATA_ROOT is on unsafe filesystem $FS_TYPE for database storage."
            error "Use a native Linux filesystem (ext4, xfs, or btrfs with nocow), or set SKADIA_ALLOW_UNSAFE_DATA_ROOT=true after accepting the durability risk."
            exit 1
        fi
        ;;
    *)
        if [[ "$(uname -s)" == "Darwin" ]]; then
            ok "macOS/APFS — no special configuration needed."
        else
            info "Filesystem: $FS_TYPE — skipping filesystem checks."
        fi
        ;;
esac

# ─── Owner of the database directory ──────────────────────────────────────────
# After the filesystem checks: chattr only works for the owner.

# User and group number of "postgres" in the image of docker-compose.yml. The
# container starts as this user, so it cannot take over its directory itself.
POSTGRES_CONTAINER_ID=1000

# postgres_owner_command PATH [OPTION] — the command that repairs the owner by hand.
postgres_owner_command() {
    local path option="${2:+$2 }"
    path="$(printf '%q' "$(canonicalize_path "$1")")"
    if [ "${#_postgres_unshare[@]}" -gt 0 ]; then
        # unshare only changes files of this user and its containers.
        [ -O "$1" ] || printf 'sudo chown %s%s:%s %s && ' "$option" "$(id -u)" "$(id -g)" "$path"
        printf '%s ' "${_postgres_unshare[@]}"
    else
        printf 'sudo '
    fi
    printf 'chown %s%s:%s %s\n' "$option" "$POSTGRES_CONTAINER_ID" "$POSTGRES_CONTAINER_ID" "$path"
}

# set_postgres_owner PATH [COMMAND...] — runs chown through COMMAND. The mode
# keeps the directory readable for the checks of the next setup; it stays as it
# is when the owner cannot change.
set_postgres_owner() {
    local path="$1"
    shift
    "$@" chown "$POSTGRES_CONTAINER_ID:$POSTGRES_CONTAINER_ID" "$path" 2>/dev/null || return 1
    "$@" chmod 0755 "$path" 2>/dev/null || true
}

# postgres_dir_is_writable PATH — true if the database can write PATH, which
# belongs to another user, through the rights of its group or of all users.
postgres_dir_is_writable() {
    local group mode
    read -r group mode < <("${_postgres_unshare[@]}" stat -L -c '%g %a' "$1" 2>/dev/null) || return 1
    [ "$group" != "$POSTGRES_CONTAINER_ID" ] || mode="${mode%?}"
    [[ "$mode" == *[37] ]]
}

# prepare_postgres_owner — lets the database write its directory. Only an empty
# directory changes; one with files, or one setup cannot look into, never does.
# Setup acts only if it knows how containers see the user numbers of this
# machine. A wrong owner would lock the database out.
prepare_postgres_owner() {
    local dir="$DATA_ROOT/postgres"
    local checked="$dir"
    local empty=true
    local numbers owner

    # The virtual machine of the container runtime maps the owner there.
    if [ "$OS" = "Darwin" ] || secure_env_is_windows_bash; then
        return 0
    fi

    # The slash looks into the target of a link.
    if [ ! -r "$dir" ] || [ ! -x "$dir" ] || db_dir_has_existing_files "$dir/"; then
        empty=false
    fi

    _postgres_unshare=()
    numbers="$(skadia_container_user_numbers "$RUNTIME")"
    # Docker Desktop leaves the user numbers of WSL as they are.
    if [ "$numbers" = "desktop" ] && $WSL; then
        numbers="same"
    fi
    case "$numbers" in
        same) ;;
        unshare) _postgres_unshare=("$RUNTIME" unshare) ;;
        *)
            if $empty; then
                warn "$dir — setup does not know which owner the database needs with this $RUNTIME and changed nothing."
                if [ "$RUNTIME" = docker ] && ! skadia_docker_host_kind >/dev/null; then
                    warn "Docker does not answer. Start it, make sure you may use it, then run setup again."
                fi
                warn "If PostgreSQL does not start and reports \"Permission denied\", check in its container that user $POSTGRES_CONTAINER_ID can write /home/postgres/pgdata."
            else
                info "$dir — owner not checked: setup does not know which one the database needs with this $RUNTIME."
            fi
            return 0
            ;;
    esac

    if ! $empty; then
        [ ! -d "$dir/data" ] || checked="$dir/data"
        owner="$("${_postgres_unshare[@]}" stat -L -c %u "$checked" 2>/dev/null || true)"
        if [ -n "$owner" ] && [ "$owner" != "$POSTGRES_CONTAINER_ID" ]; then
            warn "$checked does not belong to the user of the database container. Setup does not change a directory with files."
            warn "Only if PostgreSQL does not start and reports \"Permission denied\", stop Skadia and run:"
            warn "  $(postgres_owner_command "$dir" -R)"
        fi
        return 0
    fi

    owner="$("${_postgres_unshare[@]}" stat -L -c %u "$dir" 2>/dev/null || true)"
    if [ "$owner" = "$POSTGRES_CONTAINER_ID" ]; then
        ok "$dir — belongs to the user of the database container."
        return 0
    fi
    info "Giving $dir to the user of the database container..."
    if set_postgres_owner "$dir" "${_postgres_unshare[@]}" || set_postgres_owner_with_sudo "$dir"; then
        ok "$dir — belongs to the user of the database container."
        return 0
    fi
    if postgres_dir_is_writable "$dir"; then
        warn "$dir — cannot change the owner. The database can write it through its mode, so setup goes on."
        return 0
    fi
    error "$dir — cannot change the owner, so PostgreSQL could not start. Run manually, then re-run setup:"
    error "  $(postgres_owner_command "$dir")"
    exit 1
}

# set_postgres_owner_with_sudo PATH — the same for a user who is not root and
# has no unshare. A quiet run never waits for a password.
set_postgres_owner_with_sudo() {
    if [ "${#_postgres_unshare[@]}" -gt 0 ] || [ "$(id -u)" = "0" ]; then
        return 1
    fi
    if $QUIET; then
        set_postgres_owner "$1" sudo -n
    else
        info "Only root can do that. sudo may ask for your password."
        set_postgres_owner "$1" sudo
    fi
}
prepare_postgres_owner
