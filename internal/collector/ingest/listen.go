// Package ingest receives the agent data on the gRPC listeners of cost-collector.
package ingest

import (
	"fmt"
	"net"
	"net/url"
	"path"
	"strconv"
	"strings"
)

// AuthMode tells whether a listener checks the agent token.
type AuthMode string

const (
	// AuthToken makes a listener require a valid agent token.
	AuthToken AuthMode = "token"
	// AuthNone makes a listener accept calls without a token.
	AuthNone AuthMode = "none"
)

// ListenSpec describes one gRPC listener.
type ListenSpec struct {
	// Raw is the original string of the spec.
	Raw string
	// Network is "tcp" or "unix".
	Network string
	// Address is the host:port or the socket path.
	Address string
	// Auth is the authentication mode of the listener.
	Auth AuthMode
}

// ParseListenSpec parses tcp://<host>:<port>[?auth=token|none] or unix://<absolute path>[?auth=token|none].
// The default auth mode is token for tcp and none for unix.
func ParseListenSpec(s string) (ListenSpec, error) {
	scheme, rest, ok := strings.Cut(s, "://")
	if !ok {
		return ListenSpec{}, fmt.Errorf("invalid listen spec %q: use tcp://<host>:<port> or unix://<absolute path>", s)
	}
	target, rawQuery, _ := strings.Cut(rest, "?")
	spec := ListenSpec{Raw: s, Network: scheme, Address: target}

	switch scheme {
	case "tcp":
		spec.Auth = AuthToken
		_, port, err := net.SplitHostPort(target)
		if err != nil {
			return ListenSpec{}, fmt.Errorf("invalid listen spec %q: %w", s, err)
		}
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 {
			return ListenSpec{}, fmt.Errorf("invalid listen spec %q: port must be a number from 1 to 65535", s)
		}
	case "unix":
		spec.Auth = AuthNone
		if !path.IsAbs(target) {
			return ListenSpec{}, fmt.Errorf("invalid listen spec %q: the socket path must be absolute", s)
		}
	default:
		return ListenSpec{}, fmt.Errorf("invalid listen spec %q: scheme must be tcp or unix", s)
	}

	query, err := url.ParseQuery(rawQuery)
	if err != nil {
		return ListenSpec{}, fmt.Errorf("invalid listen spec %q: %w", s, err)
	}
	for key, values := range query {
		if key != "auth" {
			return ListenSpec{}, fmt.Errorf("invalid listen spec %q: unknown option %q", s, key)
		}
		switch AuthMode(values[0]) {
		case AuthToken, AuthNone:
			spec.Auth = AuthMode(values[0])
		default:
			return ListenSpec{}, fmt.Errorf("invalid listen spec %q: auth must be token or none", s)
		}
	}
	return spec, nil
}
