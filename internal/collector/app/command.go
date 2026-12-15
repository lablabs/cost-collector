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
	"path"
	"sync/atomic"
	"time"

	"github.com/go-logr/logr"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"
	"github.com/pressly/goose/v3"
	"github.com/spf13/cobra"

	authzv1 "github.com/lablabs/cost-collector/gen/go/cost/authz/v1"
	"github.com/lablabs/cost-collector/internal/auth"
	"github.com/lablabs/cost-collector/internal/authz"
	"github.com/lablabs/cost-collector/internal/cliutil"
	"github.com/lablabs/cost-collector/internal/collector/api"
	"github.com/lablabs/cost-collector/internal/collector/costs"
	"github.com/lablabs/cost-collector/internal/collector/ingest"
	"github.com/lablabs/cost-collector/internal/collector/jobs"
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
			"Start one gRPC listener for each --ingest-grpc-listen flag. No flag means no gRPC listeners.\n" +
			"Always start the embedded NATS server and the job runner. Job errors do not stop the process.\n" +
			"Without --ingest-nats-enabled, the server has no client port and no auth callout.\n" +
			"With --ingest-nats-enabled, open the client and WebSocket listeners, the auth callout and the ingest stream.\n" +
			"Then /readyz returns 503 until the ingest stream exists. /readyz never waits for the job runner.\n" +
			"With --analytics-api-enabled, serve the analytics API (Grafana, services) under <--http-api-base-path>/analytics/.\n" +
			"With --data-api-enabled, serve the data API (UI) under <--http-api-base-path>/data/.\n" +
			"Each API has its own token verifier. With one of them, serve the Swagger UI at /api/docs (--http-api-docs-enabled).\n" +
			"/readyz never waits for the API key sources or the external authorizer (mode custom).\n\n" +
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

	root.AddCommand(serve, newMigrateCommand(o), newJWKSCommand(), newTokenCommand(), newDevIssuerSeedCommand(), cliutil.NewVersionCommand())
	return root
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

// newAuthorizer returns the one authorizer client for all verifiers in mode custom, or nil when no verifier uses it.
// The caller closes it.
func newAuthorizer(log logr.Logger, o *Options) (*authz.Client, error) {
	if !o.customInUse() {
		return nil, nil
	}
	return authz.NewClient(o.Authorizer.authzConfig(), log.WithName("authorizer"))
}

// newIngestVerifiers builds the agent verifiers for gRPC and NATS. In mode jwt both are the one JWT verifier,
// and ready reports its key source state. In mode custom each asks the authorizer c, and ready is always true.
// It returns nil values when no consumer needs a verifier.
func newIngestVerifiers(ctx context.Context, log logr.Logger, o *Options, c *authz.Client) (grpcV, natsV identity.Verifier, ready func() bool, err error) {
	if !o.verifierNeeded() {
		return nil, nil, nil, nil
	}
	if o.IngestAuth.Mode == authModeCustom {
		return authz.NewVerifier(c, authzv1.Api_API_INGEST, authzv1.Transport_TRANSPORT_GRPC),
			authz.NewVerifier(c, authzv1.Api_API_INGEST, authzv1.Transport_TRANSPORT_NATS),
			func() bool { return true }, nil
	}
	v, ready, err := newVerifierFrom(ctx, log, o.IngestAuth)
	if err != nil {
		return nil, nil, nil, err
	}
	return v, v, ready, nil
}

