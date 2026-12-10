package authz

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc"
	"google.golang.org/grpc/backoff"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	authzv1 "github.com/lablabs/cost-collector/gen/go/cost/authz/v1"
	"github.com/lablabs/cost-collector/internal/identity"
)

// defaultTimeout is the call deadline when Config.Timeout is 0.
const defaultTimeout = 2 * time.Second

// connectParams caps the reconnect backoff at 5s, so the client finds a restarted authorizer quickly.
// The gRPC default caps it at 120s.
var connectParams = grpc.ConnectParams{
	Backoff: backoff.Config{
		BaseDelay:  250 * time.Millisecond,
		Multiplier: 1.6,
		Jitter:     0.2,
		MaxDelay:   5 * time.Second,
	},
	MinConnectTimeout: time.Second,
}

// ErrDenied is the error for a DENY answer and for an ALLOW answer that fails the checks; it is not identity.ErrUnavailable.
var ErrDenied = errors.New("token denied")

// Config holds the settings of the authorizer client.
type Config struct {
	Address     string
	TokenFile   string
	CAFile      string
	Insecure    bool
	Timeout     time.Duration    // per call; 0 means 2s
	MaxCacheTTL time.Duration    // 0 turns the cache off
	CacheSize   int              // 0 means 10000
	Clock       func() time.Time // nil means time.Now
}

// Client asks the authorizer about bearer tokens; it is safe for concurrent use.
type Client struct {
	cfg    Config
	log    logr.Logger
	now    func() time.Time
	conn   *grpc.ClientConn
	rpc    authzv1.AuthorizerServiceClient
	secret *secretFile
	cache  *cache // nil when MaxCacheTTL is 0
}

// NewClient returns a Client for cfg; opts are extra dial options, for example a bufconn dialer in tests.
func NewClient(cfg Config, log logr.Logger, opts ...grpc.DialOption) (*Client, error) {
	if cfg.Address == "" {
		return nil, errors.New("authorizer address must not be empty")
	}
	if cfg.TokenFile == "" {
		return nil, errors.New("authorizer token file must not be empty")
	}
	creds, err := transportCreds(cfg)
	if err != nil {
		return nil, err
	}
	conn, err := grpc.NewClient(cfg.Address, append([]grpc.DialOption{
		grpc.WithTransportCredentials(creds),
		grpc.WithConnectParams(connectParams),
	}, opts...)...)
	if err != nil {
		return nil, fmt.Errorf("authorizer client: %w", err)
	}
	if cfg.Timeout <= 0 {
		cfg.Timeout = defaultTimeout
	}
	c := &Client{
		cfg:    cfg,
		log:    log,
		now:    cfg.Clock,
		conn:   conn,
		rpc:    authzv1.NewAuthorizerServiceClient(conn),
		secret: &secretFile{path: cfg.TokenFile},
	}
	if c.now == nil {
		c.now = time.Now
	}
	if cfg.MaxCacheTTL > 0 {
		c.cache = newCache(cfg.CacheSize)
	}
	return c, nil
}

