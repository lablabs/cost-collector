// Package natsserver runs the embedded NATS server of the collector.
package natsserver

import (
	"bytes"
	"crypto/rand"
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/go-logr/logr"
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

	readyTimeout = 10 * time.Second
)

// Config holds the settings of the embedded NATS server.
type Config struct {
	ServerName      string
	ClientListen    string
	WebsocketListen string
	ClusterName     string
	ClusterListen   string
	Routes          []string
	StoreDir        string
	StreamReplicas  int
	IssuerSeed      []byte
	MonitorListen   string
}

// Embedded is a running in-process NATS server.
type Embedded struct {
	srv       *server.Server
	issuerPub string
	passwords map[string]string
	once      sync.Once
}

// ParseIssuerSeed decodes an account NKey seed and returns an error for any other seed type.
func ParseIssuerSeed(b []byte) (nkeys.KeyPair, error) {
	seed := bytes.TrimSpace(b)
	prefix, _, err := nkeys.DecodeSeed(seed)
	if err != nil {
		return nil, fmt.Errorf("decode issuer seed: %w", err)
	}
	if prefix != nkeys.PrefixByteAccount {
		return nil, errors.New("issuer seed is not an account seed")
	}
	kp, err := nkeys.FromSeed(seed)
	if err != nil {
		return nil, fmt.Errorf("decode issuer seed: %w", err)
	}
	return kp, nil
}

// Start starts the embedded server and waits until it accepts connections.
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
	srv.SetLogger(&logAdapter{log: log}, log.V(1).Enabled(), log.V(2).Enabled())

	e := &Embedded{srv: srv, issuerPub: issuerPub, passwords: passwords}
	srv.Start()
	if !srv.ReadyForConnections(readyTimeout) {
		e.Shutdown()
		return nil, fmt.Errorf("NATS server not ready after %s", readyTimeout)
	}
	// Options cannot enable JetStream for a config-mode account, so enable it after the start.
	acc, err := srv.LookupAccount(AccountCost)
	if err == nil {
		err = acc.EnableJetStream(nil, nil)
	}
	if err != nil {
		e.Shutdown()
		return nil, fmt.Errorf("enable JetStream in account %s: %w", AccountCost, err)
	}
	return e, nil
}

// ConnectCallout opens an in-process connection as the callout service user.
func (e *Embedded) ConnectCallout() (*nats.Conn, error) {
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
		nats.Name("cost-collector-"+user))
}

// ClientURL returns the URL of the client port.
func (e *Embedded) ClientURL() string {
	return e.srv.ClientURL()
}

// IssuerPublicKey returns the account public key that signs callout answers.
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
	kp, err := ParseIssuerSeed(cfg.IssuerSeed)
	if err != nil {
		return nil, nil, "", err
	}
	issuerPub, err := kp.PublicKey()
	if err != nil {
		return nil, nil, "", fmt.Errorf("issuer public key: %w", err)
	}

	sysAcc := server.NewAccount(AccountSystem)
	authAcc := server.NewAccount(AccountAuth)
	costAcc := server.NewAccount(AccountCost)

	passwords := map[string]string{}
	for _, u := range []string{userCallout, userCollector} {
		if passwords[u], err = randomPassword(); err != nil {
			return nil, nil, "", err
		}
	}

	opts := &server.Options{
		ServerName:    cfg.ServerName,
		NoSigs:        true,
		JetStream:     true,
		StoreDir:      cfg.StoreDir,
		Accounts:      []*server.Account{sysAcc, authAcc, costAcc},
		SystemAccount: AccountSystem,
		// The server accepts a bypass user in another account than the callout account:
		// it checks only the user name against AuthUsers. So collector lives in COST and
		// needs no export/import (TestStartSingleNode connects it with no callout service).
		Users: []*server.User{
			{Username: userCallout, Password: passwords[userCallout], Account: authAcc},
			{Username: userCollector, Password: passwords[userCollector], Account: costAcc},
		},
		AuthCallout: &server.AuthCallout{
			Issuer:    issuerPub,
			Account:   AccountAuth,
			AuthUsers: []string{userCallout, userCollector},
		},
	}

	if opts.Host, opts.Port, err = splitListen(cfg.ClientListen); err != nil {
		return nil, nil, "", fmt.Errorf("client listen: %w", err)
	}
	if cfg.MonitorListen != "" {
		if opts.HTTPHost, opts.HTTPPort, err = splitListen(cfg.MonitorListen); err != nil {
			return nil, nil, "", fmt.Errorf("monitor listen: %w", err)
		}
	}
	if cfg.WebsocketListen != "" {
		opts.Websocket.NoTLS = true
		if opts.Websocket.Host, opts.Websocket.Port, err = splitListen(cfg.WebsocketListen); err != nil {
			return nil, nil, "", fmt.Errorf("websocket listen: %w", err)
		}
	}
	if cfg.ClusterListen != "" {
		opts.Cluster.Name = cfg.ClusterName
		if opts.Cluster.Host, opts.Cluster.Port, err = splitListen(cfg.ClusterListen); err != nil {
			return nil, nil, "", fmt.Errorf("cluster listen: %w", err)
		}
		if len(cfg.Routes) > 0 {
			opts.Routes = server.RoutesFromStr(strings.Join(cfg.Routes, ","))
			if len(opts.Routes) != len(cfg.Routes) {
				return nil, nil, "", fmt.Errorf("invalid route URL in %v", cfg.Routes)
			}
		}
	}
	return opts, passwords, issuerPub, nil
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
	log logr.Logger
}

// Noticef logs a notice at level 0.
func (l *logAdapter) Noticef(format string, v ...any) { l.log.Info(fmt.Sprintf(format, v...)) }

// Warnf logs a warning at level 0.
func (l *logAdapter) Warnf(format string, v ...any) {
	l.log.Info(fmt.Sprintf(format, v...), "warning", true)
}

// Fatalf logs a fatal error. It does not stop the process.
func (l *logAdapter) Fatalf(format string, v ...any) {
	l.log.Error(nil, fmt.Sprintf(format, v...), "fatal", true)
}

// Errorf logs an error.
func (l *logAdapter) Errorf(format string, v ...any) { l.log.Error(nil, fmt.Sprintf(format, v...)) }

// Debugf logs a debug line at level 1.
func (l *logAdapter) Debugf(format string, v ...any) { l.log.V(1).Info(fmt.Sprintf(format, v...)) }

// Tracef logs a trace line at level 2.
func (l *logAdapter) Tracef(format string, v ...any) { l.log.V(2).Info(fmt.Sprintf(format, v...)) }
