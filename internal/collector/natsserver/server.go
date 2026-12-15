// Package natsserver runs the embedded NATS server of the collector.
package natsserver

import (
	"bytes"
	"crypto/ed25519"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"
)

// Account and user names of the embedded server.
const (
	// AccountSystem is the system account.
	AccountSystem = "SYS"
	// AccountAuth holds the callout service user.
	AccountAuth = "AUTH"
	// AccountCost is the JetStream-enabled account of the agents.
	AccountCost = "COST"

	userCallout   = "callout"
	userCollector = "collector"
	userRoute     = "route"

	// MinIssuerSecretLen is the shortest random secret of SeedFormatSecret.
	MinIssuerSecretLen = 32
	// IssuerSeedInfo is the HKDF info string that derives the issuer seed from a random secret.
	// A change of it changes the account key of every install that uses a random secret.
	IssuerSeedInfo = "cost-collector nats issuer seed v1"

	// routePasswordContext is the HMAC message that derives the route password from the issuer seed.
	routePasswordContext = "cost-collector-route"

	// accountsConfig declares the accounts in config syntax, because only the config parser
	// can enable JetStream for a config-mode account before the server starts.
	accountsConfig = "accounts { " + AccountSystem + ": {}, " + AccountAuth + ": {}, " +
		AccountCost + ": { jetstream: enabled } }"

	// collectorInboxPrefix is the inbox prefix of the in-process connections.
	// It is outside "_INBOX.", so no tenant inbox overlaps it.
	collectorInboxPrefix = "_INBOX_COLLECTOR"

	readyTimeout = 10 * time.Second
	readyPoll    = 50 * time.Millisecond
)

// Config holds the settings of the embedded NATS server.
type Config struct {
	// Public enables the client port, the WebSocket port and the auth callout; false runs a private in-process server.
	Public          bool
	ServerName      string
	ClientListen    string
	WebsocketListen string
	ClusterName     string
	ClusterListen   string
	Routes          []string
	StoreDir        string
	StreamReplicas  int
	IssuerSeed      []byte
	// IssuerSeedFormat is the format of IssuerSeed. Empty means SeedFormatNKey.
	IssuerSeedFormat SeedFormat
	MonitorListen    string
}

// Embedded is a running in-process NATS server.
type Embedded struct {
	srv       *server.Server
	issuerPub string
	passwords map[string]string
	logger    *logAdapter
	once      sync.Once
}

// SeedFormat is the format of the issuer seed file.
type SeedFormat string

// Formats of the issuer seed.
const (
	// SeedFormatNKey is an account NKey seed (SA...), used as it is. The empty format means SeedFormatNKey.
	SeedFormatNKey SeedFormat = "nkey"
	// SeedFormatSecret is a random secret of at least MinIssuerSecretLen bytes. The account key is derived from it.
	SeedFormatSecret SeedFormat = "secret"
)

// ParseIssuerSeed returns the account key pair of the issuer from the seed b in the given format.
//
// SeedFormatNKey (or empty) needs an account NKey seed (SA...). SeedFormatSecret needs a random secret of at
// least MinIssuerSecretLen bytes: the 32-byte Ed25519 seed of the account is derived from it with HKDF-SHA256
// (RFC 5869, info IssuerSeedInfo). So a plain secret store, for example a Terraform random_id in AWS Secrets
// Manager, can hold the seed. All pods that read the same secret get the same key. Surrounding whitespace is ignored.
func ParseIssuerSeed(b []byte, format SeedFormat) (nkeys.KeyPair, error) {
	seed := bytes.TrimSpace(b)
	switch format {
	case "", SeedFormatNKey:
		prefix, _, err := nkeys.DecodeSeed(seed)
		if err != nil {
			return nil, fmt.Errorf("decode issuer seed (format nkey): %w", err)
		}
		if prefix != nkeys.PrefixByteAccount {
			return nil, errors.New("issuer seed is not an account seed")
		}
		kp, err := nkeys.FromSeed(seed)
		if err != nil {
			return nil, fmt.Errorf("decode issuer seed (format nkey): %w", err)
		}
		return kp, nil
	case SeedFormatSecret:
		if len(seed) < MinIssuerSecretLen {
			return nil, fmt.Errorf("issuer seed (format secret) must have at least %d bytes", MinIssuerSecretLen)
		}
		raw, err := hkdf.Key(sha256.New, seed, nil, IssuerSeedInfo, ed25519.SeedSize)
		if err != nil {
			return nil, fmt.Errorf("derive issuer seed: %w", err)
		}
		kp, err := nkeys.FromRawSeed(nkeys.PrefixByteAccount, raw)
		if err != nil {
			return nil, fmt.Errorf("derive issuer seed: %w", err)
		}
		return kp, nil
	default:
		return nil, fmt.Errorf("unknown issuer seed format %q: use %s or %s", format, SeedFormatNKey, SeedFormatSecret)
	}
}

