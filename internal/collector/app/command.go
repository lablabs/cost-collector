// Package app holds the cost-collector command line: the Options, the cobra
// command tree and the serve function.
package app

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"slices"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/lablabs/cost-collector/internal/cliutil"
	"github.com/lablabs/cost-collector/internal/collector/ingest"
	"github.com/lablabs/cost-collector/internal/collector/jobs"
	"github.com/lablabs/cost-collector/internal/collector/natsserver"
	"github.com/lablabs/cost-collector/internal/identity"
	"github.com/lablabs/cost-collector/internal/version"
)

// EnvPrefix is the prefix of all cost-collector environment variables.
const EnvPrefix = "COST_COLLECTOR"

// NewRootCommand builds the cost-collector command tree.
func NewRootCommand() *cobra.Command {
	o := NewOptions()
	root := cliutil.NewRoot("cost-collector", "Receive and analyse cluster inventory sent by cost-agent",
		"cost-collector runs centrally. It serves HTTP health endpoints and runs an embedded NATS server\n"+
			"with JetStream that schedules the price jobs. Optionally, it opens gRPC listeners and opens the\n"+
			"embedded NATS server to the agents. Both receive the agent data.\n\n"+
			cliutil.EnvUsage(EnvPrefix, "log-level"),
		EnvPrefix)
	o.AddGlobalFlags(root.PersistentFlags())

	serve := &cobra.Command{
		Use:   "serve",
		Short: "Start the HTTP health server, the embedded NATS server with the price jobs and the optional gRPC listeners",
		Long: "Start the HTTP server with /healthz and /readyz.\n" +
			"Start one gRPC listener for each --grpc-listen flag. No flag means no gRPC listeners.\n" +
			"Always start the embedded NATS server and the job runner. Job errors do not stop the process.\n" +
			"Without --nats-enabled, the server has no client port and no auth callout.\n" +
			"With --nats-enabled, open the client and WebSocket listeners, the auth callout and the ingest stream.\n" +
			"Then /readyz returns 503 until the ingest stream exists. /readyz never waits for the job runner.\n\n" +
			cliutil.EnvUsage(EnvPrefix, "listen-address"),
		Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := o.Validate(); err != nil {
				return err
			}
			return serve(cmd.Context(), o, cmd.ErrOrStderr())
		},
	}
	o.AddServeFlags(serve.Flags())

	root.AddCommand(serve, newDevTokenCommand(), newDevIssuerSeedCommand(), cliutil.NewVersionCommand())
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

// natsRuntime is the embedded NATS server with the job runner and, when public, the callout service and the ingest consumer.
type natsRuntime struct {
	srv    *natsserver.Embedded
	js     jetstream.JetStream
	log    logr.Logger
	conns  []*nats.Conn
	ready  atomic.Bool
	runner *jobs.Runner

	// jobsCtx ends when the job runner must stop: at shutdown or after a fatal error of a private server.
	jobsCtx      context.Context
	stopJobs     context.CancelFunc
	stopConsumer context.CancelFunc
	stopCallout  context.CancelFunc
	stopWatch    context.CancelFunc
	jobsDone     chan error
	consumerDone chan error
	calloutDone  chan error
	watchDone    chan error
}