// transportCreds returns plaintext credentials or TLS with the CA file or the system roots.
func transportCreds(cfg Config) (credentials.TransportCredentials, error) {
	if cfg.Insecure {
		return insecure.NewCredentials(), nil
	}
	tc := &tls.Config{MinVersion: tls.VersionTLS12}
	if cfg.CAFile != "" {
		pem, err := os.ReadFile(cfg.CAFile)
		if err != nil {
			return nil, fmt.Errorf("authorizer CA file: %w", err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			return nil, fmt.Errorf("authorizer CA file %s has no PEM certificates", cfg.CAFile)
		}
		tc.RootCAs = pool
	}
	return credentials.NewTLS(tc), nil
}

// Close closes the gRPC connection.
func (c *Client) Close() error { return c.conn.Close() }

// Authorize returns the principal of token for one API and transport, from the cache or from the authorizer.
func (c *Client) Authorize(ctx context.Context, token string, api authzv1.Api, tr authzv1.Transport) (identity.Principal, error) {
	log := c.log.V(1).WithValues("api", api.String(), "transport", tr.String(), "tokenHash", tokenHash(token))
	key := keyOf(token, api, tr)
	if c.cache != nil {
		if e, ok := c.cache.get(key, c.now()); ok {
			if e.denied {
				log.Info("authorizer decision", "decision", "deny", "cached", true)
				return identity.Principal{}, ErrDenied
			}
			logAllow(log, e.principal, "", true)
			return e.principal, nil
		}
	}

	resp, err := c.call(ctx, token, api, tr)
	if err != nil {
		log.Info("authorizer decision", "decision", "unavailable", "reason", err.Error())
		return identity.Principal{}, err
	}

	now := c.now()
	p, err := toPrincipal(resp, api, now)
	if c.cache != nil {
		if life := cacheLife(resp.GetCacheTtl().AsDuration(), c.cfg.MaxCacheTTL, p.ExpiresAt, now); life > 0 {
			c.cache.put(cacheEntry{key: key, principal: p, denied: err != nil, end: now.Add(life)})
		}
	}
	if err != nil {
		reason := resp.GetReason()
		if resp.GetDecision() == authzv1.Decision_DECISION_ALLOW {
			reason = err.Error()
		}
		log.Info("authorizer decision", "decision", "deny", "tenantIDs", resp.GetTenantIds(),
			"subject", resp.GetSubject(), "tokenID", resp.GetTokenId(), "reason", reason, "cached", false)
		return identity.Principal{}, err
	}
	logAllow(log, p, resp.GetReason(), false)
	return p, nil
}

// call sends one Authorize request with the shared secret and the call deadline.
func (c *Client) call(ctx context.Context, token string, api authzv1.Api, tr authzv1.Transport) (*authzv1.AuthorizeResponse, error) {
	secret, err := c.secret.read()
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, c.cfg.Timeout) // a shorter caller deadline wins
	defer cancel()
	ctx = metadata.AppendToOutgoingContext(ctx, "authorization", "Bearer "+secret)
	resp, err := c.rpc.Authorize(ctx, &authzv1.AuthorizeRequest{Token: token, Api: api, Transport: tr})
	if err != nil {
		// Use only the status code: the server message could echo the token.
		return nil, fmt.Errorf("authorizer call failed: %s: %w", status.Code(err), identity.ErrUnavailable)
	}
	return resp, nil
}

// toPrincipal maps an answer to a Principal and applies the allow checks of the contract.
func toPrincipal(resp *authzv1.AuthorizeResponse, api authzv1.Api, now time.Time) (identity.Principal, error) {
	var exp time.Time
	if resp.GetExpiresAt() != nil {
		exp = resp.GetExpiresAt().AsTime()
	}
	if resp.GetDecision() != authzv1.Decision_DECISION_ALLOW {
		return identity.Principal{ExpiresAt: exp}, ErrDenied
	}
	tenants := resp.GetTenantIds()
	if len(tenants) == 0 {
		return identity.Principal{ExpiresAt: exp}, fmt.Errorf("%w: allow without tenant_ids", ErrDenied)
	}
	for _, t := range tenants {
		if err := identity.ValidSubjectToken("tenant_id", t); err != nil {
			return identity.Principal{ExpiresAt: exp}, fmt.Errorf("%w: %w", ErrDenied, err)
		}
	}
	if api == authzv1.Api_API_INGEST && len(tenants) != 1 {
		return identity.Principal{ExpiresAt: exp}, fmt.Errorf("%w: ingest needs exactly one tenant, got %d", ErrDenied, len(tenants))
	}
	if !exp.IsZero() && !exp.After(now) {
		return identity.Principal{ExpiresAt: exp}, fmt.Errorf("%w: expires_at is not in the future", ErrDenied)
	}
	p := identity.Principal{
		TenantIDs: append([]string(nil), tenants...),
		Subject:   resp.GetSubject(),
		TokenID:   resp.GetTokenId(),
		ExpiresAt: exp,
	}
	if len(tenants) == 1 {
		p.TenantID = tenants[0]
	}
	return p, nil
}

func logAllow(log logr.Logger, p identity.Principal, reason string, cached bool) {
	log.Info("authorizer decision", "decision", "allow", "tenantIDs", p.TenantIDs,
		"subject", p.Subject, "tokenID", p.TokenID, "reason", reason, "cached", cached)
}

// tokenHash returns the first 8 hex digits of sha256(token).
func tokenHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:4])
}
