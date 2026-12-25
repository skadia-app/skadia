#!/usr/bin/env bash
# Step 9 of setup.sh: ML service and local LLM containers.
set -euo pipefail

# ─── Step 9: Optional services (ML / local LLM) ──────────────────────────────

step "Step 9: Optional services"

ML_ENABLED=false
LLM_ENABLED=false
_existing_profiles="$(env_get "COMPOSE_PROFILES")"
if [ "$DEPLOYMENT_PROFILE" = "core" ]; then
    info "Core profile: the ML service and local LLM containers are not available."
elif ! $RECONFIG && env_is_set "COMPOSE_PROFILES" && ! should_prompt_fresh_example_decision "COMPOSE_PROFILES"; then
    profile_list_contains "$_existing_profiles" "ml" && ML_ENABLED=true
    profile_list_contains "$_existing_profiles" "llm" && LLM_ENABLED=true
    skipped "Optional services (ML: $($ML_ENABLED && echo yes || echo no), local LLM: $($LLM_ENABLED && echo yes || echo no))"
elif $QUIET; then
    # Non-interactive runs never enable the heavy optional services on their own;
    # they keep whatever COMPOSE_PROFILES already requests.
    profile_list_contains "$_existing_profiles" "ml" && ML_ENABLED=true
    profile_list_contains "$_existing_profiles" "llm" && LLM_ENABLED=true
else
    # Fresh installs default to yes (Full); a reconfigure keeps the current choice.
    _ml_default="y"
    _llm_default="y"
    # shellcheck disable=SC2154  # set by an earlier step
    if $RECONFIG && env_is_set "COMPOSE_PROFILES" && ! $_env_looks_like_fresh_example && ! $_new_install; then
        profile_list_contains "$_existing_profiles" "ml" || _ml_default="n"
        profile_list_contains "$_existing_profiles" "llm" || _llm_default="n"
    fi
    echo ""
    echo "Optional services for the Full profile:"
    echo ""
    echo "  ML service (Compose profile 'ml')"
    echo "    Daily readiness score, activity clustering, semantic photo search (describe a photo in"
    echo "    words to find it), and — once an LLM provider is configured — draft gear entries"
    echo "    extracted from uploaded PDF receipts. Runs on the CPU; no GPU needed. Works with local"
    echo "    file storage and S3. The first build downloads PyTorch and takes noticeably longer."
    ask_yes_no "  Enable ML service?" "$_ml_default"
    [ "$ANSWER" = "n" ] || ML_ENABLED=true
    echo ""
    echo "  Local LLM containers (Compose profile 'llm')"
    echo "    Runs a local language-model server and broker on this machine for the experimental"
    echo "    AI chat assistant and document extraction, without an external provider. Local"
    echo "    models need several GB of disk space and RAM; CPU-only inference is slow."
    echo "    Not needed if you connect an external compatible LLM endpoint in the Admin UI."
    echo "    No model is included: after the first start, download one with"
    echo "    ./scripts/compose.sh exec ollama ollama pull <model> and select it in the Admin UI."
    echo "    Uses host port 127.0.0.1:11434 — stop any other local language-model server on that port."
    ask_yes_no "  Enable local LLM containers?" "$_llm_default"
    [ "$ANSWER" = "n" ] || LLM_ENABLED=true
fi
if [ "$DEPLOYMENT_PROFILE" = "full" ]; then
    ok "Optional services: ML $($ML_ENABLED && echo enabled || echo disabled), local LLM $($LLM_ENABLED && echo enabled || echo disabled)."
fi
