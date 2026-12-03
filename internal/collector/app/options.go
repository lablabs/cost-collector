package app

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"time"

	"github.com/go-logr/logr"
	"github.com/spf13/pflag"

	"github.com/lablabs/cost-collector/internal/collector/ingest"
)

// Options holds all settings of cost-collector.
type Options struct {
	LogLevel        string
	LogFormat       string
	ListenAddress   string
	ShutdownTimeout time.Duration
	GRPCListen      []string
	NATS            NATSOptions
	Pricing         PricingOptions
	ClickHouse      ClickHouseOptions

	grpcSpecs []ingest.ListenSpec
}

// defaultNATSServerName is the NATS server name when --nats-server-name is empty.
const defaultNATSServerName = "cost-collector"

// NATSOptions holds the settings of the embedded NATS server.
type NATSOptions struct {
	Enabled         bool
	ServerName      string
	ClientListen    string
	WebsocketListen string
	ClusterName     string
	ClusterListen   string
	Routes          []string
	StoreDir        string
	StreamReplicas  int
	IssuerSeedFile  string
	MonitorListen   string
}

// NewOptions returns Options with the default values.
func NewOptions() *Options {
	return &Options{
		LogLevel:        "info",
		LogFormat:       "json",
		ListenAddress:   ":8080",
		ShutdownTimeout: 15 * time.Second,
		NATS: NATSOptions{
			ClientListen:   ":4222",
			ClusterName:    "cost",
			StoreDir:       "/data/nats",
			StreamReplicas: 1,
		},
		Pricing: PricingOptions{
			SpotSchedule:             "0 5 * * * *",
			SpotInitialLookback:      24 * time.Hour,
			SpotProductDescriptions:  []string{"Linux/UNIX"},
			OnDemandSchedule:         "0 0 */6 * * *",
			OnDemandOperatingSystems: []string{"Linux"},
			OnDemandBaseURL:          "https://pricing.us-east-1.amazonaws.com",
			JobTimeout:               30 * time.Minute,
		},
		ClickHouse: ClickHouseOptions{
			Database: "cost",
			Username: "default",
		},
	}
}

// AddGlobalFlags registers the flags that all subcommands share.
func (o *Options) AddGlobalFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.LogLevel, "log-level", o.LogLevel, "Log level: debug, info, warn or error.")
	fs.StringVar(&o.LogFormat, "log-format", o.LogFormat, "Log format: json or text.")
}

// AddServeFlags registers the flags of the serve subcommand.
func (o *Options) AddServeFlags(fs *pflag.FlagSet) {
	fs.StringVar(&o.ListenAddress, "listen-address", o.ListenAddress, "Address of the HTTP server.")
	fs.DurationVar(&o.ShutdownTimeout, "shutdown-timeout", o.ShutdownTimeout,
		"Graceful shutdown timeout. Open agent streams can make the shutdown take this long.")
	fs.StringArrayVar(&o.GRPCListen, "grpc-listen", o.GRPCListen,
		"gRPC listener as tcp://<host>:<port> or unix://<absolute path>, with optional ?auth=token|none. "+
			"Repeat the flag for more listeners. The environment variable takes one spec.")
	o.addNATSFlags(fs)
	o.addPricingFlags(fs)
}

// addNATSFlags registers the flags of the embedded NATS server.
func (o *Options) addNATSFlags(fs *pflag.FlagSet) {
	n := &o.NATS
	fs.BoolVar(&n.Enabled, "nats-enabled", n.Enabled,
		"Open the embedded NATS server to the agents: client and WebSocket listeners, auth callout and ingest stream. "+
			"The server always runs for the price jobs.")
	fs.StringVar(&n.ServerName, "nats-server-name", n.ServerName,
		"Unique, stable name of this NATS server. Required with --nats-enabled or --nats-cluster-listen. "+
			"Empty means "+defaultNATSServerName+".")
	fs.StringVar(&n.ClientListen, "nats-client-listen", n.ClientListen, "Address of the NATS client port. Used only with --nats-enabled.")
	fs.StringVar(&n.WebsocketListen, "nats-websocket-listen", n.WebsocketListen,
		"Address of the NATS WebSocket port (plaintext). Empty disables it. Used only with --nats-enabled.")
	fs.StringVar(&n.ClusterName, "nats-cluster-name", n.ClusterName, "Name of the NATS cluster.")
	fs.StringVar(&n.ClusterListen, "nats-cluster-listen", n.ClusterListen,
		"Address of the NATS route port, for example :6222. Empty means a single node.")
	fs.StringArrayVar(&n.Routes, "nats-routes", n.Routes,
		"NATS route URL (nats://<host>:<port>) without credentials. Repeat the flag to list all nodes, including this one.")
	fs.StringVar(&n.StoreDir, "nats-store-dir", n.StoreDir,
		"Directory of the JetStream store. The server always uses it, also without --nats-enabled.")
	fs.IntVar(&n.StreamReplicas, "nats-stream-replicas", n.StreamReplicas,
		"Replicas of the ingest stream and the job stream: 1, 3 or 5. Must not be larger than the node count.")
	fs.StringVar(&n.IssuerSeedFile, "nats-callout-issuer-seed-file", n.IssuerSeedFile,
		"File with the account NKey seed that signs callout answers and makes the route password. "+
			"Required with --nats-enabled or --nats-cluster-listen.")
	fs.StringVar(&n.MonitorListen, "nats-monitor-listen", n.MonitorListen,
		"Address of the NATS HTTP monitoring port, for example :8222. Empty disables it.")
}

