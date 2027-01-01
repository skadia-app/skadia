#!/usr/bin/env bash
# Steps 11 to 14 of setup.sh: email, registration and the first administrator,
# with a note on database compression in between.
# shellcheck disable=SC2034  # variables shared with other parts of setup.sh
set -euo pipefail

# ─── Step 11: SMTP ────────────────────────────────────────────────────────────

step "Step 11: SMTP (optional)"

SMTP_CONFIGURED=false
if ! $RECONFIG && env_is_set "SMTP_HOST"; then
    skipped "SMTP ($(env_get SMTP_HOST))"
    SMTP_CONFIGURED=true
fi

_smtp_unchanged=", unchanged"
if ! $SMTP_CONFIGURED; then
    if ! $QUIET; then
        echo ""
        echo "Configure SMTP for email notifications?"
        echo "You can also configure this later in the Admin UI under System > Email."
        echo "  1) Configure now"
        echo "  2) Skip (configure later)"
        echo ""
        ask_choice "SMTP" skip configure skip
        if [ "$ANSWER" = "configure" ]; then
            ask_value "SMTP host" "$(env_get "SMTP_HOST")"
            _smtp_host="$ANSWER"
            _smtp_port="$(env_get "SMTP_PORT")"
            ask_value "SMTP port" "${_smtp_port:-587}"
            _smtp_port="$ANSWER"
            ask_value "SMTP username ('-' for none)" "$(env_get "SMTP_USERNAME")"
            _smtp_user="$ANSWER"
            _smtp_keep=""
            if [ "$_smtp_user" = "-" ]; then
                # The API does not accept a password without a username.
                _smtp_user=""
            elif env_is_set_or_file "SMTP_PASSWORD"; then
                _smtp_keep=" [keep current]"
            fi
            while true; do
                ask "SMTP password$_smtp_keep: " s
                _smtp_pass="$ANSWER"
                env_value_safe "$_smtp_pass" && break
                warn "$ENV_VALUE_SAFE_HINT"
                warn "Leave it empty and set the password in Admin UI > System > Email if it needs these characters."
                _smtp_pass=""
                ask_yes_no "Leave SMTP password empty?" n
                if [ "$ANSWER" = "y" ]; then
                    _smtp_keep=""
                    break
                fi
            done
            ask_value "SMTP from address" "$(env_get "SMTP_FROM")"
            _smtp_from="$ANSWER"
            echo "TLS mode:"
            echo "  1) starttls (default, port 587)"
            echo "  2) ssl (port 465)"
            echo "  3) none"
            ask_choice "TLS mode" "$(env_get "SMTP_TLS")" starttls ssl none
            _smtp_tls="$ANSWER"

            if [ -n "$_smtp_host" ]; then
                env_set "SMTP_HOST"     "$_smtp_host"
                env_set "SMTP_PORT"     "$_smtp_port"
                env_set "SMTP_USERNAME" "$_smtp_user"
                if [ -n "$_smtp_pass" ] || [ -z "$_smtp_keep" ]; then
                    env_set_secret "SMTP_PASSWORD" "$_smtp_pass"
                fi
                env_set "SMTP_FROM"     "$_smtp_from"
                env_set "SMTP_TLS"      "$_smtp_tls"
                ok "SMTP configured (host: $_smtp_host, port: $_smtp_port, tls: $_smtp_tls)."
                _smtp_unchanged=""
                if [ "$_smtp_tls" = "none" ] && [ -n "$_smtp_user" ] &&
                    [ "$(env_get "SMTP_ALLOW_UNENCRYPTED_AUTH")" != "true" ]; then
                    warn "Without TLS, Skadia signs in only to a mail server on localhost and otherwise sends no email."
                    warn "For a mail server in your own network, set SMTP_ALLOW_UNENCRYPTED_AUTH=true in .env. The password can then be read on the network."
                fi
            else
                warn "No SMTP host entered — skipping."
            fi
        elif env_is_set "SMTP_HOST"; then
            info "SMTP skipped — the existing settings stay."
        else
            info "SMTP skipped — configure later in Admin UI > System > Email."
        fi
    else
        info "SMTP skipped in quiet mode — configure in .env or Admin UI."
    fi
fi
SMTP_LABEL="not configured — use Admin UI"
if env_is_set "SMTP_HOST"; then
    _smtp_port="$(env_get "SMTP_PORT")"
    _smtp_tls="$(env_get "SMTP_TLS")"
    SMTP_LABEL="$(env_get "SMTP_HOST"):${_smtp_port:-587} (${_smtp_tls:-starttls}$_smtp_unchanged)"
fi

# ─── Step 12: Registration mode ───────────────────────────────────────────────

step "Step 12: Registration mode"

_reg_already_set=false
if ! $RECONFIG && env_is_set "REGISTRATION_MODE"; then
    skipped "Registration mode ($(env_get REGISTRATION_MODE))"
    _reg_already_set=true
    REG_LABEL=$(env_get "REGISTRATION_MODE")
fi

