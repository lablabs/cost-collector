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
	u, err := url.Parse(s)
	if err != nil {
		return ListenSpec{}, fmt.Errorf("invalid listen spec %q: %w", s, err)
	}
	if !strings.HasPrefix(s, "tcp://") && !strings.HasPrefix(s, "unix://") || u.Opaque != "" {
		return ListenSpec{}, fmt.Errorf("invalid listen spec %q: use tcp://<host>:<port> or unix://<absolute path>", s)
	}
	// url.Parse drops an empty fragment ("x#"), so also look for the "#" itself.
	if u.Fragment != "" || strings.Contains(s, "#") {
		return ListenSpec{}, fmt.Errorf("invalid listen spec %q: a fragment is not allowed", s)
	}
	spec := ListenSpec{Raw: s, Network: u.Scheme}

	switch u.Scheme {
	case "tcp":
		spec.Auth = AuthToken
		spec.Address = u.Host
		if u.Path != "" || u.User != nil {
			return ListenSpec{}, fmt.Errorf("invalid listen spec %q: use tcp://<host>:<port>", s)
		}
		_, port, err := net.SplitHostPort(u.Host)
		if err != nil {
			return ListenSpec{}, fmt.Errorf("invalid listen spec %q: %w", s, err)
		}
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 || strings.TrimLeft(port, "0123456789") != "" {
			return ListenSpec{}, fmt.Errorf("invalid listen spec %q: port must be a number from 1 to 65535", s)
		}
	case "unix":
		spec.Auth = AuthNone
		if u.Host != "" || !path.IsAbs(u.Path) {
			return ListenSpec{}, fmt.Errorf("invalid listen spec %q: the socket path must be absolute", s)
		}
		spec.Address = path.Clean(u.Path)
		if spec.Address == "/" {
			return ListenSpec{}, fmt.Errorf("invalid listen spec %q: the socket path must name a file", s)
		}
	default:
		return ListenSpec{}, fmt.Errorf("invalid listen spec %q: scheme must be tcp or unix", s)
	}

	for key, values := range u.Query() {
		if key != "auth" {
			return ListenSpec{}, fmt.Errorf("invalid listen spec %q: unknown option %q", s, key)
		}
		if len(values) != 1 {
			return ListenSpec{}, fmt.Errorf("invalid listen spec %q: option %q must appear once", s, key)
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