// validate returns all problems in the NATS settings.
// The embedded server always runs, so the route and replica checks always run.
func (n *NATSOptions) validate() []error {
	var errs []error
	if n.Enabled || n.ClusterListen != "" {
		if n.ServerName == "" {
			errs = append(errs, errors.New("--nats-server-name is required when --nats-enabled or --nats-cluster-listen is set"))
		}
		if n.IssuerSeedFile == "" {
			errs = append(errs, errors.New("--nats-callout-issuer-seed-file is required when --nats-enabled or --nats-cluster-listen is set"))
		}
	}
	nodes := 1
	if len(n.Routes) > 0 {
		nodes = len(n.Routes)
		if n.ClusterListen == "" {
			errs = append(errs, errors.New("--nats-routes needs --nats-cluster-listen"))
		}
	}
	for i, r := range n.Routes {
		// The errors show the redacted URL, so a password in a route does not reach the log.
		u, err := url.Parse(r)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("invalid --nats-routes (item %d): cannot parse the URL; use nats://<host>:<port>", i+1))
		case u.Scheme != "nats" || u.Hostname() == "" || u.Port() == "" || u.User != nil:
			errs = append(errs, fmt.Errorf("invalid --nats-routes %q: use nats://<host>:<port> without credentials", u.Redacted()))
		}
	}
	switch n.StreamReplicas {
	case 1, 3, 5:
		if n.StreamReplicas > nodes {
			errs = append(errs, fmt.Errorf("--nats-stream-replicas=%d needs at least %d nodes, found %d: list all nodes in --nats-routes",
				n.StreamReplicas, n.StreamReplicas, nodes))
		}
	default:
		errs = append(errs, fmt.Errorf("invalid --nats-stream-replicas %d: use 1, 3 or 5", n.StreamReplicas))
	}
	return errs
}

// Validate returns all problems in Options as one joined error.
func (o *Options) Validate() error {
	var errs []error
	if _, err := o.slogLevel(); err != nil {
		errs = append(errs, err)
	}
	if o.LogFormat != "json" && o.LogFormat != "text" {
		errs = append(errs, fmt.Errorf("invalid --log-format %q: use json or text", o.LogFormat))
	}
	if o.ListenAddress == "" {
		errs = append(errs, errors.New("--listen-address must not be empty"))
	}
	if o.ShutdownTimeout <= 0 {
		errs = append(errs, errors.New("--shutdown-timeout must be positive"))
	}
	o.grpcSpecs = nil
	seen := map[string]bool{}
	for _, raw := range o.GRPCListen {
		spec, err := ingest.ParseListenSpec(raw)
		if err != nil {
			errs = append(errs, fmt.Errorf("invalid --grpc-listen: %w", err))
			continue
		}
		key := spec.Network + "://" + spec.Address
		if seen[key] {
			errs = append(errs, fmt.Errorf("duplicate --grpc-listen address %q", raw))
			continue
		}
		seen[key] = true
		o.grpcSpecs = append(o.grpcSpecs, spec)
	}
	errs = append(errs, o.NATS.validate()...)
	errs = append(errs, o.Pricing.validate(o.ClickHouse)...)
	return errors.Join(errs...)
}

// GRPCListenSpecs returns the parsed --grpc-listen specs. Call it after Validate.
func (o *Options) GRPCListenSpecs() []ingest.ListenSpec { return o.grpcSpecs }

// Logger builds the logger from the log options. Call it after Validate.
func (o *Options) Logger() logr.Logger { return o.newLogger(os.Stderr) }

// newLogger builds the logger from the log options and writes to w.
func (o *Options) newLogger(w io.Writer) logr.Logger {
	lvl, _ := o.slogLevel()
	opts := &slog.HandlerOptions{Level: lvl}
	var h slog.Handler = slog.NewJSONHandler(w, opts)
	if o.LogFormat == "text" {
		h = slog.NewTextHandler(w, opts)
	}
	return logr.FromSlogHandler(h)
}

func (o *Options) slogLevel() (slog.Level, error) {
	var lvl slog.Level
	if err := lvl.UnmarshalText([]byte(o.LogLevel)); err != nil {
		return lvl, fmt.Errorf("invalid --log-level %q: use debug, info, warn or error", o.LogLevel)
	}
	return lvl, nil
}
