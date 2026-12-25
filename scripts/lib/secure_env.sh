#!/usr/bin/env bash
set -euo pipefail

_secure_env_lib_dir="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
# shellcheck source=scripts/lib/secure_temp.sh
source "$_secure_env_lib_dir/secure_temp.sh"

secure_env_is_windows_bash() {
    case "$(uname -s 2>/dev/null || echo "")" in
        MINGW*|MSYS*|CYGWIN*) return 0 ;;
        *) return 1 ;;
    esac
}

_secure_env_warn_windows_mode_once() {
    local file="$1"
    local mode="$2"
    if [ "${_SECURE_ENV_WINDOWS_MODE_WARNED:-false}" != "true" ]; then
        _SECURE_ENV_WINDOWS_MODE_WARNED=true
        # A caller that edits a copy names the file the user knows.
        file="${SECURE_ENV_LABEL:-$file}"
        echo "WARN: $file permissions are ${mode:-non-POSIX} on Windows; POSIX 0600 is not enforced by Windows filesystems. Ensure $file is on an ACL-protected drive (NTFS/ReFS) restricted to your user." >&2
    fi
}

secure_env_stat_mode() {
    local file="$1"
    stat -c '%a' "$file" 2>/dev/null || stat -f '%Lp' "$file" 2>/dev/null || echo ""
}

secure_env_ensure_private() {
    local file="$1"
    local quiet="${2:-false}"
    local mode

    if [ ! -e "$file" ]; then
        (umask 077 && : > "$file")
    fi
    mode="$(secure_env_stat_mode "$file")"
    if [ "$quiet" = "true" ] && [ -n "$mode" ] && [ "$mode" != "600" ]; then
        if secure_env_is_windows_bash; then
            _secure_env_warn_windows_mode_once "$file" "$mode"
            return 0
        fi
        echo "ERROR: $file permissions are $mode; expected 600." >&2
        return 1
    fi
    chmod 0600 "$file" 2>/dev/null || {
        if secure_env_is_windows_bash; then
            _secure_env_warn_windows_mode_once "$file" "$mode"
            return 0
        fi
        if [ "$quiet" = "true" ]; then
            echo "ERROR: cannot set private permissions on $file" >&2
            return 1
        fi
        echo "WARN: cannot set private permissions on $file; fix permissions manually." >&2
        return 1
    }

    mode="$(secure_env_stat_mode "$file")"
    if [ -n "$mode" ] && [ "$mode" != "600" ]; then
        if secure_env_is_windows_bash; then
            _secure_env_warn_windows_mode_once "$file" "$mode"
            return 0
        fi
        echo "ERROR: $file permissions are $mode; expected 600." >&2
        return 1
    fi
}

# secure_env_get_raw FILE KEY — prints the text after "=" as it is written. Use
# it to copy or edit a value, so that quotes, escapes and "$" keep their meaning.
secure_env_get_raw() {
    local line
    line="$(grep -m 1 "^$2=" "$1" 2>/dev/null)" || return 0
    line="${line%$'\r'}"
    printf '%s\n' "${line#*=}"
}

# secure_env_get FILE KEY — prints the value without quotes and comment. Use it to
# decide, compare and display. "$" is not expanded.
secure_env_get() {
    _secure_env_value "$(secure_env_get_raw "$1" "$2")"
}

secure_env_is_set() {
    [ -n "$(secure_env_get "$1" "$2")" ]
}

# secure_env_require_unique_keys FILE — fails when FILE defines a key more than
# once with different text. Compose uses the last definition and secure_env_get
# the first one, so a caller could take a secret for missing and replace it.
secure_env_require_unique_keys() {
    local keys
    [ -f "$1" ] || return 0
    keys="$(awk '
        /^[[:space:]]*[A-Za-z_][A-Za-z0-9_]*=/ {
            sub(/\r$/, "")
            sub(/^[[:space:]]+/, "")
            key = substr($0, 1, index($0, "=") - 1)
            if (!(key in line)) line[key] = $0
            else if (line[key] != $0 && !reported[key]++) printf " %s", key
        }' "$1")"
    [ -n "$keys" ] || return 0
    echo "ERROR: ${SECURE_ENV_LABEL:-$1} defines these keys more than once in different ways:$keys" >&2
    echo "Keep one line for each of them, then run this script again." >&2
    return 1
}

# secure_env_require_readable_secrets FILE — fails when FILE defines a password or
# key in a way that Compose reads and secure_env_get does not. A caller would take
# it for missing, and its generated value would replace the one in use.
secure_env_require_readable_secrets() {
    local keys
    [ -f "$1" ] || return 0
    if [ "$(head -c 3 "$1")" = $'\xef\xbb\xbf' ]; then
        echo "ERROR: ${SECURE_ENV_LABEL:-$1} starts with a byte order mark, which hides its first line from this script." >&2
        echo "Save the file as UTF-8 without BOM, then run this script again." >&2
        return 1
    fi
    keys="$(awk '
        /^[[:space:]]*(export[[:space:]]+)?[A-Za-z_][A-Za-z0-9_]*[[:space:]]*[=:]/ && !/^[A-Za-z_][A-Za-z0-9_]*=/ {
            sub(/^[[:space:]]+/, "")
            sub(/^export[[:space:]]+/, "")
            sub(/[[:space:]]*[=:].*/, "")
            if (/(KEY|SECRET|PASSWORD|TOKEN|ENCRYPTION_KEY_PREVIOUS)(_FILE)?$/ && !reported[$0]++) printf " %s", $0
        }' "$1")"
    [ -n "$keys" ] || return 0
    echo "ERROR: ${SECURE_ENV_LABEL:-$1} defines these keys in a way this script does not read:$keys" >&2
    echo "Write each of them as KEY=value, without spaces or \"export\" before it, then run this script again." >&2
    return 1
}

