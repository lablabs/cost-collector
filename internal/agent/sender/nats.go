package sender

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"math/rand/v2"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/lablabs/cost-collector/internal/identity"
)

const (
	// NATSSubjectPrefix is the subject prefix of agent data. The full subject adds the tenant ID.
	NATSSubjectPrefix = "cost.agent.v1.data."

	defaultPublishTimeout   = 10 * time.Second
	defaultCloseTimeout     = 5 * time.Second
	defaultReconnectWait    = 2 * time.Second
	defaultMaxReconnectWait = 30 * time.Second
)

// errNATSClosed is the error of a Send on a closed connection.
var errNATSClosed = errors.New("NATS connection is closed")

// NATSConfig holds the settings of the NATS sender.
type NATSConfig struct {
	// URL is the NATS server URL, for example nats://collector:4222 or wss://nats.example.com:443.
	URL string
	// Token is the JWT sent as the NATS token.
	Token string
	// TenantID is the tenant of the agent (--tenant-id). It is the last subject token and the inbox prefix token.
	TenantID string
	// ClusterID is the cluster ID in the report ID, which is the JetStream dedup ID.
	ClusterID string
	// CAFile is a CA bundle that verifies the server certificate. Empty means system roots.
	CAFile string
	// PublishTimeout limits one publish when the Send ctx has no deadline. Zero means 10 s.
	PublishTimeout time.Duration
	// CloseTimeout limits the drain in Close. Zero means 5 s.
	CloseTimeout time.Duration
	// ReconnectWait is the first wait between two connect attempts. It doubles up to MaxReconnectWait. Zero means 2 s.
	ReconnectWait time.Duration
	// MaxReconnectWait is the longest wait between two connect attempts. Zero means 30 s.
	MaxReconnectWait time.Duration
}

// natsSender publishes reports to JetStream on one NATS connection that it opens on the first Send.
type natsSender struct {
	cfg     NATSConfig
	subject string
	opts    []nats.Option
	log     logr.Logger
	// closing is true after Close starts. The closed callback reads it to tell an expected close.
	closing atomic.Bool
	closed  chan struct{}
	// lastAuthErr is the last NATS auth error since the last connect. Nil means no auth error.
	lastAuthErr atomic.Pointer[error]

	mu sync.Mutex
	nc *nats.Conn
	js jetstream.JetStream
}

// NewNATSSender checks cfg and returns a Sender. It connects to cfg.URL on the first Send.
// A server that is down or rejects the token does not close the connection: it retries without a limit.
func NewNATSSender(cfg NATSConfig, log logr.Logger) (Sender, error) {
	var errs []error
	if cfg.URL == "" {
		errs = append(errs, errors.New("NATS URL must not be empty"))
	}
	if cfg.Token == "" {
		errs = append(errs, errors.New("NATS token must not be empty"))
	}
	errs = append(errs, identity.ValidSubjectToken("tenant_id", cfg.TenantID),
		identity.ValidSubjectToken("cluster_id", cfg.ClusterID))
	if err := errors.Join(errs...); err != nil {
		return nil, err
	}
	if cfg.PublishTimeout <= 0 {
		cfg.PublishTimeout = defaultPublishTimeout
	}
	if cfg.CloseTimeout <= 0 {
		cfg.CloseTimeout = defaultCloseTimeout
	}
	if cfg.ReconnectWait <= 0 {
		cfg.ReconnectWait = defaultReconnectWait
	}
	if cfg.MaxReconnectWait <= 0 {
		cfg.MaxReconnectWait = defaultMaxReconnectWait
	}
	n := &natsSender{
		cfg:     cfg,
		subject: NATSSubjectPrefix + cfg.TenantID,
		log:     log,
		closed:  make(chan struct{}),
	}
	n.opts = []nats.Option{
		nats.Name("cost-agent"),
		nats.Token(cfg.Token),
		// The callout allows the tenant to subscribe to _INBOX.<tenant_id>.> only. JetStream acks use the inbox.
		nats.CustomInboxPrefix("_INBOX." + cfg.TenantID),
		nats.MaxReconnects(-1),
		// Use only cfg.URL. The collector pod addresses are not reachable from outside its cluster.
		nats.IgnoreDiscoveredServers(),
		nats.RetryOnFailedConnect(true),
		// Without this option, two auth errors in a row close the connection for good.
		nats.IgnoreAuthErrorAbort(),
		nats.CustomReconnectDelay(n.reconnectDelay),
		nats.ConnectHandler(n.onConnect),
		nats.DisconnectErrHandler(n.onDisconnect),
		nats.ReconnectHandler(n.onReconnect),
		nats.ReconnectErrHandler(n.onReconnectErr),
		nats.ErrorHandler(n.onError),
		nats.ClosedHandler(n.onClosed),
	}
	if cfg.CAFile != "" {
		pool, err := loadCAPool(cfg.CAFile)
		if err != nil {
			return nil, err
		}
		n.opts = append(n.opts, nats.Secure(&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}))
	}
	return n, nil
}

