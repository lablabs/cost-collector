package sender

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/identity"
)

const (
	// NATSSubjectPrefix is the subject prefix of agent data. The full subject adds the tenant ID and the cluster ID.
	NATSSubjectPrefix = "cost.agent.v1.data."
	// NATSHeaderClusterName is the message header with the cluster name. It equals natsserver.HeaderClusterName.
	NATSHeaderClusterName = "Cost-Cluster-Name"

	defaultPublishTimeout = 10 * time.Second
	natsReconnectWait     = 2 * time.Second
)

// NATSConfig holds the settings of the NATS sender.
type NATSConfig struct {
	// URL is the NATS server URL, for example nats://collector:4222 or wss://nats.example.com:443.
	URL string
	// Token is the JWT sent as the NATS token.
	Token string
	// TenantID is the tenant from the token. It is a subject token and the inbox prefix token.
	TenantID string
	// ClusterID is the cluster subject token.
	ClusterID string
	// ClusterName is sent in a header when it is not empty.
	ClusterName string
	// CAFile is a CA bundle that verifies the server certificate. Empty means system roots.
	CAFile string
	// PublishTimeout limits one publish when the Send ctx has no deadline. Zero means 10 s.
	PublishTimeout time.Duration
	// CloseTimeout limits the drain in Close. Zero means 5 s.
	CloseTimeout time.Duration
}

// natsSender publishes messages to JetStream on one NATS connection.
type natsSender struct {
	cfg     NATSConfig
	subject string
	nc      *nats.Conn
	js      jetstream.JetStream
	closed  chan struct{}
	once    sync.Once
}

// NewNATSSender connects to cfg.URL and returns a Sender. A server that is down does not fail the call:
// the connection retries in the background without a limit.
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
	closed := make(chan struct{})
	opts := []nats.Option{
		nats.Name("cost-agent"),
		nats.Token(cfg.Token),
		// The callout allows the tenant to subscribe to _INBOX.<tenant_id>.> only. JetStream acks use the inbox.
		nats.CustomInboxPrefix("_INBOX." + cfg.TenantID),
		nats.MaxReconnects(-1),
		nats.ReconnectWait(natsReconnectWait),
		nats.RetryOnFailedConnect(true),
		nats.ConnectHandler(func(nc *nats.Conn) {
			log.Info("connected to NATS", "url", nc.ConnectedUrlRedacted())
		}),
		nats.DisconnectErrHandler(func(_ *nats.Conn, err error) {
			log.Info("disconnected from NATS", "reason", errString(err))
		}),
		nats.ReconnectHandler(func(nc *nats.Conn) {
			log.Info("reconnected to NATS", "url", nc.ConnectedUrlRedacted())
		}),
		nats.ReconnectErrHandler(func(_ *nats.Conn, err error) {
			log.Info("NATS connect attempt failed", "reason", errString(err))
		}),
		nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
			log.Error(err, "NATS error")
		}),
		nats.ClosedHandler(func(*nats.Conn) { close(closed) }),
	}
	if cfg.CAFile != "" {
		pool, err := loadCAPool(cfg.CAFile)
		if err != nil {
			return nil, err
		}
		opts = append(opts, nats.Secure(&tls.Config{MinVersion: tls.VersionTLS12, RootCAs: pool}))
	}
	nc, err := nats.Connect(cfg.URL, opts...)
	if err != nil {
		return nil, fmt.Errorf("connect to NATS: %w", err)
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("create JetStream context: %w", err)
	}
	return &natsSender{
		cfg:     cfg,
		subject: NATSSubjectPrefix + cfg.TenantID + "." + cfg.ClusterID,
		nc:      nc,
		js:      js,
		closed:  closed,
	}, nil
}

// errString returns the text of err, or an empty string for nil.
func errString(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}

// Send publishes m to JetStream and waits for the ack. The message ID is the JetStream dedup ID.
// Without a ctx deadline, the publish timeout limits the call.
func (n *natsSender) Send(ctx context.Context, m *costv1.ExampleMessage) error {
	data, err := proto.Marshal(&costv1.SendRequest{Body: &costv1.SendRequest_Example{Example: m}})
	if err != nil {
		return fmt.Errorf("encode message: %w", err)
	}
	// Before the first connect the client does not know that the server supports headers, so a publish fails.
	if !n.nc.HeadersSupported() {
		return errors.New("not connected to NATS yet")
	}
	if _, ok := ctx.Deadline(); !ok {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, n.cfg.PublishTimeout)
		defer cancel()
	}
	msg := nats.NewMsg(n.subject)
	msg.Data = data
	if n.cfg.ClusterName != "" {
		msg.Header.Set(NATSHeaderClusterName, n.cfg.ClusterName)
	}
	if _, err := n.js.PublishMsg(ctx, msg, jetstream.WithMsgID(m.GetId())); err != nil {
		return fmt.Errorf("publish to %s: %w", n.subject, err)
	}
	return nil
}

// Close drains the connection and waits for the end of the drain. After the close timeout it closes the connection.
func (n *natsSender) Close() error {
	n.once.Do(func() {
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
	})
	return nil
}
