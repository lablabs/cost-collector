package app

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/spf13/pflag"

	"github.com/lablabs/cost-collector/internal/cliutil"
)

func TestAPIOptionsValidate(t *testing.T) {
	tests := []struct {
		name    string
		mutate  func(o *Options)
		wantErr string
	}{
		{"enabled, no source", func(o *Options) { o.API.Enabled = true }, "set --api-auth-jwks-file or --api-auth-jwks-url: --api-enabled needs a JWK set"},
		{"enabled, file", func(o *Options) { o.API.Enabled = true; o.API.Auth.JWKSFile = "/k" }, ""},
		{"both sources", func(o *Options) {
			o.API.Enabled = true
			o.API.Auth.JWKSFile = "/k"
			o.API.Auth.JWKSURL = "https://p/j"
		}, "set only one of --api-auth-jwks-file and --api-auth-jwks-url"},
		{"source without enabled", func(o *Options) { o.API.Auth.JWKSFile = "/k" }, "--api-auth-jwks-* flags need --api-enabled"},
		{"ca file without url", func(o *Options) {
			o.API.Enabled = true
			o.API.Auth.JWKSFile = "/k"
			o.API.Auth.JWKSCAFile = "/ca.pem"
		}, "--api-auth-jwks-ca-file needs --api-auth-jwks-url"},
		{"http url", func(o *Options) { o.API.Enabled = true; o.API.Auth.JWKSURL = "http://p/j" }, "--api-auth-jwks-url must use https"},
		{"short refresh", func(o *Options) {
			o.API.Enabled = true
			o.API.Auth.JWKSFile = "/k"
			o.API.Auth.JWKSRefreshInterval = 30 * time.Second
		}, "--api-auth-jwks-refresh-interval"},
		{"same role as agents", func(o *Options) {
			o.API.Enabled = true
			o.API.Auth.JWKSFile = "/k"
			o.API.Auth.RequiredRole = "cost-agent"
			o.NATS = NATSOptions{Enabled: true, ServerName: "n", IssuerSeedFile: "/s", StreamReplicas: 1}
			o.Auth.JWKSFile = "/a"
		}, "--api-auth-required-role must differ from --auth-required-role"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := NewOptions()
			o.GRPCListen = []string{"unix:///run/g.sock"}
			tt.mutate(o)
			err := o.Validate()
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("Validate() error = %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("Validate() error = %v, want %q", err, tt.wantErr)
			}
		})
	}
}

func TestAPIOptionsDefaultsAndConfig(t *testing.T) {
	o := NewOptions()
	if o.API.Enabled || o.API.Auth.RequiredRole != "cost-reader" || o.Auth.RequiredRole != "cost-agent" {
		t.Fatalf("defaults = %+v", o.API)
	}
	if c := o.API.Auth.config(); !c.MultiTenant || c.RequiredRole != "cost-reader" {
		t.Fatalf("api config = %+v", c)
	}
	if o.Auth.config().MultiTenant {
		t.Fatal("agent config must not be multi-tenant")
	}
}

func TestAPIAuthFlagsAndEnv(t *testing.T) {
	out, err := execute(context.Background(), t, "serve", "--help")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"api-enabled", "api-auth-jwks-file", "api-auth-jwks-url", "api-auth-jwks-ca-file",
		"api-auth-jwks-refresh-interval", "api-auth-jwks-min-refresh-interval", "api-auth-issuer", "api-auth-audience",
		"api-auth-tenant-claim", "api-auth-role-claim", "api-auth-required-role", "api-auth-algorithms", "api-auth-clock-skew"} {
		if !strings.Contains(out, "--"+f) {
			t.Errorf("help lacks --%s", f)
		}
	}
	// The env variable sets the flag: the invalid algorithm shows in the validation error.
	t.Setenv("COST_COLLECTOR_API_AUTH_ALGORITHMS", "HS256")
	_, err = execute(context.Background(), t, "serve")
	if err == nil || !strings.Contains(err.Error(), "HS256") {
		t.Fatalf("error = %v, want the algorithm error from env", err)
	}
}

func TestAPIAuthTenantClaimEnv(t *testing.T) {
	t.Setenv("COST_COLLECTOR_API_AUTH_TENANT_CLAIM", "tenants")
	o := NewOptions()
	fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
	o.AddServeFlags(fs)
	if err := cliutil.BindEnv(fs, EnvPrefix); err != nil {
		t.Fatal(err)
	}
	if o.API.Auth.TenantClaim != "tenants" || o.Auth.TenantClaim != "tenant_id" {
		t.Fatalf("API claim = %q, agent claim = %q", o.API.Auth.TenantClaim, o.Auth.TenantClaim)
	}
}
