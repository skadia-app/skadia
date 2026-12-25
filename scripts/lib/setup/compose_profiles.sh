#!/usr/bin/env bash
# Derives COMPOSE_PROFILES from the answers so far, without a step of its own.
set -euo pipefail

# ─── Compose profiles (derived from Steps 6, 8, 9, and 10) ───────────────────
# Setup-managed profiles: full-local-data, s3, ml, llm, proxy. Any other profile
# an operator added to COMPOSE_PROFILES is preserved unchanged.

_profiles="$(env_get "COMPOSE_PROFILES")"
if [ "$DEPLOYMENT_PROFILE" = "core" ]; then
    for _blocked_profile in full-local-data s3 ml llm; do
        _profiles="$(profile_list_remove "$_profiles" "$_blocked_profile")"
    done
else
    _profiles="$(profile_list_prepend_missing "$_profiles" "full-local-data")"
    if $GARAGE_INIT_REQUIRED; then
        _profiles="$(profile_list_append_missing "$_profiles" "s3")"
    else
        _profiles="$(profile_list_remove "$_profiles" "s3")"
    fi
    if $ML_ENABLED; then
        _profiles="$(profile_list_append_missing "$_profiles" "ml")"
    else
        _profiles="$(profile_list_remove "$_profiles" "ml")"
    fi
    if $LLM_ENABLED; then
        _profiles="$(profile_list_append_missing "$_profiles" "llm")"
    else
        _profiles="$(profile_list_remove "$_profiles" "llm")"
    fi
fi
if [ "$DEPLOYMENT_MODE" = "compose-server" ] && [ "$SERVER_TLS_MODE" != "external-proxy" ]; then
    _profiles="$(profile_list_append_missing "$_profiles" "proxy")"
else
    _profiles="$(profile_list_remove "$_profiles" "proxy")"
fi
# Leave COMPOSE_PROFILES absent when nothing is enabled and it was never set.
if [ -n "$_profiles" ] || env_key_exists "COMPOSE_PROFILES"; then
    env_set "COMPOSE_PROFILES" "$_profiles"
fi
PROFILES_LABEL="${_profiles:-none (core only)}"
ok "Compose profiles: ${PROFILES_LABEL}."

prepare_optional_runtime_dirs
ok "Profile-specific data directories ready."