// onConnect logs the first connect and clears the last auth error.
func (n *natsSender) onConnect(nc *nats.Conn) {
	n.lastAuthErr.Store(nil)
	n.log.Info("connected to NATS", "url", nc.ConnectedUrlRedacted())
}

// onDisconnect logs a lost connection and keeps an auth error.
func (n *natsSender) onDisconnect(_ *nats.Conn, err error) {
	n.trackAuthErr(err)
	n.log.Info("disconnected from NATS", "reason", errString(err))
}

// onReconnect logs a new connection and clears the last auth error.
func (n *natsSender) onReconnect(nc *nats.Conn) {
	n.lastAuthErr.Store(nil)
	n.log.Info("reconnected to NATS", "url", nc.ConnectedUrlRedacted())
}

// onReconnectErr logs a failed connect attempt and keeps an auth error. A rejected login comes here.
func (n *natsSender) onReconnectErr(_ *nats.Conn, err error) {
	n.trackAuthErr(err)
	n.log.Info("NATS connect attempt failed", "reason", errString(err))
}

// trackAuthErr keeps err as the last auth error when the server rejected the token or its permissions.
func (n *natsSender) trackAuthErr(err error) {
	if isNATSAuthErr(err) {
		n.lastAuthErr.Store(&err)
	}
}

// isNATSAuthErr reports whether err is a rejected login, an expired or revoked user JWT, or a permission violation.
func isNATSAuthErr(err error) bool {
	return errors.Is(err, nats.ErrAuthorization) || errors.Is(err, nats.ErrAuthExpired) ||
		errors.Is(err, nats.ErrAuthRevoked) || errors.Is(err, nats.ErrPermissionViolation)
}

// sendError wraps a non-permanent Send error with ErrTokenRejected after an auth error, else with ErrUnreachable.
func (n *natsSender) sendError(err error) error {
	if err == nil || IsPermanent(err) {
		return err
	}
	if n.lastAuthErr.Load() != nil {
		return fmt.Errorf("%w: %w", ErrTokenRejected, err)
	}
	return fmt.Errorf("%w: %w", ErrUnreachable, err)
}

// onError logs an asynchronous NATS error and keeps an auth error. A publish permission violation comes here. The user JWT from the collector expires each hour (or at token exp).
// The server then closes the connection and the agent logs in again, so that event is an info log.
func (n *natsSender) onError(_ *nats.Conn, _ *nats.Subscription, err error) {
	n.trackAuthErr(err)
	if errors.Is(err, nats.ErrAuthExpired) {
		n.log.Info("NATS login expired, logging in again", "reason", errString(err))
		return
	}
	n.log.Error(err, "NATS error")
}

// reconnectDelay returns the wait before the next connect attempt: it doubles from ReconnectWait up to
// MaxReconnectWait, plus a random jitter up to ReconnectWait. attempts counts the tries since the last connect.
func (n *natsSender) reconnectDelay(attempts int) time.Duration {
	d := n.cfg.MaxReconnectWait
	if shift := attempts - 1; shift >= 0 && shift < 16 {
		d = min(n.cfg.ReconnectWait<<shift, d)
	}
	return d + rand.N(n.cfg.ReconnectWait) //nolint:gosec // The jitter needs no secure random numbers.
}

