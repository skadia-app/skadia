#!/usr/bin/env bash
# Steps 5 and 6 of setup.sh: deployment mode, domain, HTTPS and reverse proxy.
set -euo pipefail

# ─── Step 5: Deployment mode ──────────────────────────────────────────────────

step "Step 5: Deployment mode"

_previous_deployment_mode="$(env_get "SKADIA_DEPLOYMENT_MODE")"
_mode_already_set=false
if ! $RECONFIG && env_is_set "SKADIA_DEPLOYMENT_MODE" && ! should_prompt_fresh_example_decision "SKADIA_DEPLOYMENT_MODE"; then
    DEPLOYMENT_MODE=$(env_get "SKADIA_DEPLOYMENT_MODE")
    skipped "Deployment mode ($DEPLOYMENT_MODE)"
    _mode_already_set=true
fi

if ! $_mode_already_set; then
    DEPLOYMENT_MODE="compose-local"
    if ! $QUIET; then
        echo ""
        echo "Deployment mode:"
        echo "  1) Private/local Compose install (localhost, built app container)"
        echo "  2) Server Compose install reachable from other machines (public HTTPS domain, LAN, or your own reverse proxy)"
        echo "  3) Development (Vite frontend on :5173)"
        echo ""
        ask_choice "Deployment mode" "$_previous_deployment_mode" compose-local compose-server development
        DEPLOYMENT_MODE="$ANSWER"
    fi
    env_set "SKADIA_DEPLOYMENT_MODE" "$DEPLOYMENT_MODE"
    ok "Deployment mode: $DEPLOYMENT_MODE"
fi

case "$DEPLOYMENT_MODE" in
    compose-local|compose-server|development) ;;
    *)
        error "SKADIA_DEPLOYMENT_MODE must be compose-local, compose-server, or development; got '$DEPLOYMENT_MODE'"
        exit 1
        ;;
esac

# ─── Step 6: Domain & URLs ────────────────────────────────────────────────────

step "Step 6: Domain & URLs"

if ! env_is_set "SKADIA_APP_PORT"; then
    env_set "SKADIA_APP_PORT" "8080"
fi
_configured_app_port="$(env_get "SKADIA_APP_PORT")"
_configured_app_port="${_configured_app_port:-8080}"

is_ipv4_address() {
    local value="$1"
    local IFS=.
    local -a parts
    [[ "$value" =~ ^[0-9]{1,3}(\.[0-9]{1,3}){3}$ ]] || return 1
    read -ra parts <<< "$value"
    for part in "${parts[@]}"; do
        [ "$part" -le 255 ] || return 1
    done
}

# trusted_proxy_cidrs_valid VALUE — empty, or comma-separated IPv4/IPv6
# addresses or prefixes without /0. The API performs the authoritative check.
trusted_proxy_cidrs_valid() {
    local raw="$1"
    local entry
    local addr
    local bits
    local -a entries
    [ -n "${raw//[[:space:],]/}" ] || return 0
    IFS=',' read -ra entries <<< "$raw"
    for entry in "${entries[@]}"; do
        entry="${entry//[[:space:]]/}"
        [ -n "$entry" ] || continue
        addr="${entry%%/*}"
        bits=""
        [ "$addr" = "$entry" ] || bits="${entry#*/}"
        if [ -n "$bits" ]; then
            [[ "$bits" =~ ^[0-9]{1,3}$ ]] && [ "$bits" -ge 1 ] || return 1
        fi
        if is_ipv4_address "$addr"; then
            [ -z "$bits" ] || [ "$bits" -le 32 ] || return 1
        elif [[ "$addr" == *:* ]] && ascii_matches "$addr" '^[0-9A-Fa-f:.]+$'; then
            [ -z "$bits" ] || [ "$bits" -le 128 ] || return 1
        else
            return 1
        fi
    done
}

trusted_proxy_answer_valid() { [ "$1" = "-" ] || trusted_proxy_cidrs_valid "$1"; }

