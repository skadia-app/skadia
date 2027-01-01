package settings

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

var smtpDeliveryKeys = []string{
	"smtp.host",
	"smtp.port",
	"smtp.username",
	"smtp.password",
	"smtp.from",
	"smtp.tls",
	"smtp.allow_unencrypted_auth",
}

type SMTPDeliveryConfig struct {
	Host     string
	Port     int
	Username string
	Password string
	From     string
	TLSMode  string
	HasAuth  bool
	// AllowUnencryptedAuth permits the sign-in with TLSMode "none".
	AllowUnencryptedAuth bool
}

// SignsInUnencrypted reports whether the user name and the password cross the
// network without TLS. They do not when the mail server runs on this machine.
func (c SMTPDeliveryConfig) SignsInUnencrypted() bool {
	return c.HasAuth && c.TLSMode == "none" && !c.localHost()
}

// localHost knows the names that the mail client trusts without TLS. The email
// form has the same list (signsInUnencrypted in settingsValues.ts).
func (c SMTPDeliveryConfig) localHost() bool {
	return c.Host == "localhost" || c.Host == "127.0.0.1" || c.Host == "::1"
}

func parseSMTPDeliveryConfig(values map[string]string) (SMTPDeliveryConfig, error) {
	var missing []string
	cfg := SMTPDeliveryConfig{
		Host:     strings.TrimSpace(values["smtp.host"]),
		Username: strings.TrimSpace(values["smtp.username"]),
		Password: values["smtp.password"],
		From:     strings.TrimSpace(values["smtp.from"]),
		TLSMode:  strings.TrimSpace(values["smtp.tls"]),

		AllowUnencryptedAuth: values["smtp.allow_unencrypted_auth"] == "true",
	}
	if cfg.TLSMode == "" {
		cfg.TLSMode = "starttls"
	}
	if cfg.Host == "" {
		missing = append(missing, "smtp.host")
	}
	if cfg.From == "" {
		missing = append(missing, "smtp.from")
	}

	portRaw := strings.TrimSpace(values["smtp.port"])
	if portRaw == "" {
		missing = append(missing, "smtp.port")
	} else if port, err := strconv.Atoi(portRaw); err != nil || port < 1 || port > 65535 {
		return SMTPDeliveryConfig{}, fmt.Errorf("smtp.port must be between 1 and 65535: %w", ErrValidation)
	} else {
		cfg.Port = port
	}

	if len(missing) > 0 {
		return SMTPDeliveryConfig{}, fmt.Errorf("SMTP delivery requires %s: %w", strings.Join(missing, ", "), ErrValidation)
	}

	if (cfg.Username == "") != (cfg.Password == "") {
		return SMTPDeliveryConfig{}, fmt.Errorf("smtp.username and smtp.password must be configured together: %w", ErrValidation)
	}
	cfg.HasAuth = cfg.Username != "" && cfg.Password != ""
	if cfg.SignsInUnencrypted() && !cfg.AllowUnencryptedAuth {
		return cfg, errSMTPSignInNotAllowed
	}

	return cfg, nil
}

var errSMTPSignInNotAllowed = fmt.Errorf("SMTP sign-in without TLS requires smtp.allow_unencrypted_auth=true: %w", ErrValidation)

func validateSMTPDeliverySettings(values map[string]string) error {
	_, err := parseSMTPDeliveryConfig(values)
	return err
}

// EmailDeliveryConfigured reports whether settings are complete enough to send
// auth emails. It deliberately accepts unauthenticated SMTP relays: username
// and password must be either both present or both absent. A sign-in that
// Skadia refuses is not a delivery.
func (s *SettingsStore) EmailDeliveryConfigured() bool {
	_, ok := s.EmailDeliveryConfig()
	return ok
}

// EmailDeliveryConfig returns the mail settings, read together, and whether
// they are complete enough to send.
func (s *SettingsStore) EmailDeliveryConfig() (SMTPDeliveryConfig, bool) {
	cfg, err := parseSMTPDeliveryConfig(s.values(smtpDeliveryKeys...))
	return cfg, err == nil
}

// EmailDeliveryWarning says what an administrator should know about the mail
// settings when the server starts.
func (s *SettingsStore) EmailDeliveryWarning() string {
	cfg, err := parseSMTPDeliveryConfig(s.values(smtpDeliveryKeys...))
	switch {
	case errors.Is(err, errSMTPSignInNotAllowed):
		return "SMTP: no emails are sent, because signing in to the mail server without TLS is not allowed. Use TLS, or allow it with SMTP_ALLOW_UNENCRYPTED_AUTH=true or in the email settings"
	case err != nil:
		return ""
	case cfg.SignsInUnencrypted():
		return "SMTP: signing in without TLS is allowed (SMTP_ALLOW_UNENCRYPTED_AUTH), so the password and the emails are sent unencrypted"
	case cfg.TLSMode == "none" && !cfg.localHost():
		return "SMTP: TLS is off (SMTP_TLS=none), so the emails are sent unencrypted"
	case cfg.TLSMode == "starttls" && cfg.Port == 25 && cfg.HasAuth:
		return "SMTP: port 25 is used with STARTTLS. Earlier versions used port 587 instead. If emails do not arrive, set the port to 587 (SMTP_PORT)"
	}
	return ""
}