if ! $_reg_already_set; then
    REG_MODE="invite"
    if ! $QUIET; then
        echo ""
        echo "Registration mode:"
        echo "  1) Invite-only (default — admin creates accounts)"
        echo "  2) Open (anyone can register, email verification required)"
        echo "  3) Approval (anyone can register, admin must approve)"
        echo ""
        ask_choice "Registration mode" "$(env_get "REGISTRATION_MODE")" invite open approval
        REG_MODE="$ANSWER"
        if [ "$REG_MODE" = "open" ] && ! env_is_set "SMTP_HOST"; then
            echo ""
            warn "Open registration sends verification emails, but SMTP is not configured."
            warn "Sign-ups are rejected until SMTP is set up in .env or in Admin UI > System > Email."
            # An installation that is open already can have SMTP in the Admin UI.
            ask_yes_no "Use approval mode instead (admin approves new accounts, no email needed)?" \
                "$([ "$(env_get "REGISTRATION_MODE")" = "open" ] && echo n || echo y)"
            if [ "$ANSWER" = "y" ]; then
                REG_MODE="approval"
            else
                warn "Keeping open registration — configure SMTP before inviting users."
            fi
        fi
    fi
    env_set "REGISTRATION_MODE" "$REG_MODE"
    ok "Registration mode: $REG_MODE"
    REG_LABEL="$REG_MODE"
fi
if { $_reg_already_set || $QUIET; } && [ "$(env_get "REGISTRATION_MODE")" = "open" ] && ! env_is_set "SMTP_HOST"; then
    warn "REGISTRATION_MODE=open without SMTP in .env: sign-ups fail until SMTP is configured (Admin UI > System > Email)."
fi

# ─── Step 13: TimescaleDB compression ─────────────────────────────────────────

step "Step 13: TimescaleDB compression"

skipped "TimescaleDB compression is enabled by database migrations and can be changed later in Admin settings."
TS_LABEL="managed in Admin settings"

# ─── Step 14: Admin account ───────────────────────────────────────────────────

step "Step 14: Admin account"

ADMIN_LABEL="create in browser (first user becomes admin)"

# Mirrors the API rules (services/api/internal/auth/validation.go and the
# bootstrap checks in services/api/cmd/api/bootstrap_admin.go). The API refuses
# to start with a bootstrap admin it cannot create, so setup rejects early.
admin_username_valid() {
    local name="$1"
    local len
    len="$(byte_length "$name")"
    [ "$len" -ge 3 ] && [ "$len" -le 30 ] && ascii_matches "$name" '^[A-Za-z0-9][A-Za-z0-9_]*$'
}

# A conservative subset of the addresses the API accepts (net/mail dot-atoms).
admin_email_valid() {
    local email="$1"
    ascii_matches "$email" '^[A-Za-z0-9_%+-]+(\.[A-Za-z0-9_%+-]+)*@[A-Za-z0-9-]+(\.[A-Za-z0-9-]+)*$'
}

admin_password_problem() {
    local password="$1"
    local len
    len="$(byte_length "$password")"
    if [ "$len" -lt 10 ]; then
        echo "Password must be at least 10 characters."
    elif [ "$len" -gt 1000 ]; then
        echo "Password must be at most 1000 bytes."
    elif ! env_value_safe "$password"; then
        echo "$ENV_VALUE_SAFE_HINT"
    fi
}

_admin_already_set=false
if ! $RECONFIG && { env_is_set "BOOTSTRAP_ADMIN_USER" || env_is_set "BOOTSTRAP_ADMIN_EMAIL"; }; then
    _admin_already_set=true
    _existing_admin_email="$(env_get "BOOTSTRAP_ADMIN_EMAIL")"
    _existing_admin_user="$(env_get "BOOTSTRAP_ADMIN_USER")"
    if [ -z "$_existing_admin_email" ] && [[ "$_existing_admin_user" == *@* ]]; then
        _existing_admin_email="$_existing_admin_user"
    fi
    if [ -n "$_existing_admin_email" ]; then
        skipped "Admin account (${_existing_admin_user:-derived from email}, login: $_existing_admin_email)"
        ADMIN_LABEL="login with $_existing_admin_email${_existing_admin_user:+ (username $_existing_admin_user)}"
    elif postgres_cluster_initialized; then
        info "BOOTSTRAP_ADMIN_* only applies while no user exists and is ignored afterwards."
        info "An admin created from BOOTSTRAP_ADMIN_USER by an earlier version signs in with ${_existing_admin_user}@localhost."
        ADMIN_LABEL="existing install — an earlier bootstrap admin signs in with ${_existing_admin_user}@localhost"
    else
        warn "BOOTSTRAP_ADMIN_USER is set without BOOTSTRAP_ADMIN_EMAIL — the API will refuse to start until this is fixed."
        warn "Add BOOTSTRAP_ADMIN_EMAIL to .env (the admin signs in with this address), remove BOOTSTRAP_ADMIN_USER, or re-run with --reconfigure."
        ADMIN_LABEL="incomplete: BOOTSTRAP_ADMIN_EMAIL missing"
    fi
    if [ -n "$_existing_admin_email" ] && ! postgres_cluster_initialized; then
        _bootstrap_password="$(env_get_secret_or_file "BOOTSTRAP_ADMIN_PASSWORD")"
        _bootstrap_problem=""
        if [ -n "$_existing_admin_user" ] && [[ "$_existing_admin_user" != *@* ]] && ! admin_username_valid "$_existing_admin_user"; then
            _bootstrap_problem="BOOTSTRAP_ADMIN_USER must be 3-30 letters, digits, or underscores."
        elif ! admin_email_valid "$(printf '%s' "$_existing_admin_email" | tr '[:upper:]' '[:lower:]')"; then
            _bootstrap_problem="BOOTSTRAP_ADMIN_EMAIL is not a valid email address."
        elif [ -z "$_bootstrap_password" ]; then
            _bootstrap_problem="BOOTSTRAP_ADMIN_PASSWORD is empty."
        else
            _bootstrap_problem="$(admin_password_problem "$_bootstrap_password")"
        fi
        if [ -n "$_bootstrap_problem" ]; then
            warn "Bootstrap admin settings are invalid: $_bootstrap_problem"
            warn "The API refuses to start until BOOTSTRAP_ADMIN_* is fixed or removed (or re-run with --reconfigure)."
            ADMIN_LABEL="invalid: fix BOOTSTRAP_ADMIN_* in .env"
        fi
    fi