// startNATS starts the embedded server. When n.Enabled is set, it also starts the callout service and the ingest consumer.
// An error of the callout service or the ingest consumer calls stop.
// A fatal server error calls stop only when n.Enabled is set; else it stops only the job runner.
func startNATS(ctx context.Context, log logr.Logger, n NATSOptions, v identity.Verifier, stop func()) (*natsRuntime, error) {
	var seed []byte
	if n.IssuerSeedFile != "" {
		var err error
		if seed, err = os.ReadFile(n.IssuerSeedFile); err != nil {
			return nil, fmt.Errorf("read NATS issuer seed file: %w", err)
		}
	}
	var issuer nkeys.KeyPair
	if n.Enabled {
		var err error
		if issuer, err = natsserver.ParseIssuerSeed(seed); err != nil {
			return nil, err
		}
	}
	name := n.ServerName
	if name == "" {
		name = defaultNATSServerName
	}
	srv, err := natsserver.Start(natsserver.Config{
		Public:          n.Enabled,
		ServerName:      name,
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
	r := &natsRuntime{srv: srv, log: log, jobsDone: make(chan error, 1),
		consumerDone: make(chan error, 1), calloutDone: make(chan error, 1), watchDone: make(chan error, 1)}
	var co *nats.Conn
	if n.Enabled {
		if co, err = srv.ConnectCallout(); err != nil {
			srv.Shutdown()
			return nil, fmt.Errorf("connect NATS callout user: %w", err)
		}
		r.conns = append(r.conns, co)
	}
	nc, err := srv.ConnectCollector()
	if err != nil {
		r.closeConns()
		srv.Shutdown()
		return nil, fmt.Errorf("connect NATS collector user: %w", err)
	}
	r.conns = append(r.conns, nc)
	if r.js, err = jetstream.New(nc); err != nil {
		r.closeConns()
		srv.Shutdown()
		return nil, fmt.Errorf("JetStream context: %w", err)
	}

	// Each part has its own context, so shutdown can stop them in order.
	base := context.WithoutCancel(ctx)
	r.jobsCtx, r.stopJobs = context.WithCancel(base)
	calloutCtx, stopCallout := context.WithCancel(base)
	consumerCtx, stopConsumer := context.WithCancel(base)
	watchCtx, stopWatch := context.WithCancel(base)
	r.stopCallout, r.stopConsumer, r.stopWatch = stopCallout, stopConsumer, stopWatch
	fatal := natsFatal(srv)
	go func() {
		select {
		case msg := <-fatal:
			if !n.Enabled {
				// Job errors never stop the process: gRPC and HTTP keep running.
				log.Error(nil, "NATS server failed; price jobs stop", "reason", msg)
				r.stopJobs()
				r.watchDone <- nil
				return
			}
			log.Error(nil, "NATS server failed; stopping", "reason", msg)
			stop()
			r.watchDone <- fmt.Errorf("NATS server failed: %s", msg)
		case <-watchCtx.Done():
			r.watchDone <- nil
		}
	}()
	if !n.Enabled {
		r.calloutDone <- nil
		r.consumerDone <- nil
		return r, nil
	}
	go func() {
		err := natsserver.RunCallout(calloutCtx, co, issuer, v, log)
		if err != nil {
			stop()
		}
		r.calloutDone <- err
	}()
	go func() {
		err := r.consume(consumerCtx, r.js, n.StreamReplicas, log)
		if err != nil && consumerCtx.Err() == nil {
			stop()
		} else {
			err = nil
		}
		r.consumerDone <- err
	}()
	return r, nil
}

// startJobs starts the job runner with the schedules. It runs until shutdown or a fatal error of a private server.
// Its errors never stop the process.
func (r *natsRuntime) startJobs(ctx context.Context, schedules []jobs.Schedule, cfg jobs.RunnerConfig) {
	jobsCtx, cancel := context.WithCancel(context.WithoutCancel(ctx))
	stopAfter := context.AfterFunc(r.jobsCtx, cancel)
	r.runner = jobs.NewRunner(r.js, cfg, schedules, r.log)
	go func() {
		defer stopAfter()
		defer cancel()
		r.runner.Run(jobsCtx)
		r.jobsDone <- nil
	}()
}

// consume waits for the ingest stream and the consumer, marks the runtime ready and consumes the stream until ctx is done.
func (r *natsRuntime) consume(ctx context.Context, js jetstream.JetStream, replicas int, log logr.Logger) error {
	s, err := natsserver.WaitForStream(ctx, js, replicas, natsserver.StreamRetryInterval, log)
	if err != nil {
		return err
	}
	cons, err := natsserver.EnsureConsumer(ctx, s, natsserver.StreamRetryInterval, log)
	if err != nil {
		return err
	}
	r.ready.Store(true)
	return natsserver.Consume(ctx, cons, log)
}

// closeConns closes the in-process connections.
func (r *natsRuntime) closeConns() {
	for _, c := range r.conns {
		c.Close()
	}
}

// shutdown stops the job runner, then the ingest consumer, then the callout service, then the server.
// It returns when ctx is done.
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
	r.stopJobs()
	if r.runner != nil {
		wait("job runner", r.jobsDone)
	}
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

// serve runs the HTTP server, the gRPC listeners, the embedded NATS server and the job runner until ctx is done
// or one of them fails. The first error stops all; job runner errors and fatal errors of a private NATS server do not.
// Then it shuts all down gracefully.
func serve(ctx context.Context, o *Options, logOut io.Writer) error {
	log := o.newLogger(logOut)
	verifier := newVerifier(log, o)
	ctx, stop := context.WithCancel(ctx)
	defer stop()

	schedules, closeStore, err := o.schedules(ctx, log)
	if err != nil {
		return err
	}
	nr, err := startNATS(ctx, log, o.NATS, verifier, stop)
	if err != nil {
		return errors.Join(err, closeStore())
	}
	// The schedule list is empty when the price jobs are off.
	nr.startJobs(ctx, schedules, jobs.RunnerConfig{Replicas: o.NATS.StreamReplicas, JobTimeout: o.Pricing.JobTimeout})
	// /readyz waits for the ingest consumer only when NATS is public. It never waits for the job runner.
	ready := func() bool { return true }
	if o.NATS.Enabled {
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
			err := ingest.Serve(ctx, log, specs, verifier, o.ShutdownTimeout)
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
		// The store closes after the job runner stopped, so no running job loses its connection.
		err := nr.shutdown(sctx)
		if cerr := closeStore(); cerr != nil {
			err = errors.Join(err, fmt.Errorf("close price store: %w", cerr))
		}
		natsDone <- err
	}()
	return errors.Join(<-httpDone, <-grpcErr, <-natsDone)
}
