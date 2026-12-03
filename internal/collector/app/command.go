// Package app holds the cost-collector command line: the Options, the cobra
// command tree and the serve function.
package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path"
	"slices"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"
	"github.com/pressly/goose/v3"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/lablabs/cost-collector/internal/cliutil"
	"github.com/lablabs/cost-collector/internal/collector/ingest"
	"github.com/lablabs/cost-collector/internal/collector/natsserver"
	"github.com/lablabs/cost-collector/internal/collector/store"
	"github.com/lablabs/cost-collector/internal/identity"
	"github.com/lablabs/cost-collector/internal/version"
)

// EnvPrefix is the prefix of all cost-collector environment variables.
const EnvPrefix = "COST_COLLECTOR"

// NewRootCommand builds the cost-collector command tree.
func NewRootCommand() *cobra.Command {
	o := NewOptions()
	root := cliutil.NewRoot("cost-collector", "Receive and analyse cluster inventory sent by cost-agent",
		"cost-collector runs centrally. It serves HTTP health endpoints. Optionally, it opens\n"+
			"gRPC listeners and starts an embedded NATS server with JetStream. Both receive the agent data.\n\n"+
			cliutil.EnvUsage(EnvPrefix, "log-level"),
		EnvPrefix)
	o.AddGlobalFlags(root.PersistentFlags())

	serve := &cobra.Command{
		Use:   "serve",
		Short: "Start the HTTP health server, the optional gRPC listeners and the optional embedded NATS server",
		Long: "Start the HTTP server with /healthz and /readyz.\n" +
			"Start one gRPC listener for each --grpc-listen flag. No flag means no gRPC listeners.\n" +
			"Start the embedded NATS server and consume the ingest stream when --nats-enabled is set.\n" +
			"Then /readyz returns 503 until the ingest stream exists.\n\n" +
			cliutil.EnvUsage(EnvPrefix, "listen-address"),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := o.Validate(); err != nil {
				return err
			}
			return serve(cmd.Context(), o)
		},
	}
	o.AddServeFlags(serve.Flags())

	root.AddCommand(serve, newMigrateCommand(o), newDevTokenCommand(), newDevIssuerSeedCommand(), cliutil.NewVersionCommand())
	return root
}

// DevTokenOptions holds the settings of the dev-token subcommand.
type DevTokenOptions struct {
	TenantID string
	TTL      time.Duration
}

// AddFlags registers the flags of the dev-token subcommand.
func (o *DevTokenOptions) AddFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.TenantID, "tenant-id", o.TenantID, "Tenant ID to put in the token (required).")
	fs.DurationVar(&o.TTL, "ttl", o.TTL, "Token lifetime. 0 means the token does not expire.")
}

// Validate returns all problems in DevTokenOptions as one joined error.
func (o *DevTokenOptions) Validate() error {
	var errs []error
	if o.TenantID == "" {
		errs = append(errs, errors.New("--tenant-id is required"))
	} else if err := identity.ValidSubjectToken("tenant_id", o.TenantID); err != nil {
		errs = append(errs, fmt.Errorf("invalid --tenant-id: %w", err))
	}
	if o.TTL < 0 {
		errs = append(errs, errors.New("--ttl must not be negative"))
	}
	return errors.Join(errs...)
}

// newDevTokenCommand builds the dev-token subcommand, which prints an unsigned development token.
func newDevTokenCommand() *cobra.Command {
	o := &DevTokenOptions{}
	cmd := &cobra.Command{
		Use:   "dev-token",
		Short: "Print an unsigned development token",
		Long: "Print an unsigned JWT for a tenant. The token has no signature.\n" +
			"Use it only for development. Do not use it in production.\n\n" +
			cliutil.EnvUsage(EnvPrefix, "tenant-id"),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := o.Validate(); err != nil {
				return err
			}
			var exp time.Time
			if o.TTL > 0 {
				exp = time.Now().Add(o.TTL)
			}
			token, err := identity.NewDevToken(o.TenantID, exp)
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), token)
			return err
		},
	}
	o.AddFlags(cmd.Flags())
	return cmd
}

