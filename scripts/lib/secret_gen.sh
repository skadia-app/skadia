#!/usr/bin/env bash
# Random secret generation shared by setup.sh and init-garage.sh.
set -euo pipefail

# skadia_secret_generator_available — returns 0 when at least one supported
# random-hex generator (openssl, xxd, od) is installed.
skadia_secret_generator_available() {
    command -v openssl >/dev/null 2>&1 \
        || command -v xxd >/dev/null 2>&1 \
        || command -v od >/dev/null 2>&1
}

# gen_hex_bytes N — prints N random bytes as lowercase hex without CR/LF.
# Prints nothing when no generator is available; callers must treat that as fatal.
gen_hex_bytes() {
    local bytes="$1"
    local raw=""
    if command -v openssl >/dev/null 2>&1; then
        raw="$(openssl rand -hex "$bytes" 2>/dev/null || true)"
    fi
    if [ -z "$(printf '%s' "$raw" | tr -d '\r\n')" ] && command -v xxd >/dev/null 2>&1; then
        raw="$(head -c "$bytes" /dev/urandom | xxd -p 2>/dev/null || true)"
    fi
    if [ -z "$(printf '%s' "$raw" | tr -d '\r\n')" ] && command -v od >/dev/null 2>&1; then
        raw="$(head -c "$bytes" /dev/urandom | od -v -An -tx1 2>/dev/null | tr -d ' \t' || true)"
    fi
    printf '%s' "$raw" | tr -d '\r\n'
}

# gen_secret — 32 random bytes as hex (64 chars).
gen_secret() {
    gen_hex_bytes 32
}

# gen_garage_access_key — Garage-compatible access key ID (GK + 24 hex chars).
gen_garage_access_key() {
    local suffix
    suffix="$(gen_hex_bytes 12)"
    if [ -n "$suffix" ]; then
        printf 'GK%s\n' "$suffix"
    fi
}
