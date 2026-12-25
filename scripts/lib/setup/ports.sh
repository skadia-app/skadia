#!/usr/bin/env bash
# Step 15 of setup.sh: ports that are already in use.
set -euo pipefail

# ─── Step 15: Port collision check ────────────────────────────────────────────

step "Step 15: Port collision check"

port_is_in_use() {
    local port="$1"
    local listeners
    case "$(uname -s 2>/dev/null || echo "")" in
        MINGW*|MSYS*|CYGWIN*)
            if command -v netstat >/dev/null 2>&1; then
                # Capture output before awk (avoids pipefail SIGPIPE on early exit)
                # and omit `-p tcp` so Windows IPv6 TCP listeners ([::]:port) are included.
                listeners="$(netstat -ano 2>/dev/null || true)"
                awk -v p=":${port}" '
                    { sub(/\r$/, "") }
                    $1 == "TCP" && length($2) >= length(p) && substr($2, length($2) - length(p) + 1) == p && ($3 == "0.0.0.0:0" || $3 == "[::]:0") {
                        found = 1
                        exit
                    }
                    END { exit found ? 0 : 1 }
                ' <<<"$listeners"
                return $?
            fi
            return 1
            ;;
        *)
            # Capture listener tables before matching: piping into grep -q under
            # pipefail can report a false "free" when the producer gets SIGPIPE.
            listeners="$(ss -tlnp 2>/dev/null || true)"
            grep -qE ":${port}([[:space:]]|$)" <<<"$listeners" && return 0
            listeners="$(netstat -tlnp 2>/dev/null || true)"
            grep -qE ":${port}([[:space:]]|$)" <<<"$listeners"
            return $?
            ;;
    esac
}

find_free_app_port() {
    local busy_port="$1"
    local candidate
    for candidate in 8088 8480 8081 8082 8083 8084 8085 8086 8087 8089 8090 8091 8092 8093 8094 8095 8096 8097 8098 8099; do
        [ "$candidate" = "$busy_port" ] && continue
        if ! port_is_in_use "$candidate"; then
            echo "$candidate"
            return 0
        fi
    done
    echo "8088"
}

port_answer_valid() {
    case "$1" in
        keep|KEEP|Keep) return 0 ;;
    esac
    [[ "$1" =~ ^[0-9]{1,5}$ ]] && [ "$1" -ge 1 ] && [ "$1" -le 65535 ]
}

_app_port="$(env_get "SKADIA_APP_PORT")"
_app_port="${_app_port:-8080}"
case "$_app_port" in
    ''|*[!0-9]*)
        warn "SKADIA_APP_PORT is not numeric ($_app_port); skipping app port collision check."
        _ports_to_check=()
        ;;
    *)
        if ! $QUIET && port_is_in_use "$_app_port"; then
            warn "Port $_app_port is already in use — Skadia may not start correctly."
            _suggested_port="$(find_free_app_port "$_app_port")"
            ask_value "Use alternative host port for Skadia (Enter to accept, enter a port, or 'keep')" "$_suggested_port" \
                port_answer_valid "Enter a port from 1 to 65535, or 'keep'."
            if [[ "$ANSWER" == [Kk]* ]]; then
                warn "Keeping occupied port $_app_port."
            else
                _old_app_port="$_app_port"
                _app_port="$ANSWER"
                env_set "SKADIA_APP_PORT" "$_app_port"
                for key in APP_URL FRONTEND_URL; do
                    if [ "$(env_get "$key")" = "http://localhost:${_old_app_port}" ]; then
                        env_set "$key" "http://localhost:${_app_port}"
                    fi
                done
                ok "Updated SKADIA_APP_PORT to $_app_port."
            fi
        fi
        case "$DEPLOYMENT_MODE" in
            compose-server)
                case "$SERVER_TLS_MODE" in
                    lan-http) _ports_to_check=(80 "$_app_port") ;;
                    external-proxy) _ports_to_check=("$_app_port") ;;
                    *) _ports_to_check=(80 443 "$_app_port") ;;
                esac
                ;;
            development)
                _ports_to_check=(5173 "$_app_port")
                ;;
            *)
                _ports_to_check=("$_app_port")
                ;;
        esac
        ;;
esac

if $LLM_ENABLED; then
    _ports_to_check+=(11434)
fi

# Rootless Podman can only publish ports at or above
# net.ipv4.ip_unprivileged_port_start; the bundled proxy needs 80 (and 443).
if [ "$RUNTIME" = "podman" ] && [ "$(id -u)" != "0" ] && [ -r /proc/sys/net/ipv4/ip_unprivileged_port_start ]; then
    _unpriv_start="$(tr -d '[:space:]' < /proc/sys/net/ipv4/ip_unprivileged_port_start)"
    for port in "${_ports_to_check[@]}"; do
        if [[ "$_unpriv_start" =~ ^[0-9]+$ ]] && [ "$port" -lt "$_unpriv_start" ]; then
            warn "Rootless Podman cannot publish port $port (unprivileged ports start at $_unpriv_start)."
            warn "Allow it with: sudo sysctl net.ipv4.ip_unprivileged_port_start=80 (persist it in /etc/sysctl.d/)."
            break
        fi
    done
fi

_port_ok=true
for port in "${_ports_to_check[@]}"; do
    if port_is_in_use "$port"; then
        warn "Port $port is already in use — Skadia may not start correctly."
        _port_ok=false
    fi
done
if $_port_ok && [ "${#_ports_to_check[@]}" -gt 0 ]; then
    _ports_label=""
    for port in "${_ports_to_check[@]}"; do
        if [ -z "$_ports_label" ]; then
            _ports_label="$port"
        else
            _ports_label="$_ports_label, $port"
        fi
    done
    ok "Ports $_ports_label are free."
fi