// onClosed marks the connection as closed. A close that Close did not start is an error: the sender stops.
func (n *natsSender) onClosed(nc *nats.Conn) {
	close(n.closed)
	if !n.closing.Load() {
		n.log.Error(nc.LastError(), "NATS connection closed for good; the sender stops until the agent restarts")
	}
}

// errString returns the text of err, or an empty string for nil.
func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// RedactURL returns the NATS URL list s without user info, so a log line shows no token or password.
// It returns "<invalid URL>" when an item has no scheme or no host.
func RedactURL(s string) string {
	parts := strings.Split(s, ",")
	for i, p := range parts {
		u, err := url.Parse(strings.TrimSpace(p))
		// A URL without scheme or host can hold a secret in its opaque part or its path.
		if err != nil || u.Scheme == "" || u.Opaque != "" || u.Host == "" {
			return "<invalid URL>"
		}
		u.User = nil
		parts[i] = u.String()
	}
	return strings.Join(parts, ",")
}

// conn returns the JetStream context. It connects on the first call. The caller holds mu.
func (n *natsSender) conn() (*nats.Conn, jetstream.JetStream, error) {
	if n.closing.Load() {
		return nil, nil, errNATSClosed
	}
	if n.nc == nil {
		nc, err := nats.Connect(n.cfg.URL, n.opts...)
		if err != nil {
			return nil, nil, fmt.Errorf("connect to NATS: %w", err)
		}
		js, err := jetstream.New(nc)
		if err != nil {
			nc.Close()
			return nil, nil, fmt.Errorf("create JetStream context: %w", err)
		}
		n.nc, n.js = nc, js
	}
	return n.nc, n.js, nil
}

// Send publishes the chunk data to JetStream and waits for the ack. The report ID is the JetStream dedup ID.
// Without a ctx deadline, the publish timeout limits the call. A failed Send wraps ErrTokenRejected after a
// NATS auth error since the last connect, else ErrUnreachable. A permanent error has no such wrap.
func (n *natsSender) Send(ctx context.Context, c Chunk) error {
	return n.sendError(n.send(ctx, c))
}

// send publishes the chunk and returns the unwrapped error.
func (n *natsSender) send(ctx context.Context, c Chunk) error {
	n.mu.Lock()
	nc, js, err := n.conn()
	n.mu.Unlock()
	if err != nil {
		return err
	}
	if err := checkConn(nc); err != nil {
		return err
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, n.cfg.PublishTimeout)
		defer cancel()
	}
	msg := nats.NewMsg(n.subject)
	msg.Data = c.Data
	if _, err := js.PublishMsg(ctx, msg, jetstream.WithMsgID(c.ID(n.cfg.ClusterID))); err != nil {
		return natsError(fmt.Errorf("publish to %s: %w", n.subject, err))
	}
	return nil
}

// natsError marks err as permanent when a resend cannot work: the chunk is larger than the max payload.
func natsError(err error) error {
	if errors.Is(err, nats.ErrMaxPayload) {
		return permanent(err)
	}
	return err
}

// checkConn returns an error when a publish with headers cannot work on nc now.
// A publish while the connection reconnects would wait for an ack until the timeout, so it fails at once.
func checkConn(nc *nats.Conn) error {
	switch {
	case nc.IsClosed():
		return errNATSClosed
	case !nc.IsConnected():
		// The INFO of a server that rejects the token sets the headers flag, so check the state first.
		return fmt.Errorf("not connected to NATS (%s): %s", nc.Status(), errString(nc.LastError()))
	case !nc.HeadersSupported():
		return errors.New("NATS server does not support headers")
	default:
		return nil
	}
}

// Close drains the connection and waits for the end of the drain. After the close timeout it closes the connection.
// A sender that never connected has nothing to close.
func (n *natsSender) Close() error {
	n.mu.Lock()
	defer n.mu.Unlock()
	if n.closing.Swap(true) || n.nc == nil {
		return nil
	}
	if err := n.nc.Drain(); err != nil {
		// The connection is closed, or Drain closed it because it was not connected.
		n.nc.Close()
	}
	t := time.NewTimer(n.cfg.CloseTimeout)
	defer t.Stop()
	select {
	case <-n.closed:
	case <-t.C:
		n.nc.Close()
	}
	return nil
}
