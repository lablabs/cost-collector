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
	{"external", "auth-external-api", "external-api-enabled", func(o *Options) *APIOptions { return &o.ExternalAPI }},
	{"public", "auth-public-api", "public-api-enabled", func(o *Options) *APIOptions { return &o.PublicAPI }},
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
				o.GRPCListen = []string{"unix:///run/g.sock"}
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
		o.NATS = NATSOptions{Enabled: true, ServerName: "n", IssuerSeedFile: "/s", StreamReplicas: 1}
		o.Auth.JWKSFile = "/k"
	}
	// shared turns on both APIs with the JWK set file /k and the same role.
	shared := func(o *Options) {
		o.ExternalAPI.Enabled, o.ExternalAPI.Auth.JWKSFile, o.ExternalAPI.Auth.RequiredRole = true, "/k", "r"
		o.PublicAPI.Enabled, o.PublicAPI.Auth.JWKSFile, o.PublicAPI.Auth.RequiredRole = true, "/k", "r"
	}
	tests := []struct {
		name    string
		mutate  func(o *Options)
		wantErr string
	}{
		{"defaults with one shared key set", func(o *Options) {
			natsOn(o)
			o.ExternalAPI.Enabled, o.ExternalAPI.Auth.JWKSFile = true, "/k"
			o.PublicAPI.Enabled, o.PublicAPI.Auth.JWKSFile = true, "/k"
		}, ""},
		{"external and public: all equal", shared, "--auth-external-api-* and --auth-public-api-* " + sameTokens},
		{"external and public: other audience", func(o *Options) { shared(o); o.PublicAPI.Auth.Audience = "ui" }, ""},
		{"external and public: other issuer", func(o *Options) { shared(o); o.PublicAPI.Auth.Issuer = "https://i" }, ""},
		{"external and public: other key set", func(o *Options) { shared(o); o.PublicAPI.Auth.JWKSFile = "/p" }, ""},
		{"external and public: file and url", func(o *Options) {
			shared(o)
			o.PublicAPI.Auth.JWKSFile, o.PublicAPI.Auth.JWKSURL = "", "https://p/j"
		}, ""},
		{"external and public: other role", func(o *Options) { shared(o); o.PublicAPI.Auth.RequiredRole = "u" }, ""},
		{"public disabled", func(o *Options) {
			shared(o)
			o.PublicAPI.Enabled, o.PublicAPI.Auth.JWKSFile = false, ""
		}, ""},
		{"agent and external: all equal", func(o *Options) {
			natsOn(o)
			o.ExternalAPI.Enabled, o.ExternalAPI.Auth.JWKSFile, o.ExternalAPI.Auth.RequiredRole = true, "/k", "cost-agent"
		}, "--auth-* and --auth-external-api-* " + sameTokens},
		{"agent and public: all equal", func(o *Options) {
			natsOn(o)
			o.PublicAPI.Enabled, o.PublicAPI.Auth.JWKSFile, o.PublicAPI.Auth.RequiredRole = true, "/k", "cost-agent"
		}, "--auth-* and --auth-public-api-* " + sameTokens},
		{"agent and external: same role, other key set", func(o *Options) {
			natsOn(o)
			o.ExternalAPI.Enabled, o.ExternalAPI.Auth.JWKSFile, o.ExternalAPI.Auth.RequiredRole = true, "/e", "cost-agent"
		}, ""},
		{"agent off: same settings as external", func(o *Options) {
			o.ExternalAPI.Enabled, o.ExternalAPI.Auth.JWKSFile, o.ExternalAPI.Auth.RequiredRole = true, "/k", "cost-agent"
		}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := NewOptions()
			o.GRPCListen = []string{"unix:///run/g.sock"}
			tt.mutate(o)
			checkValidate(t, o, tt.wantErr)
		})
	}
}

func TestAPIOptionsDefaultsAndConfig(t *testing.T) {
	o := NewOptions()
	if o.ExternalAPI.Enabled || o.PublicAPI.Enabled {
		t.Fatal("the APIs must be off by default")
	}
	for role, a := range map[string]AuthOptions{"cost-agent": o.Auth, "cost-reader": o.ExternalAPI.Auth, "cost-user": o.PublicAPI.Auth} {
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
	t.Setenv("COST_COLLECTOR_AUTH_PUBLIC_API_ALGORITHMS", "HS256")
	_, err = execute(context.Background(), t, "serve")
	if err == nil || !strings.Contains(err.Error(), "HS256") {
		t.Fatalf("error = %v, want the algorithm error from env", err)
	}
}

func TestAPIAuthTenantClaimEnv(t *testing.T) {
	t.Setenv("COST_COLLECTOR_AUTH_EXTERNAL_API_TENANT_CLAIM", "tenants")
	t.Setenv("COST_COLLECTOR_AUTH_PUBLIC_API_TENANT_CLAIM", "orgs")
	o := NewOptions()
	fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
	o.AddServeFlags(fs)
	if err := cliutil.BindEnv(fs, EnvPrefix); err != nil {
		t.Fatal(err)
	}
	if o.ExternalAPI.Auth.TenantClaim != "tenants" || o.PublicAPI.Auth.TenantClaim != "orgs" || o.Auth.TenantClaim != "tenant_id" {
		t.Fatalf("claims: external %q, public %q, agent %q", o.ExternalAPI.Auth.TenantClaim, o.PublicAPI.Auth.TenantClaim, o.Auth.TenantClaim)
	}
}