# SERVER_TLS_MODE (compose-server only):
#   letsencrypt     public domain, HTTPS via the bundled Traefik proxy + Let's Encrypt
#   lan-http        local network, plain HTTP via the bundled Traefik proxy on port 80
#   external-proxy  operator-managed reverse proxy/TLS terminator, bundled proxy disabled
# infer_server_tls_mode — derives the access mode of a compose-server install
# created before SKADIA_SERVER_TLS_MODE existed. Earlier setup runs always added
# the proxy profile, so configured profiles without it mean an external proxy;
# a disabled TLS flag means plain HTTP; otherwise Let's Encrypt.
infer_server_tls_mode() {
    local profiles
    profiles="$(env_get "COMPOSE_PROFILES")"
    if [ -n "$profiles" ] && ! profile_list_contains "$profiles" "proxy"; then
        printf 'external-proxy\n'
    elif [ "$(env_get "TRAEFIK_TLS_ENABLED")" = "false" ]; then
        printf 'lan-http\n'
    else
        printf 'letsencrypt\n'
    fi
}

server_domain_valid() { [ -n "$1" ] && [ "$1" != "localhost" ]; }

SERVER_TLS_MODE=""
_tls_mode_prompted=false
if [ "$DEPLOYMENT_MODE" = "compose-server" ]; then
    _existing_tls_mode="${SKADIA_SERVER_TLS_MODE_FROM_ENV:-$(env_get "SKADIA_SERVER_TLS_MODE")}"
    if [ -z "$_existing_tls_mode" ] && [ "$_previous_deployment_mode" = "compose-server" ] && [ -z "$_setup_state_before" ]; then
        _existing_tls_mode="$(infer_server_tls_mode)"
        info "Existing server install without SKADIA_SERVER_TLS_MODE: detected '$_existing_tls_mode' from the current configuration."
    fi
    if [ -n "$SKADIA_SERVER_TLS_MODE_FROM_ENV" ] || { ! $RECONFIG && env_is_set "SKADIA_SERVER_TLS_MODE"; }; then
        SERVER_TLS_MODE="$_existing_tls_mode"
        skipped "Server access mode ($SERVER_TLS_MODE)"
    elif $QUIET; then
        SERVER_TLS_MODE="${_existing_tls_mode:-letsencrypt}"
    else
        _tls_mode_prompted=true
        echo ""
        echo "How will users reach this server?"
        echo "  1) Public domain with HTTPS via Let's Encrypt"
        echo "     Needs a public DNS name pointing at this host and ports 80/443 reachable from the internet."
        echo "  2) Local network only, plain HTTP on port 80 (bundled proxy, no TLS)"
        echo "     Passwords and sessions travel unencrypted — use only in trusted home/office networks."
        echo "  3) Behind my own reverse proxy / TLS terminator (bundled proxy disabled)"
        echo "     Skadia listens on SKADIA_APP_PORT; your proxy forwards requests to it."
        echo ""
        ask_choice "Server access mode" "$_existing_tls_mode" letsencrypt lan-http external-proxy
        SERVER_TLS_MODE="$ANSWER"
    fi
    case "$SERVER_TLS_MODE" in
        letsencrypt|lan-http|external-proxy) ;;
        *)
            error "SKADIA_SERVER_TLS_MODE must be letsencrypt, lan-http, or external-proxy; got '$SERVER_TLS_MODE'"
            exit 1
            ;;
    esac
    env_set "SKADIA_SERVER_TLS_MODE" "$SERVER_TLS_MODE"
fi

_domain_already_set=false
if [ "$DEPLOYMENT_MODE" = "compose-server" ] && ! $RECONFIG && env_is_set "DOMAIN"; then
    _existing_domain=$(env_get "DOMAIN")
    if [[ "$_existing_domain" != "localhost" ]]; then
        skipped "Domain ($_existing_domain)"
        _domain_already_set=true
        DOMAIN="$_existing_domain"
    fi
fi