// Start starts the embedded server and waits until it accepts connections.
// It returns at once with the first fatal server error, if there is one.
func Start(cfg Config, log logr.Logger) (*Embedded, error) {
	opts, passwords, issuerPub, err := buildOptions(cfg)
	if err != nil {
		return nil, err
	}
	srv, err := server.NewServer(opts)
	if err != nil {
		return nil, fmt.Errorf("create NATS server: %w", err)
	}
	log = log.WithName("nats")
	logger := &logAdapter{log: log, fatal: make(chan string, 1)}
	srv.SetLogger(logger, log.V(1).Enabled(), log.V(2).Enabled())

	e := &Embedded{srv: srv, issuerPub: issuerPub, passwords: passwords, logger: logger}
	srv.Start()
	deadline := time.Now().Add(readyTimeout)
	for !srv.ReadyForConnections(readyPoll) {
		select {
		case msg := <-logger.fatal:
			e.Shutdown()
			return nil, fmt.Errorf("NATS server failed: %s", msg)
		default:
		}
		if time.Now().After(deadline) {
			e.Shutdown()
			return nil, fmt.Errorf("NATS server not ready after %s", readyTimeout)
		}
	}
	return e, nil
}

// ConnectCallout opens an in-process connection as the callout service user.
func (e *Embedded) ConnectCallout() (*nats.Conn, error) {
	if _, ok := e.passwords[userCallout]; !ok {
		return nil, errors.New("no callout user in private mode")
	}
	return e.connect(userCallout)
}

// ConnectCollector opens an in-process connection as the collector user.
func (e *Embedded) ConnectCollector() (*nats.Conn, error) {
	return e.connect(userCollector)
}

// connect opens an in-process connection as the given static user.
func (e *Embedded) connect(user string) (*nats.Conn, error) {
	return nats.Connect(e.srv.ClientURL(),
		nats.InProcessServer(e.srv),
		nats.UserInfo(user, e.passwords[user]),
		nats.CustomInboxPrefix(collectorInboxPrefix),
		nats.Name("cost-collector-"+user))
}

// Fatal returns a channel that receives the first fatal server error after Start returns.
// The server does not stop the process on a fatal error, so the caller must watch this channel and stop.
func (e *Embedded) Fatal() <-chan string {
	return e.logger.fatal
}

// ClientURL returns the URL of the client port.
func (e *Embedded) ClientURL() string {
	return e.srv.ClientURL()
}

// IssuerPublicKey returns the account public key that signs callout answers, or "" in private mode.
func (e *Embedded) IssuerPublicKey() string {
	return e.issuerPub
}

// Shutdown stops the server and waits until it has stopped. It is safe to call more than once.
func (e *Embedded) Shutdown() {
	e.once.Do(func() {
		e.srv.Shutdown()
		e.srv.WaitForShutdown()
	})
}