// newDevIssuerSeedCommand builds the dev-issuer-seed subcommand, which prints a new NATS account seed.
func newDevIssuerSeedCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "dev-issuer-seed",
		Short: "Print a new NATS account seed for development and tests",
		Long: "Print a new NATS account NKey seed. Use it for development and tests.\n" +
			"Save the seed in a file and set --nats-callout-issuer-seed-file to that file.",
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			kp, err := nkeys.CreateAccount()
			if err != nil {
				return err
			}
			seed, err := kp.Seed()
			if err != nil {
				return err
			}
			_, err = fmt.Fprintln(cmd.OutOrStdout(), string(seed))
			return err
		},
	}
}

// newVerifier returns the token verifier when a consumer needs one, else nil.
// It creates the verifier once, so the start-up warning appears once.
func newVerifier(log logr.Logger, o *Options) identity.Verifier {
	needed := slices.ContainsFunc(o.GRPCListenSpecs(), func(s ingest.ListenSpec) bool { return s.Auth == ingest.AuthToken })
	// Add each new consumer of the verifier here, for example: needed = needed || <condition>.
	needed = needed || o.NATS.Enabled
	if !needed {
		return nil
	}
	return identity.NewDevVerifier(log)
}

// readyHandler answers 200 when ready returns true, else 503.
func readyHandler(ready func() bool) http.HandlerFunc {
	return func(w http.ResponseWriter, _ *http.Request) {
		if !ready() {
			http.Error(w, "not ready", http.StatusServiceUnavailable)
			return
		}
		_, _ = w.Write([]byte("ok"))
	}
}

// natsFatal returns the fatal error channel of the embedded server. Tests replace it.
var natsFatal = func(e *natsserver.Embedded) <-chan string { return e.Fatal() }

// natsRuntime is the embedded NATS server with its callout service and its stream consumer.
type natsRuntime struct {
	srv          *natsserver.Embedded
	conns        []*nats.Conn
	ready        atomic.Bool
	stopConsumer context.CancelFunc
	stopCallout  context.CancelFunc
	stopWatch    context.CancelFunc
	consumerDone chan error
	calloutDone  chan error
	watchDone    chan error
}

// startNATS starts the embedded server, the callout service and the stream consumer.
// An error of the callout service or the consumer, or a fatal server error, calls stop.
func startNATS(ctx context.Context, log logr.Logger, n NATSOptions, v identity.Verifier, w store.Writer, stop func()) (*natsRuntime, error) {
	seed, err := os.ReadFile(n.IssuerSeedFile)
	if err != nil {
		return nil, fmt.Errorf("read NATS issuer seed file: %w", err)
	}
	issuer, err := natsserver.ParseIssuerSeed(seed)
	if err != nil {
		return nil, err
	}
	srv, err := natsserver.Start(natsserver.Config{
		ServerName:      n.ServerName,
		ClientListen:    n.ClientListen,
		WebsocketListen: n.WebsocketListen,
		ClusterName:     n.ClusterName,
		ClusterListen:   n.ClusterListen,
		Routes:          n.Routes,
		StoreDir:        n.StoreDir,
		StreamReplicas:  n.StreamReplicas,
		IssuerSeed:      seed,
		MonitorListen:   n.MonitorListen,
	}, log)
	if err != nil {
		return nil, err
	}
	r := &natsRuntime{srv: srv,
		consumerDone: make(chan error, 1), calloutDone: make(chan error, 1), watchDone: make(chan error, 1)}
	co, err := srv.ConnectCallout()
	if err != nil {
		srv.Shutdown()
		return nil, fmt.Errorf("connect NATS callout user: %w", err)
	}
	r.conns = append(r.conns, co)
	nc, err := srv.ConnectCollector()
	if err != nil {
		co.Close()
		srv.Shutdown()
		return nil, fmt.Errorf("connect NATS collector user: %w", err)
	}
	r.conns = append(r.conns, nc)
	js, err := jetstream.New(nc)
	if err != nil {
		r.closeConns()
		srv.Shutdown()
		return nil, fmt.Errorf("JetStream context: %w", err)
	}

	// Each part has its own context, so shutdown can stop them in order.
	base := context.WithoutCancel(ctx)
	calloutCtx, stopCallout := context.WithCancel(base)
	consumerCtx, stopConsumer := context.WithCancel(base)
	watchCtx, stopWatch := context.WithCancel(base)
	r.stopCallout, r.stopConsumer, r.stopWatch = stopCallout, stopConsumer, stopWatch
	fatal := natsFatal(srv)
	go func() {
		select {
		case msg := <-fatal:
			log.Error(nil, "NATS server failed; stopping", "reason", msg)
			stop()
			r.watchDone <- fmt.Errorf("NATS server failed: %s", msg)
		case <-watchCtx.Done():
			r.watchDone <- nil
		}
	}()
	go func() {
		err := natsserver.RunCallout(calloutCtx, co, issuer, v, log)
		if err != nil {
			stop()
		}
		r.calloutDone <- err
	}()
	go func() {
		err := r.consume(consumerCtx, js, n.StreamReplicas, log, w)
		if err != nil && consumerCtx.Err() == nil {
			stop()
		} else {
			err = nil
		}
		r.consumerDone <- err
	}()
	return r, nil
}