if [ "$DEPLOYMENT_MODE" = "development" ]; then
    DOMAIN="localhost"
    env_set "DOMAIN" "$DOMAIN"
    env_set "TRAEFIK_ENTRYPOINT" "web"
    env_set "TRAEFIK_TLS_ENABLED" "false"
    env_set "TRAEFIK_CERTRESOLVER" ""
    env_set "SKADIA_APP_BIND" "127.0.0.1"
    env_set "APP_URL" "http://localhost:5173"
    env_set "FRONTEND_URL" "http://localhost:5173"
    if ! env_is_set "DEV_AUTH"; then
        env_set "DEV_AUTH" "false"
    fi
    ok "Development mode: Vite frontend URL configured, DEV_AUTH unchanged unless absent."
elif [ "$DEPLOYMENT_MODE" = "compose-local" ]; then
    DOMAIN="localhost"
    env_set "DOMAIN" "$DOMAIN"
    env_set "TRAEFIK_ENTRYPOINT" "web"
    env_set "TRAEFIK_TLS_ENABLED" "false"
    env_set "TRAEFIK_CERTRESOLVER" ""
    env_set "SKADIA_APP_BIND" "127.0.0.1"
    env_set "APP_URL" "http://localhost:${_configured_app_port}"
    env_set "FRONTEND_URL" "http://localhost:${_configured_app_port}"
    env_set "DEV_AUTH" "false"
    ok "Local Compose mode: HTTP only, built app container, DEV_AUTH disabled."
elif ! $_domain_already_set; then
    DOMAIN="$(env_get "DOMAIN")"
    if [ "$DOMAIN" = "localhost" ]; then
        DOMAIN=""
    fi
    case "$SERVER_TLS_MODE" in
        lan-http) _domain_prompt="Host name or IP address clients use on your network (e.g. 192.168.1.20 or skadia.lan)" ;;
        external-proxy) _domain_prompt="Host name your reverse proxy serves Skadia on (e.g. skadia.example.org)" ;;
        *) _domain_prompt="Public domain for Skadia (e.g. skadia.example.org)" ;;
    esac

    if ! $QUIET; then
        ask_value "$_domain_prompt" "$DOMAIN" server_domain_valid "Enter a host name or address other than localhost."
        DOMAIN="$ANSWER"
    fi
    if ! server_domain_valid "$DOMAIN"; then
        error "compose-server requires a non-localhost DOMAIN"
        exit 1
    fi
    env_set "DOMAIN" "$DOMAIN"
fi

