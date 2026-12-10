package app

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/spf13/pflag"

	authzv1 "github.com/lablabs/cost-collector/gen/go/cost/authz/v1"
	"github.com/lablabs/cost-collector/internal/cliutil"
	"github.com/lablabs/cost-collector/internal/identity"
)

func TestAuthModeFlagAndEnv(t *testing.T) {
	t.Setenv("COST_COLLECTOR_AUTH_INGEST_MODE", "custom")
	o := NewOptions()
	if o.IngestAuth.Mode != "jwt" || o.AnalyticsAPI.Auth.Mode != "jwt" || o.DataAPI.Auth.Mode != "jwt" {
		t.Fatalf("default modes: ingest %q, analytics %q, data %q", o.IngestAuth.Mode, o.AnalyticsAPI.Auth.Mode, o.DataAPI.Auth.Mode)
	}
	fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
	o.AddServeFlags(fs)
	if err := fs.Parse([]string{"--auth-analytics-api-mode=custom", "--auth-data-api-mode=custom"}); err != nil {
		t.Fatal(err)
	}
	if err := cliutil.BindEnv(fs, EnvPrefix); err != nil {
		t.Fatal(err)
	}
	if o.IngestAuth.Mode != "custom" || o.AnalyticsAPI.Auth.Mode != "custom" || o.DataAPI.Auth.Mode != "custom" {
		t.Fatalf("modes: ingest %q, analytics %q, data %q", o.IngestAuth.Mode, o.AnalyticsAPI.Auth.Mode, o.DataAPI.Auth.Mode)
	}
}

func TestAuthorizerFlagsAndEnv(t *testing.T) {
	t.Setenv("COST_COLLECTOR_AUTHORIZER_ADDRESS", "dns:///authz:50051")
	o := NewOptions()
	a := o.Authorizer
	if a.Timeout != 2*time.Second || a.MaxCacheTTL != 5*time.Minute || a.Address != "" || a.Insecure {
		t.Fatalf("authorizer defaults = %+v", a)
	}
	fs := pflag.NewFlagSet("t", pflag.ContinueOnError)
	o.AddServeFlags(fs)
	if err := fs.Parse([]string{"--authorizer-token-file=/t", "--authorizer-ca-file=/ca", "--authorizer-insecure",
		"--authorizer-timeout=3s", "--authorizer-max-cache-ttl=1m"}); err != nil {
		t.Fatal(err)
	}
	if err := cliutil.BindEnv(fs, EnvPrefix); err != nil {
		t.Fatal(err)
	}
	want := AuthorizerOptions{Address: "dns:///authz:50051", TokenFile: "/t", CAFile: "/ca", Insecure: true,
		Timeout: 3 * time.Second, MaxCacheTTL: time.Minute}
	if o.Authorizer != want {
		t.Fatalf("authorizer = %+v, want %+v", o.Authorizer, want)
	}
}