// buildOptions converts cfg to server options and returns the passwords of the static users and the issuer public key.
func buildOptions(cfg Config) (*server.Options, map[string]string, string, error) {
	// A private node needs the seed only to derive the route password.
	var kp nkeys.KeyPair
	var issuerPub string
	var err error
	if cfg.Public || cfg.ClusterListen != "" {
		if len(bytes.TrimSpace(cfg.IssuerSeed)) == 0 {
			return nil, nil, "", errors.New("issuer seed is required for a public or clustered server")
		}
		if kp, err = ParseIssuerSeed(cfg.IssuerSeed, cfg.IssuerSeedFormat); err != nil {
			return nil, nil, "", err
		}
	}
	if cfg.Public {
		if issuerPub, err = kp.PublicKey(); err != nil {
			return nil, nil, "", fmt.Errorf("issuer public key: %w", err)
		}
	}

	opts := &server.Options{}
	if err := opts.ProcessConfigString(accountsConfig); err != nil {
		return nil, nil, "", fmt.Errorf("accounts config: %w", err)
	}
	accounts := map[string]*server.Account{}
	for _, a := range opts.Accounts {
		accounts[a.Name] = a
	}

	passwords := map[string]string{}
	users := []string{userCollector}
	if cfg.Public {
		users = append(users, userCallout)
	}
	for _, u := range users {
		if passwords[u], err = randomPassword(); err != nil {
			return nil, nil, "", err
		}
	}

	opts.ServerName = cfg.ServerName
	opts.NoSigs = true
	opts.JetStream = true
	opts.StoreDir = cfg.StoreDir
	opts.SystemAccount = AccountSystem
	// Do not send the pod addresses of the cluster (connect_urls) to the clients. Agents outside the
	// cluster cannot reach them and must reconnect through the public URL (Ingress or Service).
	opts.Cluster.NoAdvertise = true
	// The server accepts a bypass user in another account than the callout account:
	// it checks only the user name against AuthUsers. So collector lives in COST and
	// needs no export/import (TestStartSingleNode connects it with no callout service).
	// Both users accept only in-process connections, not TCP or WebSocket.
	inProcess := map[string]struct{}{jwt.ConnectionTypeInProcess: {}}
	opts.Users = []*server.User{
		{Username: userCollector, Password: passwords[userCollector], Account: accounts[AccountCost],
			AllowedConnectionTypes: inProcess},
	}
	if cfg.Public {
		opts.Users = append(opts.Users, &server.User{Username: userCallout, Password: passwords[userCallout],
			Account: accounts[AccountAuth], AllowedConnectionTypes: inProcess})
		opts.AuthCallout = &server.AuthCallout{
			Issuer:    issuerPub,
			Account:   AccountAuth,
			AuthUsers: []string{userCallout, userCollector},
		}
		if opts.Host, opts.Port, err = splitListen(cfg.ClientListen); err != nil {
			return nil, nil, "", fmt.Errorf("client listen: %w", err)
		}
	} else {
		// A private server has no public client port: only in-process connections reach it.
		if cfg.ClusterListen != "" {
			// nats-server never starts routing when DontListen is set (the route goroutine
			// waits for a client listener), so a clustered node binds a random loopback port.
			// Both users accept in-process connections only, so the port serves nobody.
			opts.Host, opts.Port = "127.0.0.1", -1
		} else {
			opts.DontListen = true
		}
	}
	if cfg.MonitorListen != "" {
		if opts.HTTPHost, opts.HTTPPort, err = splitListen(cfg.MonitorListen); err != nil {
			return nil, nil, "", fmt.Errorf("monitor listen: %w", err)
		}
	}
	if cfg.Public && cfg.WebsocketListen != "" {
		opts.Websocket.NoTLS = true
		if opts.Websocket.Host, opts.Websocket.Port, err = splitListen(cfg.WebsocketListen); err != nil {
			return nil, nil, "", fmt.Errorf("websocket listen: %w", err)
		}
	}
	if cfg.ClusterListen != "" {
		if err := configureCluster(opts, cfg, kp); err != nil {
			return nil, nil, "", err
		}
	}
	return opts, passwords, issuerPub, nil
}

