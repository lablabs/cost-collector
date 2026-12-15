package app

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/url"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/spf13/pflag"

	"github.com/lablabs/cost-collector/internal/auth"
	"github.com/lablabs/cost-collector/internal/authz"
	"github.com/lablabs/cost-collector/internal/collector/api"
	"github.com/lablabs/cost-collector/internal/collector/ingest"
	"github.com/lablabs/cost-collector/internal/collector/natsserver"
	"github.com/lablabs/cost-collector/internal/collector/store"
)

// Options holds all settings of cost-collector.
type Options struct {
	LogLevel      string
	LogFormat     string
	ListenAddress string
	// HTTPAPIBasePath is the base path of the analytics and data APIs (--http-api-base-path).
	HTTPAPIBasePath string
	// HTTPAPIDocsEnabled serves the Swagger UI and document at /api/docs (--http-api-docs-enabled).
	HTTPAPIDocsEnabled bool
	ShutdownTimeout    time.Duration
	IngestGRPCListen   []string
	NATS               NATSOptions
	ClickHouse         store.Options
	IngestAuth         AuthOptions
	AnalyticsAPI       APIOptions
	DataAPI            APIOptions
	Authorizer         AuthorizerOptions
	Pricing            PricingOptions
	Cost               CostOptions

	grpcSpecs []ingest.ListenSpec
}

// defaultNATSServerName is the NATS server name when --nats-server-name is empty.
const defaultNATSServerName = "cost-collector"

// NATSOptions holds the settings of the embedded NATS server.
type NATSOptions struct {
	IngestEnabled   bool
	ServerName      string
	ClientListen    string
	WebsocketListen string
	ClusterName     string
	ClusterListen   string
	Routes          []string
	StoreDir        string
	StreamReplicas  int
	IssuerSeedFile  string
	// IssuerSeedFormat is the format of IssuerSeedFile: nkey or secret (natsserver.SeedFormat).
	IssuerSeedFormat string
	MonitorListen    string
}

// Auth modes of a verifier: jwt checks the token against a JWK set, custom asks the external authorizer.
const (
	authModeJWT    = "jwt"
	authModeCustom = "custom"
)

// AuthOptions holds the settings of the token verifier.
type AuthOptions struct {
	Mode                                        string
	JWKSFile, JWKSURL, JWKSCAFile               string
	JWKSRefreshInterval, JWKSMinRefreshInterval time.Duration
	Issuer, Audience                            string
	TenantClaim, RoleClaim, RequiredRole        string
	Algorithms                                  []string
	ClockSkew                                   time.Duration

	prefix      string // flag prefix: "auth-ingest", "auth-analytics-api" or "auth-data-api"
	neededBy    string // text in the errors that names the consumer of the verifier
	multiTenant bool   // the tenant claim can hold many tenant IDs
	defaultRole string // default of RequiredRole

	firstLoadMsg string // log text when the first load of a JWK set URL fails
	logName      string // logger name of the verifier; empty keeps the logger as it is
}

// firstLoadAgentMsg and firstLoadAPIMsg are the log texts for a failed first load of a JWK set URL.
const (
	firstLoadAgentMsg = "first load of the JWK set failed; /readyz stays unready until a load works"
	firstLoadAPIMsg   = "first load of the JWK set failed; the API answers 503 until a load works"
)

// agentAuthNeededBy names the consumers of the agent verifier in error texts.
const agentAuthNeededBy = "a gRPC listener with auth=token or --ingest-nats-enabled"

// AuthorizerOptions holds the settings of the external authorizer that the verifiers in mode custom use.
type AuthorizerOptions struct {
	Address, TokenFile, CAFile string
	Insecure                   bool
	Timeout, MaxCacheTTL       time.Duration
}

// Defaults of the authorizer flags.
const (
	defaultAuthorizerTimeout     = 2 * time.Second
	defaultAuthorizerMaxCacheTTL = 5 * time.Minute
)