func TestAuthorizerValidate(t *testing.T) {
	// natsOn turns on the agent verifier through the NATS callout.
	natsOn := func(o *Options) {
		o.NATS = NATSOptions{IngestEnabled: true, ServerName: "n", IssuerSeedFile: "/s", StreamReplicas: 1}
	}
	// custom puts the ingest verifier in mode custom with a full authorizer setting.
	custom := func(o *Options) {
		natsOn(o)
		o.IngestAuth.Mode = "custom"
		o.Authorizer.Address, o.Authorizer.TokenFile, o.Authorizer.Insecure = "dns:///a:50051", "/t", true
	}
	tests := []struct {
		name    string
		mutate  func(o *Options)
		wantErr string
	}{
		{"bad mode", func(o *Options) { natsOn(o); o.IngestAuth.JWKSFile = "/k"; o.IngestAuth.Mode = "foo" },
			"--auth-ingest-mode must be jwt or custom"},
		{"bad api mode", func(o *Options) { o.DataAPI.Auth.Mode = "foo" }, "--auth-data-api-mode must be jwt or custom"},
		{"custom without address", func(o *Options) { custom(o); o.Authorizer.Address = "" }, "--authorizer-address is required"},
		{"custom without token file", func(o *Options) { custom(o); o.Authorizer.TokenFile = "" }, "--authorizer-token-file is required"},
		{"custom with jwks file", func(o *Options) { custom(o); o.IngestAuth.JWKSFile = "/k" },
			"--auth-ingest-jwks-file applies only to mode jwt"},
		{"custom with jwks url", func(o *Options) { custom(o); o.IngestAuth.JWKSURL = "https://p/j" },
			"--auth-ingest-jwks-url applies only to mode jwt"},
		{"custom with jwks ca file", func(o *Options) { custom(o); o.IngestAuth.JWKSCAFile = "/ca" },
			"--auth-ingest-jwks-ca-file applies only to mode jwt"},
		{"custom with issuer", func(o *Options) { custom(o); o.IngestAuth.Issuer = "https://i" },
			"--auth-ingest-issuer applies only to mode jwt"},
		{"custom with audience", func(o *Options) { custom(o); o.IngestAuth.Audience = "a" },
			"--auth-ingest-audience applies only to mode jwt"},
		{"custom with required role", func(o *Options) { custom(o); o.IngestAuth.RequiredRole = "r" },
			"--auth-ingest-required-role applies only to mode jwt"},
		{"custom with tenant claim", func(o *Options) { custom(o); o.IngestAuth.TenantClaim = "tenants" },
			"--auth-ingest-tenant-claim applies only to mode jwt"},
		{"custom with role claim", func(o *Options) { custom(o); o.IngestAuth.RoleClaim = "roles" },
			"--auth-ingest-role-claim applies only to mode jwt"},
		{"custom with refresh interval", func(o *Options) { custom(o); o.IngestAuth.JWKSRefreshInterval = time.Hour },
			"--auth-ingest-jwks-refresh-interval applies only to mode jwt"},
		{"custom with min refresh interval", func(o *Options) { custom(o); o.IngestAuth.JWKSMinRefreshInterval = 2 * time.Minute },
			"--auth-ingest-jwks-min-refresh-interval applies only to mode jwt"},
		{"custom with algorithms", func(o *Options) { custom(o); o.IngestAuth.Algorithms = []string{"RS256"} },
			"--auth-ingest-algorithms applies only to mode jwt"},
		{"api custom with required role", func(o *Options) {
			o.AnalyticsAPI.Enabled, o.AnalyticsAPI.Auth.Mode, o.AnalyticsAPI.Auth.RequiredRole = true, "custom", "x"
			o.Authorizer.Address, o.Authorizer.TokenFile = "dns:///a:50051", "/t"
		}, "--auth-analytics-api-required-role applies only to mode jwt"},
		{"authorizer address, all jwt", func(o *Options) {
			natsOn(o)
			o.IngestAuth.JWKSFile = "/k"
			o.Authorizer.Address = "dns:///a:50051"
		}, "--authorizer-* flags need a verifier in mode custom"},
		{"authorizer timeout, all jwt", func(o *Options) { o.Authorizer.Timeout = time.Second },
			"--authorizer-* flags need a verifier in mode custom"},
		{"custom on a disabled api", func(o *Options) {
			o.DataAPI.Auth.Mode = "custom"
			o.Authorizer.Address = "dns:///a:50051"
		}, "--authorizer-* flags need a verifier in mode custom"},
		{"custom on a disabled api, no authorizer", func(o *Options) { o.DataAPI.Auth.Mode = "custom" }, ""},
		{"custom ingest without a consumer", func(o *Options) { o.IngestAuth.Mode = "custom" }, ""},
		{"insecure and ca file", func(o *Options) { custom(o); o.Authorizer.CAFile = "/ca" },
			"--authorizer-insecure and --authorizer-ca-file exclude each other"},
		{"zero timeout", func(o *Options) { custom(o); o.Authorizer.Timeout = 0 }, "--authorizer-timeout must be greater than 0"},
		{"negative cache ttl", func(o *Options) { custom(o); o.Authorizer.MaxCacheTTL = -time.Second },
			"--authorizer-max-cache-ttl must not be negative"},
		{"zero cache ttl", func(o *Options) { custom(o); o.Authorizer.MaxCacheTTL = 0 }, ""},
		{"valid ingest custom", custom, ""},
		{"valid all custom", func(o *Options) {
			custom(o)
			o.AnalyticsAPI.Enabled, o.AnalyticsAPI.Auth.Mode = true, "custom"
			o.DataAPI.Enabled, o.DataAPI.Auth.Mode = true, "custom"
		}, ""},
		{"valid api custom with tls", func(o *Options) {
			o.DataAPI.Enabled, o.DataAPI.Auth.Mode = true, "custom"
			o.Authorizer.Address, o.Authorizer.TokenFile, o.Authorizer.CAFile = "dns:///a:50051", "/t", "/ca"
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

func TestNewIngestVerifiersCustomBindsTransport(t *testing.T) {
	addr, fake := startRecordingAuthorizer(t)
	secretFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(secretFile, []byte(wiringSecret), 0o600); err != nil {
		t.Fatal(err)
	}
	o := NewOptions()
	o.NATS = NATSOptions{IngestEnabled: true, ServerName: "n", IssuerSeedFile: "/s", StreamReplicas: 1}
	o.IngestAuth.Mode = authModeCustom
	o.Authorizer.Address, o.Authorizer.TokenFile, o.Authorizer.Insecure, o.Authorizer.MaxCacheTTL = addr, secretFile, true, 0
	if err := o.Validate(); err != nil {
		t.Fatal(err)
	}
	c, err := newAuthorizer(logr.Discard(), o)
	if err != nil || c == nil {
		t.Fatalf("newAuthorizer() = %v, %v; want a client", c, err)
	}
	defer func() { _ = c.Close() }()
	gv, nv, ready, err := newIngestVerifiers(t.Context(), logr.Discard(), o, c)
	if err != nil || gv == nil || nv == nil || ready == nil || !ready() {
		t.Fatalf("newIngestVerifiers() = %v, %v, %v, %v; want two verifiers and ready", gv, nv, ready != nil, err)
	}
	if gv == nv {
		t.Fatal("the gRPC and the NATS verifier are the same value")
	}
	for _, tt := range []struct {
		name string
		v    identity.Verifier
		want authzv1.Transport
	}{
		{"grpc", gv, authzv1.Transport_TRANSPORT_GRPC},
		{"nats", nv, authzv1.Transport_TRANSPORT_NATS},
	} {
		p, err := tt.v.Verify(t.Context(), "good")
		if err != nil || p.TenantID != "t1" {
			t.Fatalf("%s: Verify() = %+v, %v; want tenant t1", tt.name, p, err)
		}
		req := fake.last()
		if req.GetTransport() != tt.want || req.GetApi() != authzv1.Api_API_INGEST {
			t.Fatalf("%s: request api %s, transport %s; want API_INGEST, %s", tt.name, req.GetApi(), req.GetTransport(), tt.want)
		}
	}
}