if [ "$DEPLOYMENT_MODE" = "compose-server" ]; then
    env_set "DEV_AUTH" "false"
    case "$SERVER_TLS_MODE" in
        letsencrypt)
            ACME_EMAIL="${ACME_EMAIL:-$(env_get "ACME_EMAIL")}"
            if ! $QUIET && { $RECONFIG || [ -z "$ACME_EMAIL" ]; }; then
                ask_value "ACME email for Let's Encrypt" "$ACME_EMAIL"
                ACME_EMAIL="$ANSWER"
            fi
            if [ -n "$ACME_EMAIL" ]; then
                env_set "ACME_EMAIL" "$ACME_EMAIL"
                ok "ACME_EMAIL set."
            else
                warn "No ACME_EMAIL provided — set it manually in .env for TLS."
            fi
            env_set "TRAEFIK_ENTRYPOINT" "websecure"
            env_set "TRAEFIK_TLS_ENABLED" "true"
            env_set "TRAEFIK_CERTRESOLVER" "letsencrypt"
            env_set "SKADIA_APP_BIND" "127.0.0.1"
            env_set "APP_URL" "https://$DOMAIN"
            env_set "FRONTEND_URL" "https://$DOMAIN"
            render_https_redirect_config
            ok "Server Compose mode: domain=$DOMAIN, HTTPS via Let's Encrypt, DEV_AUTH disabled."
            warn "Making Skadia reachable from the internet is not recommended at this stage, see SECURITY.md."
            ;;
        lan-http)
            env_set "TRAEFIK_ENTRYPOINT" "web"
            env_set "TRAEFIK_TLS_ENABLED" "false"
            env_set "TRAEFIK_CERTRESOLVER" ""
            env_set "SKADIA_APP_BIND" "127.0.0.1"
            env_set "APP_URL" "http://$DOMAIN"
            env_set "FRONTEND_URL" "http://$DOMAIN"
            ok "Server Compose mode: http://$DOMAIN on port 80 via the bundled proxy, no TLS, DEV_AUTH disabled."
            warn "Plain HTTP: logins and sessions are not encrypted. Do not expose port 80 to the internet."
            ;;
        external-proxy)
            env_set "TRAEFIK_ENTRYPOINT" "web"
            env_set "TRAEFIK_TLS_ENABLED" "false"
            env_set "TRAEFIK_CERTRESOLVER" ""

            _existing_app_url="$(env_get "APP_URL")"
            _proxy_scheme="https"
            if [[ "$_existing_app_url" == http://* ]] && [ "$_existing_app_url" != "http://localhost:${_configured_app_port}" ]; then
                _proxy_scheme="http"
            fi
            _app_bind="$(env_get "SKADIA_APP_BIND")"
            _app_bind="${_app_bind:-127.0.0.1}"
            _trusted_proxies="$(env_get "TRUSTED_PROXY_CIDRS")"
            if ! $QUIET && { $RECONFIG || $_tls_mode_prompted || ! env_is_set "SKADIA_APP_BIND"; }; then
                ask_yes_no "Does your reverse proxy serve Skadia over HTTPS?" "$([ "$_proxy_scheme" = "http" ] && echo n || echo y)"
                _proxy_scheme="$([ "$ANSWER" = "y" ] && echo https || echo http)"
                echo "Address the Skadia app port binds to on this host:"
                echo "  127.0.0.1    — reverse proxy runs on this host (recommended)"
                echo "  <LAN IP>     — reverse proxy runs on another host; use this host's address on that network"
                echo "  0.0.0.0      — all interfaces (port ${_configured_app_port} serves plain HTTP on every network)"
                ask_value "Bind address" "$_app_bind" is_ipv4_address "Enter an IPv4 address such as 127.0.0.1, 192.168.1.20, or 0.0.0.0."
                _app_bind="$ANSWER"
                echo "Optional: IP addresses/CIDRs of your reverse proxy as seen by Skadia (comma-separated)."
                echo "Needed so login rate limits and audit logs see real client IPs. Leave empty to skip, '-' to clear."
                ask_value "Trusted proxy CIDRs" "$_trusted_proxies" trusted_proxy_answer_valid \
                    "Enter IPs or CIDRs such as 172.16.0.0/12 or 10.0.0.5, separated by commas (no /0)."
                _trusted_proxies="${ANSWER/#-/}"
            fi
            if ! trusted_proxy_cidrs_valid "$_trusted_proxies"; then
                error "TRUSTED_PROXY_CIDRS contains an invalid entry: '$_trusted_proxies'"
                exit 1
            fi
            if ! is_ipv4_address "$_app_bind"; then
                error "SKADIA_APP_BIND must be an IPv4 address; got '$_app_bind'"
                exit 1
            fi
            env_set "SKADIA_APP_BIND" "$_app_bind"
            env_set "TRUSTED_PROXY_CIDRS" "$_trusted_proxies"
            env_set "APP_URL" "${_proxy_scheme}://$DOMAIN"
            env_set "FRONTEND_URL" "${_proxy_scheme}://$DOMAIN"
            ok "Server Compose mode: ${_proxy_scheme}://$DOMAIN via your reverse proxy → ${_app_bind}:${_configured_app_port}, DEV_AUTH disabled."
            if [ "$_app_bind" != "127.0.0.1" ]; then
                warn "Port ${_configured_app_port} on ${_app_bind} serves plain HTTP. Ports published by the container runtime usually bypass host firewall rules — allow only your reverse proxy to reach it."
            fi
            if [ "$_proxy_scheme" = "http" ]; then
                warn "Plain HTTP: logins and sessions are not encrypted."
            fi
            ;;
    esac
fi