// APIOptions holds the settings of one HTTP API: the analytics API or the data API.
type APIOptions struct {
	Enabled bool
	Auth    AuthOptions
}

// NewOptions returns Options with the default values.
func NewOptions() *Options {
	return &Options{
		LogLevel:           "info",
		LogFormat:          "json",
		ListenAddress:      ":8080",
		HTTPAPIBasePath:    api.DefaultBasePath,
		HTTPAPIDocsEnabled: true,
		ShutdownTimeout:    15 * time.Second,
		ClickHouse:         store.NewOptions(),
		IngestAuth:         newAuthOptions("auth-ingest", "cost-agent", agentAuthNeededBy, firstLoadAgentMsg, "", false),
		AnalyticsAPI: APIOptions{Auth: newAuthOptions("auth-analytics-api", "cost-reader", "--analytics-api-enabled",
			firstLoadAPIMsg, "auth-analytics-api", true)},
		DataAPI: APIOptions{Auth: newAuthOptions("auth-data-api", "cost-user", "--data-api-enabled",
			firstLoadAPIMsg, "auth-data-api", true)},
		Authorizer: AuthorizerOptions{Timeout: defaultAuthorizerTimeout, MaxCacheTTL: defaultAuthorizerMaxCacheTTL},
		NATS: NATSOptions{
			ClientListen:     ":4222",
			ClusterName:      "cost",
			StoreDir:         "/data/nats",
			StreamReplicas:   1,
			IssuerSeedFormat: string(natsserver.SeedFormatNKey),
		},
		Cost: CostOptions{
			Schedule:        "0 5,20,35,50 * * * *",
			RecomputePeriod: 2 * time.Hour,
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
	fs.StringArrayVar(&o.IngestGRPCListen, "ingest-grpc-listen", o.IngestGRPCListen,
		"gRPC listener as tcp://<host>:<port> or unix://<absolute path>, with optional ?auth=token|none. "+
			"Repeat the flag for more listeners. The environment variable takes one spec.")
	o.addNATSFlags(fs)
	o.ClickHouse.AddFlags(fs)
	o.IngestAuth.addFlags(fs)
	fs.StringVar(&o.HTTPAPIBasePath, "http-api-base-path", o.HTTPAPIBasePath,
		"Base path of the analytics and data APIs, for example /cost-collector/v1: the analytics API is under <base>/analytics/, "+
			"the data API under <base>/data/, and the Swagger document at /api/docs uses it as basePath. "+
			"One or more /<segment> parts, outside /api/docs, /healthz and /readyz.")
	fs.BoolVar(&o.HTTPAPIDocsEnabled, "http-api-docs-enabled", o.HTTPAPIDocsEnabled,
		"Serve the Swagger UI at /api/docs and the OpenAPI document at /api/docs/swagger.json, without auth, "+
			"while the analytics or data API is on. Set false to hide them: their paths answer 404.")
	fs.BoolVar(&o.AnalyticsAPI.Enabled, "analytics-api-enabled", o.AnalyticsAPI.Enabled,
		"Mount the analytics API (Grafana, services) under <--http-api-base-path>/analytics/. In mode jwt it needs the --auth-analytics-api-jwks-* flags.")
	o.AnalyticsAPI.Auth.addFlags(fs)
	fs.BoolVar(&o.DataAPI.Enabled, "data-api-enabled", o.DataAPI.Enabled,
		"Mount the data API (UI) under <--http-api-base-path>/data/. In mode jwt it needs the --auth-data-api-jwks-* flags.")
	o.DataAPI.Auth.addFlags(fs)
	o.Authorizer.addFlags(fs)
	o.addPricingFlags(fs)
	o.addCostFlags(fs)
}

// newAuthOptions returns AuthOptions with the default values for the flags with the given prefix.
func newAuthOptions(prefix, requiredRole, neededBy, firstLoadMsg, logName string, multiTenant bool) AuthOptions {
	d := auth.DefaultConfig()
	return AuthOptions{
		Mode:                   authModeJWT,
		defaultRole:            requiredRole,
		prefix:                 prefix,
		neededBy:               neededBy,
		multiTenant:            multiTenant,
		firstLoadMsg:           firstLoadMsg,
		logName:                logName,
		JWKSRefreshInterval:    auth.DefaultRefreshInterval,
		JWKSMinRefreshInterval: auth.DefaultMinRefreshInterval,
		TenantClaim:            d.TenantClaim,
		RoleClaim:              d.RoleClaim,
		RequiredRole:           requiredRole,
		Algorithms:             d.Algorithms,
		ClockSkew:              d.ClockSkew,
	}
}

// flag returns the name of a flag of this verifier with the dashes, for example --auth-data-api-issuer.
func (a *AuthOptions) flag(name string) string { return "--" + a.prefix + "-" + name }

// addFlags registers the flags of the token verifier.
func (a *AuthOptions) addFlags(fs *pflag.FlagSet) {
	n := func(name string) string { return a.prefix + "-" + name }
	fs.StringVar(&a.Mode, n("mode"), a.Mode,
		"Token check: jwt (JWK set, the "+a.flag("jwks-*")+" flags) or custom (external authorizer, the --authorizer-* flags).")
	fs.StringVar(&a.JWKSFile, n("jwks-file"), a.JWKSFile, "Path of the public JWK set file. Set this or "+a.flag("jwks-url")+".")
	fs.StringVar(&a.JWKSURL, n("jwks-url"), a.JWKSURL, "HTTPS URL of the public JWK set. Set this or "+a.flag("jwks-file")+".")
	fs.StringVar(&a.JWKSCAFile, n("jwks-ca-file"), a.JWKSCAFile, "PEM file with the CA certificates for "+a.flag("jwks-url")+".")
	fs.DurationVar(&a.JWKSRefreshInterval, n("jwks-refresh-interval"), a.JWKSRefreshInterval,
		"Time between two loads of the JWK set. The minimum is 1m.")
	fs.DurationVar(&a.JWKSMinRefreshInterval, n("jwks-min-refresh-interval"), a.JWKSMinRefreshInterval,
		"Shortest time between two loads that an unknown kid causes.")
	fs.StringVar(&a.Issuer, n("issuer"), a.Issuer, "Required iss claim. Empty means no check.")
	fs.StringVar(&a.Audience, n("audience"), a.Audience, "Required aud value. Empty means no check.")
	fs.StringVar(&a.TenantClaim, n("tenant-claim"), a.TenantClaim, "Name of the claim with the tenant ID.")
	fs.StringVar(&a.RoleClaim, n("role-claim"), a.RoleClaim, "Name of the claim with the role.")
	fs.StringVar(&a.RequiredRole, n("required-role"), a.RequiredRole, "Role that the token must have.")
	fs.StringSliceVar(&a.Algorithms, n("algorithms"), a.Algorithms, "Allowed alg values: ES256, EdDSA or RS256.")
	fs.DurationVar(&a.ClockSkew, n("clock-skew"), a.ClockSkew, "Tolerance for exp, nbf and iat.")
}

// config returns the verifier rules.
func (a *AuthOptions) config() auth.Config {
	return auth.Config{
		Issuer: a.Issuer, Audience: a.Audience,
		TenantClaim: a.TenantClaim, RoleClaim: a.RoleClaim, RequiredRole: a.RequiredRole,
		Algorithms: a.Algorithms, ClockSkew: a.ClockSkew, MultiTenant: a.multiTenant,
	}
}

// custom reports whether the verifier is in use and in mode custom.
func (a *AuthOptions) custom(needed bool) bool { return needed && a.Mode == authModeCustom }

// validate returns all problems in the auth settings. needed tells that a consumer uses the verifier.
// In mode custom, the JWT flags must stay at their defaults.
func (a *AuthOptions) validate(needed bool) []error {
	var errs []error
	if a.Mode != authModeJWT && a.Mode != authModeCustom {
		errs = append(errs, fmt.Errorf("%s must be jwt or custom, got %q", a.flag("mode"), a.Mode))
	}
	if a.custom(needed) {
		return append(errs, a.validateCustom()...)
	}
	file, url := a.flag("jwks-file"), a.flag("jwks-url")
	switch {
	case needed && a.JWKSFile == "" && a.JWKSURL == "":
		errs = append(errs, fmt.Errorf("set %s or %s: %s needs a JWK set", file, url, a.neededBy))
	case a.JWKSFile != "" && a.JWKSURL != "":
		errs = append(errs, fmt.Errorf("set only one of %s and %s", file, url))
	case !needed && (a.JWKSFile != "" || a.JWKSURL != "" || a.JWKSCAFile != ""):
		errs = append(errs, fmt.Errorf("%s need %s", a.flag("jwks-*")+" flags", a.neededBy))
	}
	if a.JWKSCAFile != "" && a.JWKSURL == "" {
		errs = append(errs, fmt.Errorf("%s needs %s", a.flag("jwks-ca-file"), url))
	}
	if a.JWKSURL != "" && !strings.HasPrefix(a.JWKSURL, "https://") {
		errs = append(errs, fmt.Errorf("%s must use https", url))
	}
	if a.JWKSRefreshInterval < time.Minute {
		errs = append(errs, fmt.Errorf("%s %s is too short: the minimum is 1m", a.flag("jwks-refresh-interval"), a.JWKSRefreshInterval))
	}
	if a.JWKSMinRefreshInterval <= 0 {
		errs = append(errs, fmt.Errorf("%s must be positive", a.flag("jwks-min-refresh-interval")))
	}
	if err := a.config().Validate(); err != nil {
		errs = append(errs, fmt.Errorf("invalid %s settings: %w", a.flag("*"), err))
	}
	return errs
}

// validateCustom returns an error for each JWT flag that is not at its default. These flags apply only to mode jwt.
func (a *AuthOptions) validateCustom() []error {
	d := auth.DefaultConfig()
	changed := []struct {
		name string
		set  bool
	}{
		{"jwks-file", a.JWKSFile != ""},
		{"jwks-url", a.JWKSURL != ""},
		{"jwks-ca-file", a.JWKSCAFile != ""},
		{"jwks-refresh-interval", a.JWKSRefreshInterval != auth.DefaultRefreshInterval},
		{"jwks-min-refresh-interval", a.JWKSMinRefreshInterval != auth.DefaultMinRefreshInterval},
		{"issuer", a.Issuer != ""},
		{"audience", a.Audience != ""},
		{"required-role", a.RequiredRole != a.defaultRole},
		{"tenant-claim", a.TenantClaim != d.TenantClaim},
		{"role-claim", a.RoleClaim != d.RoleClaim},
		{"algorithms", !slices.Equal(a.Algorithms, d.Algorithms)},
	}
	var errs []error
	for _, c := range changed {
		if c.set {
			errs = append(errs, fmt.Errorf("%s applies only to mode jwt", a.flag(c.name)))
		}
	}
	return errs
}

// sameTokens reports whether a token that passes a also passes b: same JWK set source, issuer, audience and role.
func (a *AuthOptions) sameTokens(b *AuthOptions) bool {
	return a.JWKSFile == b.JWKSFile && a.JWKSURL == b.JWKSURL &&
		a.Issuer == b.Issuer && a.Audience == b.Audience && a.RequiredRole == b.RequiredRole
}

// validateTokenSeparation returns an error for each pair of enabled jwt verifiers that accept the same tokens.
// One difference in the JWK set source, the issuer, the audience or the role keeps the tokens apart.
func (o *Options) validateTokenSeparation() []error {
	type verifier struct {
		on   bool
		opts *AuthOptions
	}
	vs := []verifier{
		{o.verifierNeeded(), &o.IngestAuth},
		{o.AnalyticsAPI.Enabled, &o.AnalyticsAPI.Auth},
		{o.DataAPI.Enabled, &o.DataAPI.Auth},
	}
	// Two custom verifiers are kept apart by the api field of the request; the authorizer is responsible.
	for i := range vs {
		vs[i].on = vs[i].on && vs[i].opts.Mode == authModeJWT
	}
	var errs []error
	for i, a := range vs {
		for _, b := range vs[i+1:] {
			if a.on && b.on && a.opts.sameTokens(b.opts) {
				errs = append(errs, fmt.Errorf("%s and %s accept the same tokens: "+
					"set a different JWK set, issuer, audience or required role in one of them", a.opts.flag("*"), b.opts.flag("*")))
			}
		}
	}
	return errs
}

// verifierNeeded reports whether a consumer uses the token verifier:
// a gRPC listener with auth=token, or the NATS callout.
func (o *Options) verifierNeeded() bool {
	// Add each new consumer of the verifier here.
	return o.NATS.IngestEnabled || slices.ContainsFunc(o.grpcSpecs, func(s ingest.ListenSpec) bool { return s.Auth == ingest.AuthToken })
}

// customInUse reports whether a verifier that a consumer uses is in mode custom.
func (o *Options) customInUse() bool {
	return o.IngestAuth.custom(o.verifierNeeded()) || o.AnalyticsAPI.Auth.custom(o.AnalyticsAPI.Enabled) ||
		o.DataAPI.Auth.custom(o.DataAPI.Enabled)
}

// addFlags registers the flags of the external authorizer.
func (z *AuthorizerOptions) addFlags(fs *pflag.FlagSet) {
	fs.StringVar(&z.Address, "authorizer-address", z.Address,
		"gRPC target of the external authorizer, for example dns:///authz.example.svc:50051. Required when a verifier is in mode custom.")
	fs.StringVar(&z.TokenFile, "authorizer-token-file", z.TokenFile,
		"File with the shared secret for the authorizer. The collector reads it again when the file changes. "+
			"Required when a verifier is in mode custom.")
	fs.StringVar(&z.CAFile, "authorizer-ca-file", z.CAFile, "PEM file with the CA certificates for TLS. Empty means the system CAs.")
	fs.BoolVar(&z.Insecure, "authorizer-insecure", z.Insecure,
		"Use plaintext gRPC to the authorizer. Use it only for an authorizer in the same cluster, tests and development.")
	fs.DurationVar(&z.Timeout, "authorizer-timeout", z.Timeout,
		"Deadline of one authorizer call on gRPC ingest and HTTP. The NATS callout keeps its limit of 1.5s.")
	fs.DurationVar(&z.MaxCacheTTL, "authorizer-max-cache-ttl", z.MaxCacheTTL,
		"Upper limit for the cache time of an authorizer answer. 0 turns the cache off.")
}

// validateAuthorizer returns all problems in the authorizer settings.
// The --authorizer-* flags need a verifier in mode custom; their defaults do not count as set.
func (o *Options) validateAuthorizer() []error {
	z := &o.Authorizer
	var errs []error
	if o.customInUse() {
		if z.Address == "" {
			errs = append(errs, errors.New("--authorizer-address is required when a verifier is in mode custom"))
		}
		if z.TokenFile == "" {
			errs = append(errs, errors.New("--authorizer-token-file is required when a verifier is in mode custom"))
		}
	} else if z.Address != "" || z.TokenFile != "" || z.CAFile != "" || z.Insecure ||
		z.Timeout != defaultAuthorizerTimeout || z.MaxCacheTTL != defaultAuthorizerMaxCacheTTL {
		errs = append(errs, errors.New("--authorizer-* flags need a verifier in mode custom: "+
			"set --auth-ingest-mode, --auth-analytics-api-mode or --auth-data-api-mode to custom for a verifier in use"))
	}
	if z.Insecure && z.CAFile != "" {
		errs = append(errs, errors.New("--authorizer-insecure and --authorizer-ca-file exclude each other"))
	}
	if z.Timeout <= 0 {
		errs = append(errs, fmt.Errorf("--authorizer-timeout must be greater than 0, got %s", z.Timeout))
	}
	if z.MaxCacheTTL < 0 {
		errs = append(errs, fmt.Errorf("--authorizer-max-cache-ttl must not be negative, got %s", z.MaxCacheTTL))
	}
	return errs
}

// authzConfig returns the authorizer client settings. The cache size is the default of the client.
func (z *AuthorizerOptions) authzConfig() authz.Config {
	return authz.Config{Address: z.Address, TokenFile: z.TokenFile, CAFile: z.CAFile, Insecure: z.Insecure,
		Timeout: z.Timeout, MaxCacheTTL: z.MaxCacheTTL}
}

// addNATSFlags registers the flags of the embedded NATS server.
func (o *Options) addNATSFlags(fs *pflag.FlagSet) {
	n := &o.NATS
	fs.BoolVar(&n.IngestEnabled, "ingest-nats-enabled", n.IngestEnabled,
		"Open the embedded NATS server to the agents: client and WebSocket listeners, auth callout and ingest stream. "+
			"The server always runs for the price jobs.")
	fs.StringVar(&n.ServerName, "nats-server-name", n.ServerName,
		"Unique, stable name of this NATS server. Required with --ingest-nats-enabled or --nats-cluster-listen. "+
			"Empty means "+defaultNATSServerName+".")
	fs.StringVar(&n.ClientListen, "nats-client-listen", n.ClientListen, "Address of the NATS client port. Used only with --ingest-nats-enabled.")
	fs.StringVar(&n.WebsocketListen, "nats-websocket-listen", n.WebsocketListen,
		"Address of the NATS WebSocket port (plaintext). Empty disables it. Used only with --ingest-nats-enabled.")
	fs.StringVar(&n.ClusterName, "nats-cluster-name", n.ClusterName, "Name of the NATS cluster.")
	fs.StringVar(&n.ClusterListen, "nats-cluster-listen", n.ClusterListen,
		"Address of the NATS route port, for example :6222. Empty means a single node.")
	fs.StringArrayVar(&n.Routes, "nats-routes", n.Routes,
		"NATS route URL (nats://<host>:<port>) without credentials. Repeat the flag to list all nodes, including this one.")
	fs.StringVar(&n.StoreDir, "nats-store-dir", n.StoreDir,
		"Directory of the JetStream store. The server always uses it, also without --ingest-nats-enabled.")
	fs.IntVar(&n.StreamReplicas, "nats-stream-replicas", n.StreamReplicas,
		"Replicas of the ingest stream and the job stream: 1, 3 or 5. Must not be larger than the node count.")
	fs.StringVar(&n.IssuerSeedFile, "nats-callout-issuer-seed-file", n.IssuerSeedFile,
		"File with the issuer seed that signs callout answers and makes the route password. "+
			"--nats-callout-issuer-seed-format sets its format. Required with --ingest-nats-enabled or --nats-cluster-listen.")
	fs.StringVar(&n.IssuerSeedFormat, "nats-callout-issuer-seed-format", n.IssuerSeedFormat,
		"Format of --nats-callout-issuer-seed-file: nkey (an account NKey seed SA..., for example from dev-issuer-seed) or "+
			"secret (a random secret of at least 32 bytes, for example from openssl rand -hex 32; the account key is derived "+
			"from it with HKDF-SHA256). All nodes must use the same file and format.")
	fs.StringVar(&n.MonitorListen, "nats-monitor-listen", n.MonitorListen,
		"Address of the NATS HTTP monitoring port, for example :8222. Empty disables it.")
}

// validate returns all problems in the NATS settings.
// The embedded server always runs, so the route and replica checks always run.
func (n *NATSOptions) validate() []error {
	var errs []error
	if n.IngestEnabled || n.ClusterListen != "" {
		if n.ServerName == "" {
			errs = append(errs, errors.New("--nats-server-name is required when --ingest-nats-enabled or --nats-cluster-listen is set"))
		}
		if n.IssuerSeedFile == "" {
			errs = append(errs, errors.New("--nats-callout-issuer-seed-file is required when --ingest-nats-enabled or --nats-cluster-listen is set"))
		}
	}
	switch natsserver.SeedFormat(n.IssuerSeedFormat) {
	case "", natsserver.SeedFormatNKey, natsserver.SeedFormatSecret:
	default:
		errs = append(errs, fmt.Errorf("invalid --nats-callout-issuer-seed-format %q: use nkey or secret", n.IssuerSeedFormat))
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

// validateLog returns the problems in the log options.
func (o *Options) validateLog() []error {
	var errs []error
	if _, err := o.slogLevel(); err != nil {
		errs = append(errs, err)
	}
	if o.LogFormat != "json" && o.LogFormat != "text" {
		errs = append(errs, fmt.Errorf("invalid --log-format %q: use json or text", o.LogFormat))
	}
	return errs
}

// Validate returns all problems in Options as one joined error.
func (o *Options) Validate() error {
	errs := o.validateLog()
	if o.ListenAddress == "" {
		errs = append(errs, errors.New("--listen-address must not be empty"))
	}
	if o.ShutdownTimeout <= 0 {
		errs = append(errs, errors.New("--shutdown-timeout must be positive"))
	}
	o.grpcSpecs = nil
	seen := map[string]bool{}
	for _, raw := range o.IngestGRPCListen {
		spec, err := ingest.ParseListenSpec(raw)
		if err != nil {
			errs = append(errs, fmt.Errorf("invalid --ingest-grpc-listen: %w", err))
			continue
		}
		key := spec.Network + "://" + spec.Address
		if seen[key] {
			errs = append(errs, fmt.Errorf("duplicate --ingest-grpc-listen address %q", raw))
			continue
		}
		seen[key] = true
		o.grpcSpecs = append(o.grpcSpecs, spec)
	}
	if err := validateAPIBasePath(o.HTTPAPIBasePath); err != nil {
		errs = append(errs, err)
	}
	errs = append(errs, o.NATS.validate()...)
	errs = append(errs, o.ClickHouse.Validate()...)
	errs = append(errs, o.IngestAuth.validate(o.verifierNeeded())...)
	errs = append(errs, o.AnalyticsAPI.Auth.validate(o.AnalyticsAPI.Enabled)...)
	errs = append(errs, o.DataAPI.Auth.validate(o.DataAPI.Enabled)...)
	errs = append(errs, o.validateAuthorizer()...)
	errs = append(errs, o.validateTokenSeparation()...)
	errs = append(errs, o.Pricing.validate(o.ClickHouse)...)
	errs = append(errs, o.Cost.validate()...)
	return errors.Join(errs...)
}

// IngestGRPCListenSpecs returns the parsed --ingest-grpc-listen specs. Call it after Validate.
func (o *Options) IngestGRPCListenSpecs() []ingest.ListenSpec { return o.grpcSpecs }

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

// apiBasePathRE is one or more /<segment> parts of unreserved URL characters, with no trailing slash.
var apiBasePathRE = regexp.MustCompile(`^(/[A-Za-z0-9._~-]+)+$`)

// validateAPIBasePath checks --http-api-base-path: a clean absolute path that does not overlap the documents or the
// health endpoints.
func validateAPIBasePath(base string) error {
	if !apiBasePathRE.MatchString(base) {
		return fmt.Errorf("invalid --http-api-base-path %q: use /<segment>[/<segment>...] with letters, digits, '.', '_', '~' or '-', no trailing slash", base)
	}
	for _, reserved := range []string{api.DocsPath, "/healthz", "/readyz"} {
		if base == reserved || strings.HasPrefix(base, reserved+"/") {
			return fmt.Errorf("invalid --http-api-base-path %q: it overlaps %s", base, reserved)
		}
	}
	return nil
}
