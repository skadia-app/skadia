package outbound

import (
	"regexp"
	"strings"
)

// serviceNames are the names under which the containers of a Skadia
// installation reach each other. A new service in docker-compose.yml belongs
// here, so that no request a user configures reaches it.
var serviceNames = map[string]struct{}{
	"api":                  {},
	"api-setup":            {},
	"brouter":              {},
	"brouter-profile-init": {},
	"garage":               {},
	"litellm":              {},
	"martin":               {},
	"ml":                   {},
	"nats":                 {},
	"nats-box":             {},
	"ollama":               {},
	"postgres":             {},
	"proxy":                {},
	"tiles":                {},
	"traefik-acme":         {},
}

// containerName matches the name of a container, which reaches it like the name
// of its service.
var containerName = regexp.MustCompile(`^skadia-(.+?)(?:-[0-9]+)?$`)

// Service returns the service a canonical host name (see CanonicalHost) stands
// for: its own name or that of its container, also with the domain Podman adds.
// It is empty for every other host.
func Service(host string) string {
	host = strings.TrimSuffix(host, ".dns.podman")
	if match := containerName.FindStringSubmatch(host); match != nil {
		host = match[1]
	}
	if _, ok := serviceNames[host]; !ok {
		return ""
	}
	return host
}

// IsServiceName reports whether a canonical host name (see CanonicalHost)
// belongs to a container of a Skadia installation.
func IsServiceName(host string) bool { return Service(host) != "" }

// IsInternalName reports whether a canonical host name (see CanonicalHost)
// belongs to the installation itself: the local machine or one of its containers.
func IsInternalName(host string) bool { return IsLoopbackName(host) || IsServiceName(host) }

// IsLoopbackName reports whether a canonical host name (see CanonicalHost)
// stands for the local machine: localhost, every name below it and the names a
// hosts file usually gives the loopback addresses.
func IsLoopbackName(host string) bool {
	switch host {
	case "localhost", "localhost.localdomain", "ip6-localhost", "ip6-loopback":
		return true
	}
	return strings.HasSuffix(host, ".localhost")
}