// consume waits for the ingest stream and the consumer, marks the runtime ready and consumes the stream until ctx is done.
func (r *natsRuntime) consume(ctx context.Context, js jetstream.JetStream, replicas int, log logr.Logger, w store.Writer) error {
	s, err := natsserver.WaitForStream(ctx, js, replicas, natsserver.StreamRetryInterval, log)
	if err != nil {
		return err
	}
	cons, err := natsserver.EnsureConsumer(ctx, s, natsserver.StreamRetryInterval, log)
	if err != nil {
		return err
	}
	r.ready.Store(true)
	return natsserver.Consume(ctx, cons, log, w)
}

// closeConns closes the in-process connections.
func (r *natsRuntime) closeConns() {
	for _, c := range r.conns {
		c.Close()
	}
}

// shutdown stops the consumer, then the callout service, then the server. It returns when ctx is done.
func (r *natsRuntime) shutdown(ctx context.Context) error {
	var errs []error
	wait := func(name string, done <-chan error) {
		select {
		case err := <-done:
			if err != nil {
				errs = append(errs, fmt.Errorf("NATS %s: %w", name, err))
			}
		case <-ctx.Done():
			errs = append(errs, fmt.Errorf("NATS %s: %w", name, ctx.Err()))
		}
	}
	r.stopWatch()
	wait("server", r.watchDone)
	r.stopConsumer()
	wait("consumer", r.consumerDone)
	r.stopCallout()
	wait("callout", r.calloutDone)
	r.closeConns()
	stopped := make(chan error, 1)
	go func() { r.srv.Shutdown(); stopped <- nil }()
	wait("server shutdown", stopped)
	return errors.Join(errs...)
}

// serve runs the HTTP server, the gRPC listeners and the embedded NATS server until ctx is done
// or one of them fails. The first error stops all. Then it shuts all down gracefully.
func serve(ctx context.Context, o *Options) error {
	log := o.Logger()
	verifier := newVerifier(log, o)
	ctx, stop := context.WithCancel(ctx)
	defer stop()

	// serve never migrates. Run "cost-collector migrate up" before it.
	var w store.Writer = store.Nop{}
	if o.ClickHouse.Enabled() {
		cfg, err := o.ClickHouse.Config()
		if err != nil {
			return err
		}
		ch, err := store.Open(ctx, cfg)
		if err != nil {
			return err
		}
		defer func() { _ = ch.Close() }()
		w = ch
		log.Info("clickhouse enabled", "host", cfg.Host(), "database", cfg.Database)
	}

	ready := func() bool { return true }
	var nr *natsRuntime
	if o.NATS.Enabled {
		var err error
		if nr, err = startNATS(ctx, log, o.NATS, verifier, w, stop); err != nil {
			return err
		}
		ready = nr.ready.Load
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("GET /readyz", readyHandler(ready))

	srv := &http.Server{
		Addr:              o.ListenAddress,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	httpErr := make(chan error, 1)
	go func() {
		log.Info("starting cost-collector", "version", version.String(), "address", srv.Addr)
		err := srv.ListenAndServe()
		if !errors.Is(err, http.ErrServerClosed) {
			stop()
		}
		httpErr <- err
	}()

	specs := o.GRPCListenSpecs()
	grpcErr := make(chan error, 1)
	if len(specs) > 0 {
		go func() {
			err := ingest.Serve(ctx, log, specs, verifier, w, o.ShutdownTimeout)
			if err != nil {
				stop()
			}
			grpcErr <- err
		}()
	} else {
		grpcErr <- nil
	}

	<-ctx.Done()
	log.Info("shutting down")
	// HTTP, gRPC and NATS shut down in parallel and share one --shutdown-timeout budget.
	// ingest.Serve already stops on ctx done and limits its own stop to the same timeout.
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), o.ShutdownTimeout)
	defer cancel()
	httpDone := make(chan error, 1)
	go func() {
		var errs []error
		if err := srv.Shutdown(sctx); err != nil {
			errs = append(errs, fmt.Errorf("shutdown: %w", err))
		}
		if err := <-httpErr; !errors.Is(err, http.ErrServerClosed) {
			errs = append(errs, err)
		}
		httpDone <- errors.Join(errs...)
	}()
	natsDone := make(chan error, 1)
	go func() {
		if nr == nil {
			natsDone <- nil
			return
		}
		natsDone <- nr.shutdown(sctx)
	}()
	return errors.Join(<-httpDone, <-grpcErr, <-natsDone)
}

