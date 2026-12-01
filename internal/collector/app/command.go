// Package app holds the cost-collector command line: the Options, the cobra
// command tree and the serve function.
package app

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/lablabs/cost-collector/internal/cliutil"
	"github.com/lablabs/cost-collector/internal/identity"
	"github.com/lablabs/cost-collector/internal/version"
)

// EnvPrefix is the prefix of all cost-collector environment variables.
const EnvPrefix = "COST_COLLECTOR"

// NewRootCommand builds the cost-collector command tree.
func NewRootCommand() *cobra.Command {
	o := NewOptions()
	root := cliutil.NewRoot("cost-collector", "Receive and analyse cluster inventory sent by cost-agent",
		"cost-collector runs centrally. For now it only serves health endpoints.\n\n"+
			cliutil.EnvUsage(EnvPrefix, "log-level"),
		EnvPrefix)
	o.AddGlobalFlags(root.PersistentFlags())

	serve := &cobra.Command{
		Use:   "serve",
		Short: "Start the HTTP server",
		Long:  "Start the HTTP server.\n\n" + cliutil.EnvUsage(EnvPrefix, "listen-address"),
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := o.Validate(); err != nil {
				return err
			}
			return serve(cmd.Context(), o)
		},
	}
	o.AddServeFlags(serve.Flags())

	root.AddCommand(serve, newDevTokenCommand(), cliutil.NewVersionCommand())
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
	} else if err := identity.ValidToken("tenant_id", o.TenantID); err != nil {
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

// serve runs the HTTP server until ctx is done, then shuts it down gracefully.
func serve(ctx context.Context, o *Options) error {
	log := o.Logger()

	mux := http.NewServeMux()
	ok := func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok")) }
	mux.HandleFunc("GET /healthz", ok)
	mux.HandleFunc("GET /readyz", ok)

	srv := &http.Server{
		Addr:              o.ListenAddress,
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}
	errc := make(chan error, 1)
	go func() {
		log.Info("starting cost-collector", "version", version.String(), "address", srv.Addr)
		errc <- srv.ListenAndServe()
	}()

	select {
	case err := <-errc:
		return err
	case <-ctx.Done():
	}
	log.Info("shutting down")
	sctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), o.ShutdownTimeout)
	defer cancel()
	if err := srv.Shutdown(sctx); err != nil {
		return fmt.Errorf("shutdown: %w", err)
	}
	if err := <-errc; !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