# _secure_env_value TEXT — prints the value of the TEXT after "=". Text that is
# not fully understood (open quote, other escapes such as \n) is printed as it is.
_secure_env_value() {
    local text="$1"
    local value
    local single="^[[:space:]]*'([^']*)'[[:space:]]*(#.*)?\$"
    local double='^[[:space:]]*"(([^"\]|\\["\$])*)"[[:space:]]*(#.*)?$'

    if [[ "$text" =~ $single ]]; then
        text="${BASH_REMATCH[1]}"
    elif [[ "$text" =~ $double ]]; then
        text="${BASH_REMATCH[1]}"
        value=""
        while [[ "$text" == *\\* ]]; do
            value+="${text%%\\*}"
            text="${text#*\\}"
            value+="${text:0:1}"
            text="${text:1}"
        done
        text="$value$text"
    elif [[ ! "$text" =~ ^[[:space:]]*[\"\'] ]]; then
        text="${text%%[[:space:]]#*}"
        text="${text#"${text%%[![:space:]]*}"}"
        text="${text%"${text##*[![:space:]]}"}"
    fi
    printf '%s\n' "$text"
}

secure_env_tmp_dir_for_file() {
    local file="$1"
    local dir
    local base

    dir="$(dirname "$file")"
    base="$(basename "$file")"
    mkdir -p "$dir"
    if ! command -v mktemp >/dev/null 2>&1; then
        echo "ERROR: mktemp is required to update $file safely." >&2
        return 1
    fi
    (umask 077 && mktemp -d "$dir/.${base}.tmp.XXXXXXXXXX")
}

secure_env_set() {
    local file="$1"
    local key="$2"
    local value="$3"
    local quiet="${4:-false}"
    local lines
    local tmpdir
    local tmp
    local value_file

    secure_env_ensure_private "$file" "$quiet"
    # A line that already has this value keeps its quotes and comment. An empty
    # value is always written: Compose can take the comment in "KEY= # x" for it.
    lines="$(grep "^${key}=" "$file" 2>/dev/null || true)"
    if [ -n "$value" ] && [ "$(secure_env_get "$file" "$key")" = "$value" ]; then
        [[ "$lines" == *$'\n'* ]] || return 0
        value="$(secure_env_get_raw "$file" "$key")"
    fi
    tmpdir="$(secure_env_tmp_dir_for_file "$file")"
    tmp="$tmpdir/env"
    value_file="$tmpdir/value"
    printf '%s' "$value" > "$value_file"
    chmod 0600 "$value_file"
    # Two passes over the same file: the first records whether an active KEY=
    # line exists. The first active line is replaced and later active
    # duplicates are dropped; a commented-out "# KEY=" template line is only
    # activated when no active line exists, and then only the first one, so
    # documentation examples never turn into duplicate keys. A replaced line
    # keeps a trailing CR so files with CRLF endings stay consistent.
    awk -v key="$key" -v value_file="$value_file" '
        BEGIN {
            if ((getline value < value_file) < 0) {
                value = ""
            }
            close(value_file)
            written = 0
            has_active = 0
        }
        NR == FNR {
            if ($0 ~ "^" key "=") {
                has_active = 1
            }
            next
        }
        $0 ~ "^" key "=" {
            if (!written) {
                print key "=" value (/\r$/ ? "\r" : "")
                written = 1
            }
            next
        }
        !has_active && !written && $0 ~ "^#[[:space:]]*" key "=" {
            print key "=" value (/\r$/ ? "\r" : "")
            written = 1
            next
        }
        { print }
        END {
            if (!written) {
                print key "=" value
            }
        }
    ' "$file" "$file" > "$tmp"
    rm -f "$value_file"
    chmod 0600 "$tmp"
    mv "$tmp" "$file"
    rmdir "$tmpdir" 2>/dev/null || rm -rf "$tmpdir"
}

secure_env_install_from_example() {
    local example="$1"
    local target="$2"
    local tmpdir
    local tmp

    tmpdir="$(secure_env_tmp_dir_for_file "$target")"
    tmp="$tmpdir/env"
    if [ -f "$example" ]; then
        (umask 077 && cp "$example" "$tmp")
    else
        (umask 077 && : > "$tmp")
    fi
    chmod 0600 "$tmp"
    mv "$tmp" "$target"
    rmdir "$tmpdir" 2>/dev/null || rm -rf "$tmpdir"
    chmod 0600 "$target"
}
