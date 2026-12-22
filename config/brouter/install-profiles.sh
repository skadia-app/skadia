#!/bin/sh
# Installs the shipped BRouter files into the persistent profiles directory
# that the router and the API share. Used by the brouter-profile-init service
# and by scripts/setup.sh.
#
# Usage: install-profiles.sh [--missing-only] SOURCE_DIR PROFILES_DIR [SEGMENTS_DIR]
#
# - Routing profiles (.brf) may be customized: only missing ones are copied.
# - lookups.dat belongs to the router and segment builder of this release, not
#   to the installation: it is replaced whenever it differs. The replaced file
#   is kept as lookups.dat.rollback-<lookup version>, a further one with other
#   content as .2, .3 and so on. The API deletes them after a while.
# - When replacing it fails, a usable old file stays with a warning: the API
#   and the router start with it, and the next start tries again.
# - --missing-only never replaces lookups.dat (setup.sh: the router of the
#   previous release may still run with it).
# - The router runs as an unprivileged user, so the files are made readable.
set -eu

missing_only=false
if [ "${1:-}" = --missing-only ]; then
    missing_only=true
    shift
fi
src="${1:?source directory missing}"
dest="${2:?profiles directory missing}"
segments="${3:-}"

mkdir -p "$dest"
tmp=""
trap '[ -z "$tmp" ] || rm -f "$tmp"' EXIT
trap 'exit 1' HUP INT TERM

# Copy to a temporary name first: a reader never sees a partial file. The name
# is unique, because setup.sh and the init container may run at the same time.
install_file() {
    tmp="$(mktemp "$dest/.install-profiles.XXXXXX")" || return 1
    if cp "$1" "$tmp" && chmod 0644 "$tmp" && mv -f "$tmp" "$2"; then
        tmp=""
        return 0
    fi
    rm -f "$tmp"
    tmp=""
    return 1
}

cannot_write() {
    echo "$1: cannot write $2. Check the owner, the permissions and the free space of $dest." >&2
}

# Replaces the lookup file $2 by $1 and keeps the old one for a rollback.
replace_lookups() {
    version="$(sed -n 's/^---lookupversion:\([0-9][0-9]*\).*/\1/p' "$2" | head -n 1)"
    backup="$2.rollback-${version:-unknown}"
    copy=1
    while [ -e "$backup" ] && ! cmp -s "$2" "$backup"; do
        copy=$((copy + 1))
        backup="$2.rollback-${version:-unknown}.$copy"
    done
    install_file "$2" "$backup" && install_file "$1" "$2" || return 1
    echo "BRouter lookups.dat replaced; the previous file is kept as $(basename "$backup")."
}

for file in "$src"/*; do
    [ -f "$file" ] || continue
    name="$(basename "$file")"
    target="$dest/$name"
    if [ -e "$target" ]; then
        if [ "$name" != lookups.dat ] || $missing_only; then
            continue
        fi
        if [ ! -f "$target" ]; then
            echo "ERROR: $target is not a regular file." >&2
            exit 1
        fi
        if cmp -s "$file" "$target" || replace_lookups "$file" "$target"; then
            continue
        fi
        if ! grep -q '^---lookupversion:[1-9]' "$target"; then
            cannot_write ERROR "$target"
            exit 1
        fi
        cannot_write WARNING "$target"
        echo "WARNING: BRouter keeps the previous lookups.dat and cannot use segments of the current format until it is replaced. The next start tries again." >&2
        continue
    fi
    if ! install_file "$file" "$target"; then
        cannot_write ERROR "$target"
        exit 1
    fi
done

# Adds permission $1 to $2. Changing a file of another owner fails; that is
# reported, not fatal, and only when other users really cannot read it.
allow() {
    chmod "$1" "$2" 2>/dev/null && return 0
    # The file type and the permissions of owner, group and others.
    case "$1:$(ls -ld "$2")" in
        a+rx:???????r?[xt]*|a+r:???????r*) ;;
        *) echo "Could not make $2 readable for the BRouter user." >&2 ;;
    esac
}

allow a+rx "$dest"
for file in "$dest"/*.brf "$dest/lookups.dat"; do
    if [ -f "$file" ]; then
        allow a+r "$file"
    fi
done
if [ -n "$segments" ] && [ -d "$segments" ]; then
    allow a+rx "$segments"
    for file in "$segments"/*.rd5; do
        if [ -f "$file" ]; then
            allow a+r "$file"
        fi
    done
fi
