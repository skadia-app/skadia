#!/usr/bin/env bash
# Questions of setup.sh. The calling script provides warn and error.
#
# Every question goes through one of these functions. They return the answer in
# ANSWER and ask again until it is valid. Never call them in $(...): there the
# end of the input would not stop setup.
set -euo pipefail

ANSWER=""

# ask PROMPT [s] — reads one line, hidden with "s". The end of the input stops
# setup, but a last line without a line break is still an answer.
ask() {
    ANSWER=""
    if ! read -r"${2:-}"p "$1" ANSWER && [ -z "$ANSWER" ]; then
        echo ""
        error "The input ended before all questions were answered."
        exit 1
    fi
    [ -z "${2:-}" ] || echo ""
    ANSWER="${ANSWER%$'\r'}"
}

# ask_choice PROMPT CURRENT NAME... — asks for the number of a NAME and returns
# the name. Enter chooses CURRENT, or the first NAME if CURRENT is none of them.
ask_choice() {
    local prompt="$1" current="$2" default=1 i
    shift 2
    for ((i = 1; i <= $#; i++)); do
        [ "${!i}" != "$current" ] || default="$i"
    done
    while true; do
        ask "$prompt [$default]: "
        ANSWER="${ANSWER:-$default}"
        if [[ "$ANSWER" =~ ^[1-9]$ ]] && [ "$ANSWER" -le "$#" ]; then
            ANSWER="${!ANSWER}"
            return
        fi
        warn "Enter a number from 1 to $#, or press Enter for $default."
    done
}

# ask_yes_no PROMPT DEFAULT — returns y or n; DEFAULT is the answer to Enter.
ask_yes_no() {
    local hint="[y/N]"
    [ "$2" = "n" ] || hint="[Y/n]"
    while true; do
        ask "$1 $hint: "
        case "${ANSWER:-$2}" in
            [Yy]*) ANSWER="y"; return ;;
            [Nn]*) ANSWER="n"; return ;;
        esac
        warn "Enter y or n, or press Enter for $2."
    done
}

# ask_value PROMPT CURRENT [CHECK HINT] — asks for a text. Enter keeps CURRENT;
# HINT is shown if the command CHECK rejects the answer. A rejected CURRENT is not
# suggested again.
ask_value() {
    while true; do
        ask "$1${2:+ [$2]}: "
        ANSWER="${ANSWER:-$2}"
        if "${3:-true}" "$ANSWER"; then return; fi
        warn "$4"
        [ "$ANSWER" != "$2" ] || set -- "$1" "" "${@:3}"
    done
}

not_empty() { [ -n "$1" ]; }