// configureCluster sets the route port, the route authorization and the routes.
// All nodes share the issuer seed, so each node derives the same route password from it.
// A route must log in as user "route" with this password; a pod without the seed cannot join.
// The configured route URLs have no credentials; this function adds them.
// Do not log opts.Routes or the password.
func configureCluster(opts *server.Options, cfg Config, kp nkeys.KeyPair) error {
	if len(cfg.Routes) == 0 {
		return errors.New("cluster listen is set but routes are empty: list every node in routes")
	}
	host, port, err := splitListen(cfg.ClusterListen)
	if err != nil {
		return fmt.Errorf("cluster listen: %w", err)
	}
	seed, err := kp.Seed()
	if err != nil {
		return fmt.Errorf("issuer seed: %w", err)
	}
	pw := routePassword(seed)
	opts.Cluster.Name = cfg.ClusterName
	opts.Cluster.Host = host
	opts.Cluster.Port = port
	opts.Cluster.Username = userRoute
	opts.Cluster.Password = pw
	for i, r := range cfg.Routes {
		// The errors show the redacted URL: the url.Parse error contains the raw URL, so do not wrap it.
		u, err := url.Parse(r)
		if err != nil {
			return fmt.Errorf("route %d: cannot parse the URL", i+1)
		}
		if u.Scheme != "nats" || u.Hostname() == "" || u.Port() == "" || u.User != nil {
			return fmt.Errorf("route %q: want nats://<host>:<port> without credentials", u.Redacted())
		}
		u.User = url.UserPassword(userRoute, pw)
		opts.Routes = append(opts.Routes, u)
	}
	return nil
}

// routePassword derives the route password from the issuer seed: hex(HMAC-SHA256(seed, routePasswordContext)).
func routePassword(seed []byte) string {
	m := hmac.New(sha256.New, seed)
	m.Write([]byte(routePasswordContext))
	return hex.EncodeToString(m.Sum(nil))
}

// splitListen splits "host:port" into host and port. An empty host means all interfaces; port -1 means a random port.
func splitListen(addr string) (string, int, error) {
	host, portStr, err := net.SplitHostPort(addr)
	if err != nil {
		return "", 0, err
	}
	port, err := strconv.Atoi(portStr)
	if err != nil {
		return "", 0, fmt.Errorf("port %q: %w", portStr, err)
	}
	if host == "" {
		host = "0.0.0.0"
	}
	return host, port, nil
}

// randomPassword returns 32 random bytes in base64.
func randomPassword() (string, error) {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generate password: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

// logAdapter sends the server log to a logr.Logger.
type logAdapter struct {
	log   logr.Logger
	fatal chan string // Receives the first fatal message; Start and then the Fatal() caller read it.
}

// Noticef logs a notice at level 0.
func (l *logAdapter) Noticef(format string, v ...any) { l.log.Info(fmt.Sprintf(format, v...)) }

// Warnf logs a warning at level 0.
func (l *logAdapter) Warnf(format string, v ...any) {
	l.log.Info(fmt.Sprintf(format, v...), "warning", true)
}

// Fatalf logs a fatal error and records the first one for Start or Fatal(). It does not stop the process.
func (l *logAdapter) Fatalf(format string, v ...any) {
	msg := fmt.Sprintf(format, v...)
	l.log.Error(nil, msg, "fatal", true)
	select {
	case l.fatal <- msg:
	default:
	}
}

// Errorf logs an error.
func (l *logAdapter) Errorf(format string, v ...any) { l.log.Error(nil, fmt.Sprintf(format, v...)) }

// Debugf logs a debug line at level 1.
func (l *logAdapter) Debugf(format string, v ...any) { l.log.V(1).Info(fmt.Sprintf(format, v...)) }

// Tracef logs a trace line at level 2.
func (l *logAdapter) Tracef(format string, v ...any) { l.log.V(2).Info(fmt.Sprintf(format, v...)) }