// newVerifierFrom builds the key source and the token verifier for a, and starts the key source with ctx.
// A file source that fails its first load is an error. A URL source that fails it only logs the error,
// so an outage of the key server does not stop the collector; then ready stays false until a load works.
func newVerifierFrom(ctx context.Context, log logr.Logger, a AuthOptions) (v identity.Verifier, ready func() bool, err error) {
	if a.logName != "" {
		log = log.WithName(a.logName)
	}
	opts := auth.SourceOptions{RefreshInterval: a.JWKSRefreshInterval, MinRefreshInterval: a.JWKSMinRefreshInterval}
	var src *auth.ReloadingSource
	if a.JWKSFile != "" {
		src = auth.NewFileSource(a.JWKSFile, opts, log)
		if err := src.Start(ctx); err != nil {
			return nil, nil, fmt.Errorf("load JWK set file: %w", err)
		}
	} else {
		if src, err = auth.NewURLSource(a.JWKSURL, a.JWKSCAFile, opts, log); err != nil {
			return nil, nil, err
		}
		if err := src.Start(ctx); err != nil {
			msg := a.firstLoadMsg
			if msg == "" {
				msg = firstLoadAgentMsg
			}
			log.Error(err, msg)
		}
	}
	if v, err = auth.NewJWTVerifier(a.config(), src, log); err != nil {
		return nil, nil, err
	}
	return v, src.Ready, nil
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

// startNATS starts the embedded server. When n.IngestEnabled is set, it also starts the callout service and the ingest consumer.
// An error of the callout service or the ingest consumer calls stop.
// A fatal server error calls stop only when n.IngestEnabled is set; else it stops only the job runner.
// The ingest consumer writes each report to w before the ack.
func startNATS(ctx context.Context, log logr.Logger, n NATSOptions, v identity.Verifier, w store.Writer, stop func()) (*natsRuntime, error) {
	var seed []byte
	if n.IssuerSeedFile != "" {
		var err error
		if seed, err = os.ReadFile(n.IssuerSeedFile); err != nil {
			return nil, fmt.Errorf("read NATS issuer seed file: %w", err)
		}
	}
	var issuer nkeys.KeyPair
	if n.IngestEnabled {
		var err error
		if issuer, err = natsserver.ParseIssuerSeed(seed, natsserver.SeedFormat(n.IssuerSeedFormat)); err != nil {
			return nil, err
		}
	}
	name := n.ServerName
	if name == "" {
		name = defaultNATSServerName
	}
	srv, err := natsserver.Start(natsserver.Config{
		Public:           n.IngestEnabled,
		ServerName:       name,
		ClientListen:     n.ClientListen,
		WebsocketListen:  n.WebsocketListen,
		ClusterName:      n.ClusterName,
		ClusterListen:    n.ClusterListen,
		Routes:           n.Routes,
		StoreDir:         n.StoreDir,
		StreamReplicas:   n.StreamReplicas,
		IssuerSeed:       seed,
		IssuerSeedFormat: natsserver.SeedFormat(n.IssuerSeedFormat),
		MonitorListen:    n.MonitorListen,
	}, log)
	if err != nil {
		return nil, err
	}
	r := &natsRuntime{srv: srv, log: log, jobsDone: make(chan error, 1),
		consumerDone: make(chan error, 1), calloutDone: make(chan error, 1), watchDone: make(chan error, 1)}
	var co *nats.Conn
	if n.IngestEnabled {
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
			if !n.IngestEnabled {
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
	if !n.IngestEnabled {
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
		err := r.consume(consumerCtx, r.js, n.StreamReplicas, log, w)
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

// newAPIMount returns the verifier of one HTTP API, or nil when the API is off.
// In mode custom the verifier asks the authorizer c with the given api, and the mount has no Ready func.
func newAPIMount(ctx context.Context, log logr.Logger, a APIOptions, apiKind authzv1.Api, c *authz.Client) (*api.Mount, error) {
	if !a.Enabled {
		return nil, nil
	}
	if a.Auth.Mode == authModeCustom {
		return &api.Mount{Verifier: authz.NewVerifier(c, apiKind, authzv1.Transport_TRANSPORT_HTTP)}, nil
	}
	v, ready, err := newVerifierFrom(ctx, log, a.Auth)
	if err != nil {
		return nil, err
	}
	return &api.Mount{Verifier: v, Ready: ready}, nil
}

// serve runs the HTTP server, the gRPC listeners, the embedded NATS server and the job runner until ctx is done
// or one of them fails. The first error stops all; job runner errors and fatal errors of a private NATS server do not.
// Then it shuts all down gracefully.
func serve(ctx context.Context, o *Options, logOut io.Writer) error {
	log := o.newLogger(logOut)
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	// One authorizer client serves all verifiers in mode custom. It closes after all consumers stopped.
	authorizer, err := newAuthorizer(log, o)
	if err != nil {
		return err
	}
	if authorizer != nil {
		defer func() { _ = authorizer.Close() }()
	}
	grpcVerifier, natsVerifier, authReady, err := newIngestVerifiers(ctx, log, o, authorizer)
	if err != nil {
		return err
	}

	apiCfg := api.HandlerConfig{BasePath: o.HTTPAPIBasePath, DisableDocs: !o.HTTPAPIDocsEnabled, Log: log.WithName("api")}
	if apiCfg.Analytics, err = newAPIMount(ctx, log, o.AnalyticsAPI, authzv1.Api_API_ANALYTICS, authorizer); err != nil {
		return err
	}
	if apiCfg.Data, err = newAPIMount(ctx, log, o.DataAPI, authzv1.Api_API_DATA, authorizer); err != nil {
		return err
	}

	// serve never migrates. Run "cost-collector migrate up" before it.
	// The report writer and the price jobs share one ClickHouse setting set.
	var w store.Writer = store.Nop{}
	var cfg store.Config
	var cs *costs.Store
	if o.ClickHouse.Enabled() {
		if cfg, err = o.ClickHouse.Config(); err != nil {
			return err
		}
		ch, err := store.Open(ctx, cfg)
		if err != nil {
			return err
		}
		defer func() { _ = ch.Close() }()
		w = ch
		log.Info("clickhouse enabled", "host", cfg.Host(), "database", cfg.Database)
		// The node cost job and the cost API share one store. The shutdown closes it after the job runner stopped.
		cs = costs.New(cfg, log.WithName("costs"))
		apiCfg.Costs = costReader(cs)
		if apiCfg.Analytics != nil {
			log.Info("cost endpoints enabled", "basePath", apiCfg.BasePath+"/analytics")
		}
	}

	schedules, closePrices, err := o.schedules(ctx, log, cfg, cs)
	if err != nil {
		if cs != nil {
			err = errors.Join(err, cs.Close())
		}
		return err
	}
	closeStore := func() error {
		var errs []error
		if cs != nil {
			errs = append(errs, cs.Close())
		}
		return errors.Join(append(errs, closePrices())...)
	}
	nr, err := startNATS(ctx, log, o.NATS, natsVerifier, w, stop)
	if err != nil {
		return errors.Join(err, closeStore())
	}
	// The schedule list is empty when the price jobs are off.
	nr.startJobs(ctx, schedules, jobs.RunnerConfig{Replicas: o.NATS.StreamReplicas, JobTimeout: o.Pricing.JobTimeout})
	// /readyz waits for the ingest consumer only when NATS is public. It never waits for the job runner.
	// It never waits for the authorizer either, so an authorizer outage does not remove the collector from its Service.
	ready := func() bool { return true }
	if o.NATS.IngestEnabled {
		ready = nr.ready.Load
	}
	if authReady != nil {
		natsReady := ready
		ready = func() bool { return natsReady() && authReady() }
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) })
	mux.HandleFunc("GET /readyz", readyHandler(ready))
	// The API key sources are not part of /readyz: an outage of their key servers must not stop the agent traffic.
	if apiCfg.Analytics != nil || apiCfg.Data != nil {
		h := api.NewHandler(apiCfg)
		for _, prefix := range api.MountPrefixes(apiCfg.BasePath) {
			mux.Handle(prefix, h)
		}
		if apiCfg.Analytics != nil {
			log.Info("analytics API enabled", "basePath", apiCfg.BasePath+"/analytics")
		}
		if apiCfg.Data != nil {
			log.Info("data API enabled", "basePath", apiCfg.BasePath+"/data")
		}
	}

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

	specs := o.IngestGRPCListenSpecs()
	grpcErr := make(chan error, 1)
	if len(specs) > 0 {
		go func() {
			err := ingest.Serve(ctx, log, specs, grpcVerifier, w, o.ShutdownTimeout)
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
	go func() { natsDone <- nr.shutdown(sctx) }()
	// The store closes after the HTTP server and the job runner stopped, so no running request or job loses its connection.
	httpResult, natsResult := <-httpDone, <-natsDone
	var closeErr error
	if cerr := closeStore(); cerr != nil {
		closeErr = fmt.Errorf("close store: %w", cerr)
	}
	return errors.Join(httpResult, <-grpcErr, natsResult, closeErr)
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