// newMigrateCommand builds the migrate command with the subcommands up, down and status.
func newMigrateCommand(o *Options) *cobra.Command {
	ch := store.NewOptions()
	cmd := &cobra.Command{
		Use:   "migrate",
		Short: "Change or show the ClickHouse schema",
		Long: "Change or show the ClickHouse schema. Run \"migrate up\" before \"serve\".\n" +
			"The serve command does not change the schema.\n\n" +
			cliutil.EnvUsage(EnvPrefix, "clickhouse-url"),
	}
	ch.AddFlags(cmd.PersistentFlags())

	// open validates the flags and opens the migrator. The caller closes it.
	// When create is true, it creates the database if it is missing.
	open := func(cmd *cobra.Command, create bool) (*store.Migrator, logr.Logger, error) {
		errs := o.validateLog()
		if !ch.Enabled() {
			errs = append(errs, errors.New("--clickhouse-url is required"))
		}
		errs = append(errs, ch.Validate()...)
		if err := errors.Join(errs...); err != nil {
			return nil, logr.Logger{}, err
		}
		cfg, err := ch.Config()
		if err != nil {
			return nil, logr.Logger{}, err
		}
		log := o.Logger()
		newMigrator := store.NewMigrator
		if !create {
			newMigrator = store.NewStatusMigrator
		}
		m, err := newMigrator(cmd.Context(), cfg, log)
		return m, log, err
	}

	up := &cobra.Command{
		Use:   "up",
		Short: "Apply all pending schema changes",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			m, log, err := open(cmd, true)
			if err != nil {
				return err
			}
			defer func() { _ = m.Close() }()
			applied, err := m.Up(cmd.Context())
			if err != nil {
				return err
			}
			log.Info("migrate done", "applied", applied)
			return nil
		},
	}
	down := &cobra.Command{
		Use:   "down",
		Short: "Revert the last applied schema change",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			m, _, err := open(cmd, true)
			if err != nil {
				return err
			}
			defer func() { _ = m.Close() }()
			return m.Down(cmd.Context())
		},
	}
	statusCmd := &cobra.Command{
		Use:   "status",
		Short: "Print the state of each schema file",
		Long:  "Print one line for each schema file: <version> <applied|pending> <file>.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			m, _, err := open(cmd, false)
			if err != nil {
				return err
			}
			defer func() { _ = m.Close() }()
			st, err := m.Status(cmd.Context())
			if err != nil {
				return err
			}
			for _, s := range st {
				state := "pending"
				if s.State == goose.StateApplied {
					state = "applied"
				}
				if _, err := fmt.Fprintf(cmd.OutOrStdout(), "%d %s %s\n", s.Source.Version, state, path.Base(s.Source.Path)); err != nil {
					return err
				}
			}
			return nil
		},
	}
	cmd.AddCommand(up, down, statusCmd)
	return cmd
}
