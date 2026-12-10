package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/lablabs/cost-collector/internal/cliutil"
)

// apiGroup selects the options of one HTTP API in a test.
type apiGroup struct {
	name    string
	prefix  string
	enabled string
	opts    func(o *Options) *APIOptions
}

var apiGroups = []apiGroup{
	{"analytics", "auth-analytics-api", "analytics-api-enabled", func(o *Options) *APIOptions { return &o.AnalyticsAPI }},
	{"data", "auth-data-api", "data-api-enabled", func(o *Options) *APIOptions { return &o.DataAPI }},
}

func TestAPIOptionsValidate(t *testing.T) {
	for _, g := range apiGroups {
		p := "--" + g.prefix
		tests := []struct {
			name    string
			mutate  func(a *APIOptions)
			wantErr string
		}{
			{"enabled, no source", func(a *APIOptions) { a.Enabled = true },
				"set " + p + "-jwks-file or " + p + "-jwks-url: --" + g.enabled + " needs a JWK set"},
			{"enabled, file", func(a *APIOptions) { a.Enabled = true; a.Auth.JWKSFile = "/k" }, ""},
			{"both sources", func(a *APIOptions) {
				a.Enabled = true
				a.Auth.JWKSFile = "/k"
				a.Auth.JWKSURL = "https://p/j"
			}, "set only one of " + p + "-jwks-file and " + p + "-jwks-url"},
			{"source without enabled", func(a *APIOptions) { a.Auth.JWKSFile = "/k" }, p + "-jwks-* flags need --" + g.enabled},
			{"ca file without url", func(a *APIOptions) {
				a.Enabled = true
				a.Auth.JWKSFile = "/k"
				a.Auth.JWKSCAFile = "/ca.pem"
			}, p + "-jwks-ca-file needs " + p + "-jwks-url"},
			{"http url", func(a *APIOptions) { a.Enabled = true; a.Auth.JWKSURL = "http://p/j" }, p + "-jwks-url must use https"},
			{"short refresh", func(a *APIOptions) {
				a.Enabled = true
				a.Auth.JWKSFile = "/k"
				a.Auth.JWKSRefreshInterval = 30 * time.Second
			}, p + "-jwks-refresh-interval"},
		}
		for _, tt := range tests {
			t.Run(g.name+"/"+tt.name, func(t *testing.T) {
				o := NewOptions()
				o.IngestGRPCListen = []string{"unix:///run/g.sock"}
				tt.mutate(g.opts(o))
				checkValidate(t, o, tt.wantErr)
			})
		}
	}
}

// checkValidate runs Validate and checks that the error contains wantErr, or that there is no error when wantErr is empty.
func checkValidate(t *testing.T, o *Options, wantErr string) {
	t.Helper()
	err := o.Validate()
	if wantErr == "" {
		if err != nil {
			t.Fatalf("Validate() error = %v", err)
		}
		return
	}
	if err == nil || !strings.Contains(err.Error(), wantErr) {
		t.Fatalf("Validate() error = %v, want %q", err, wantErr)
	}
}

func TestTokenSeparation(t *testing.T) {
	const sameTokens = "accept the same tokens"
	// natsOn turns on the agent verifier with the JWK set file /k.
	natsOn := func(o *Options) {
		o.NATS = NATSOptions{IngestEnabled: true, ServerName: "n", IssuerSeedFile: "/s", StreamReplicas: 1}
		o.IngestAuth.JWKSFile = "/k"
	}
	// shared turns on both APIs with the JWK set file /k and the same role.
	shared := func(o *Options) {
		o.AnalyticsAPI.Enabled, o.AnalyticsAPI.Auth.JWKSFile, o.AnalyticsAPI.Auth.RequiredRole = true, "/k", "r"
		o.DataAPI.Enabled, o.DataAPI.Auth.JWKSFile, o.DataAPI.Auth.RequiredRole = true, "/k", "r"
	}
	tests := []struct {
		name    string
		mutate  func(o *Options)
		wantErr string
	}{
		{"defaults with one shared key set", func(o *Options) {
			natsOn(o)
			o.AnalyticsAPI.Enabled, o.AnalyticsAPI.Auth.JWKSFile = true, "/k"
			o.DataAPI.Enabled, o.DataAPI.Auth.JWKSFile = true, "/k"
		}, ""},
		{"analytics and data: all equal", shared, "--auth-analytics-api-* and --auth-data-api-* " + sameTokens},
		{"analytics and data: other audience", func(o *Options) { shared(o); o.DataAPI.Auth.Audience = "ui" }, ""},
		{"analytics and data: other issuer", func(o *Options) { shared(o); o.DataAPI.Auth.Issuer = "https://i" }, ""},
		{"analytics and data: other key set", func(o *Options) { shared(o); o.DataAPI.Auth.JWKSFile = "/p" }, ""},
		{"analytics and data: file and url", func(o *Options) {
			shared(o)
			o.DataAPI.Auth.JWKSFile, o.DataAPI.Auth.JWKSURL = "", "https://p/j"
		}, ""},
		{"analytics and data: other role", func(o *Options) { shared(o); o.DataAPI.Auth.RequiredRole = "u" }, ""},
		{"data disabled", func(o *Options) {
			shared(o)
			o.DataAPI.Enabled, o.DataAPI.Auth.JWKSFile = false, ""
		}, ""},
		{"ingest and analytics: all equal", func(o *Options) {
			natsOn(o)
			o.AnalyticsAPI.Enabled, o.AnalyticsAPI.Auth.JWKSFile, o.AnalyticsAPI.Auth.RequiredRole = true, "/k", "cost-agent"
		}, "--auth-ingest-* and --auth-analytics-api-* " + sameTokens},
		{"agent and data: all equal", func(o *Options) {
			natsOn(o)
			o.DataAPI.Enabled, o.DataAPI.Auth.JWKSFile, o.DataAPI.Auth.RequiredRole = true, "/k", "cost-agent"
		}, "--auth-ingest-* and --auth-data-api-* " + sameTokens},
		{"ingest and analytics: same role, other key set", func(o *Options) {
			natsOn(o)
			o.AnalyticsAPI.Enabled, o.AnalyticsAPI.Auth.JWKSFile, o.AnalyticsAPI.Auth.RequiredRole = true, "/e", "cost-agent"
		}, ""},
		{"ingest off: same settings as analytics", func(o *Options) {
			o.AnalyticsAPI.Enabled, o.AnalyticsAPI.Auth.JWKSFile, o.AnalyticsAPI.Auth.RequiredRole = true, "/k", "cost-agent"
		}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := NewOptions()
			o.IngestGRPCListen = []string{"unix:///run/g.sock"}
			tt.mutate(o)
			checkValidate(t, o, tt.wantErr)
		})
	}
}