fi

if ! $_admin_already_set; then
    if ! $QUIET; then
        echo ""
        echo "Create initial admin account?"
        echo "Alternatively, the first user created in the browser becomes admin."
        echo "  1) Create now"
        echo "  2) Skip (create in browser)"
        echo ""
        ask_choice "Admin account" skip create skip
        if [ "$ANSWER" = "create" ]; then
            echo "Username: 3-30 characters, letters, digits, and underscores; must start with a letter or digit."
            ask_value "Admin username" "$(env_get "BOOTSTRAP_ADMIN_USER")" admin_username_valid "Invalid username — use 3-30 letters, digits, or underscores."
            _admin_user="$ANSWER"
            echo "You sign in with this email address (not the username)."
            ask_value "Admin email (used for login)" "$(env_get "BOOTSTRAP_ADMIN_EMAIL")" admin_email_valid "Enter a valid email address such as admin@example.org."
            _admin_email="$(printf '%s' "$ANSWER" | tr '[:upper:]' '[:lower:]')"
            echo "Password: at least 10 characters; no \$ # quotes, backticks, or backslashes."
            _admin_keep=""
            if env_is_set "BOOTSTRAP_ADMIN_PASSWORD_FILE" || [ -z "$(admin_password_problem "$(env_get "BOOTSTRAP_ADMIN_PASSWORD")")" ]; then
                _admin_keep=" [keep current]"
            fi
            while true; do
                ask "Admin password$_admin_keep: " s
                _admin_pass="$ANSWER"
                [ -n "$_admin_pass" ] || [ -z "$_admin_keep" ] || break
                _pw_problem="$(admin_password_problem "$_admin_pass")"
                if [ -n "$_pw_problem" ]; then
                    warn "$_pw_problem Try again."
                    continue
                fi
                ask "Confirm password: " s
                [ "$ANSWER" != "$_admin_pass" ] || break
                warn "Passwords do not match — try again."
            done

            # Ensure the block is present in .env
            if ! grep -q "^# Bootstrap admin" "$SETUP_ENV" 2>/dev/null && \
               ! grep -q "BOOTSTRAP_ADMIN_USER" "$SETUP_ENV" 2>/dev/null; then
                echo "" >> "$SETUP_ENV"
                echo "# Bootstrap admin (optional, consumed on first start when no users exist)" >> "$SETUP_ENV"
                echo "# SECURITY: Remove BOOTSTRAP_ADMIN_PASSWORD after first start" >> "$SETUP_ENV"
            fi
            env_set "BOOTSTRAP_ADMIN_USER"     "$_admin_user"
            env_set "BOOTSTRAP_ADMIN_EMAIL"    "$_admin_email"
            [ -z "$_admin_pass" ] || env_set_secret "BOOTSTRAP_ADMIN_PASSWORD" "$_admin_pass"
            ok "Admin account set: $_admin_user — sign in with $_admin_email."
            warn "SECURITY: Remove BOOTSTRAP_ADMIN_PASSWORD from .env after first start."
            ADMIN_LABEL="login with $_admin_email (username $_admin_user)"
        elif env_is_set "BOOTSTRAP_ADMIN_USER" || env_is_set "BOOTSTRAP_ADMIN_EMAIL"; then
            info "Admin account skipped — the existing settings stay."
            ADMIN_LABEL="unchanged — BOOTSTRAP_ADMIN_* in .env"
        else
            info "Admin account skipped — first user registered in browser becomes admin."
        fi
    else
        info "Admin account skipped in quiet mode."
    fi
fi
