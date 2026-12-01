// Package app holds the cost-collector command line: the Options, the cobra
// command tree and the serve function.
package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/go-logr/logr"
	"github.com/nats-io/nkeys"
	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/lablabs/cost-collector/internal/cliutil"
	"github.com/lablabs/cost-collector/internal/collector/ingest"
	"github.com/lablabs/cost-collector/internal/identity"
	"github.com/lablabs/cost-collector/internal/version"
)

// EnvPrefix is the prefix of all cost-collector environment variables.
const EnvPrefix = "COST_COLLECTOR"

// NewRootCommand builds the cost-collector command tree.
func NewRootCommand() *cobra.Command {
	o := NewOptions()
	root := cliutil.NewRoot("cost-collector", "Receive and analyse cluster inventory sent by cost-agent",
		"cost-collector runs centrally. It serves HTTP health endpoints and, optionally,\n"+
			"gRPC listeners that receive the agent data.\n\n"+
			cliutil.EnvUsage(EnvPrefix, "log-level"),
		EnvPrefix)
	o.AddGlobalFlags(root.PersistentFlags())

	serve := &cobra.Command{
		Use:   "serve",
		Short: "Start the HTTP health server and the optional gRPC listeners",
		Long: "Start the HTTP server with /healthz and /readyz.\n" +
			"Start one gRPC listener for each --grpc-listen flag. No flag means no gRPC listeners.\n\n" +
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
	if !needed {
		return nil
	}
	return identity.NewDevVerifier(log)
}

// serve runs the HTTP server and the gRPC listeners until ctx is done or one of them fails.
// The first error stops both. Then it shuts both down gracefully.
func serve(ctx context.Context, o *Options) error {
	log := o.Logger()
	verifier := newVerifier(log, o)
	ctx, stop := context.WithCancel(ctx)
	defer stop()

	mux := http.NewServeMux()
	ok := func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }
	mux.HandleFunc("GET /healthz", ok)
	mux.HandleFunc("GET /readyz", ok)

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
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), o.ShutdownTimeout)
	defer cancel()
	var errs []error
	if err := srv.Shutdown(sctx); err != nil {
		errs = append(errs, fmt.Errorf("shutdown: %w", err))
	}
	if err := <-httpErr; !errors.Is(err, http.ErrServerClosed) {
		errs = append(errs, err)
	}
	if err := <-grpcErr; err != nil {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}