func TestAPIOptionsDefaultsAndConfig(t *testing.T) {
	o := NewOptions()
	if o.AnalyticsAPI.Enabled || o.DataAPI.Enabled {
		t.Fatal("the APIs must be off by default")
	}
	for role, a := range map[string]AuthOptions{"cost-agent": o.IngestAuth, "cost-reader": o.AnalyticsAPI.Auth, "cost-user": o.DataAPI.Auth} {
		c := a.config()
		if c.RequiredRole != role {
			t.Errorf("%s: role = %q, want %q", a.prefix, c.RequiredRole, role)
		}
		if c.MultiTenant != (role != "cost-agent") {
			t.Errorf("%s: multi-tenant = %v", a.prefix, c.MultiTenant)
		}
	}
}

func TestAPIAuthFlagsAndEnv(t *testing.T) {
	out, err := execute(context.Background(), t, "serve", "--help")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out, "--api-enabled") || strings.Contains(out, "--api-auth-") {
		t.Error("help still has the old --api-* flags")
	}
	for _, g := range apiGroups {
		flags := []string{g.enabled}
		for _, f := range []string{"jwks-file", "jwks-url", "jwks-ca-file", "jwks-refresh-interval", "jwks-min-refresh-interval",
			"issuer", "audience", "tenant-claim", "role-claim", "required-role", "algorithms", "clock-skew"} {
			flags = append(flags, g.prefix+"-"+f)
		}
		for _, f := range flags {
			if !strings.Contains(out, "--"+f) {
				t.Errorf("help lacks --%s", f)
			}
		}
	}
	// The env variable sets the flag: the invalid algorithm shows in the validation error.
	t.Setenv("COST_COLLECTOR_AUTH_DATA_API_ALGORITHMS", "HS256")
	_, err = execute(context.Background(), t, "serve")
	if err == nil || !strings.Contains(err.Error(), "HS256") {
		t.Fatalf("error = %v, want the algorithm error from env", err)
	}
}

func TestAPIAuthTenantClaimEnv(t *testing.T) {
	t.Setenv("COST_COLLECTOR_AUTH_ANALYTICS_API_TENANT_CLAIM", "tenants")
	t.Setenv("COST_COLLECTOR_AUTH_DATA_API_TENANT_CLAIM", "orgs")
	o := NewOptions()
	fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
	o.AddServeFlags(fs)
	if err := cliutil.BindEnv(fs, EnvPrefix); err != nil {
		t.Fatal(err)
	}
	if o.AnalyticsAPI.Auth.TenantClaim != "tenants" || o.DataAPI.Auth.TenantClaim != "orgs" || o.IngestAuth.TenantClaim != "tenant_id" {
		t.Fatalf("claims: analytics %q, data %q, ingest %q", o.AnalyticsAPI.Auth.TenantClaim, o.DataAPI.Auth.TenantClaim, o.IngestAuth.TenantClaim)
	}
}

func TestTokenSeparationSkipsCustom(t *testing.T) {
	authorizer := func(o *Options) { o.Authorizer.Address, o.Authorizer.TokenFile = "dns:///a:50051", "/t" }
	tests := []struct {
		name   string
		mutate func(o *Options)
	}{
		{"analytics and data custom", func(o *Options) {
			authorizer(o)
			o.AnalyticsAPI.Enabled, o.AnalyticsAPI.Auth.Mode = true, "custom"
			o.DataAPI.Enabled, o.DataAPI.Auth.Mode = true, "custom"
		}},
		{"analytics custom, data jwt", func(o *Options) {
			authorizer(o)
			o.AnalyticsAPI.Enabled, o.AnalyticsAPI.Auth.Mode = true, "custom"
			o.DataAPI.Enabled, o.DataAPI.Auth.JWKSFile = true, "/k"
		}},
		{"ingest custom, analytics jwt with the agent role", func(o *Options) {
			authorizer(o)
			o.NATS = NATSOptions{IngestEnabled: true, ServerName: "n", IssuerSeedFile: "/s", StreamReplicas: 1}
			o.IngestAuth.Mode = "custom"
			o.AnalyticsAPI.Enabled, o.AnalyticsAPI.Auth.JWKSFile, o.AnalyticsAPI.Auth.RequiredRole = true, "/k", "cost-agent"
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := NewOptions()
			o.IngestGRPCListen = []string{"unix:///run/g.sock"}
			tt.mutate(o)
			checkValidate(t, o, "")
		})
	}
}
