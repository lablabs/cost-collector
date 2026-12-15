// Package chart tests the Helm chart: it renders charts/cost-collector with helm template
// and checks the output and the render errors.
package chart

import (
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

// jwks is a values flag that sets the ingest JWK set from the test fixture.
var jwks = []string{"--set-file", "collector.ingest.auth.jwks.value=testdata/jwks.json"}

// jwksFor returns a values flag that sets the JWK set of the verifier at path from the test fixture.
func jwksFor(path string) []string {
	return []string{"--set-file", path + ".jwks.value=testdata/jwks.json"}
}

// Value sets of the modes and of the shared settings.
var (
	grpc  = []string{"--set", "mode=remote-grpc", "--set", "agent.enabled=false"}
	nats  = []string{"--set", "mode=remote-nats", "--set", "agent.enabled=false", "--set", "collector.nats.issuerSeed.value=SEED"}
	agrpc = []string{"--set", "mode=remote-grpc", "--set", "collector.enabled=false", "--set", "agent.transport.collectorEndpoint=dns:///c:443", "--set", "agent.token.value=x"}
	anats = []string{"--set", "mode=remote-nats", "--set", "collector.enabled=false", "--set", "agent.transport.natsUrl=nats://c:4222", "--set", "agent.token.value=x"}
	// chgrpc is remote-grpc with an ingest JWK set and a ClickHouse URL.
	chgrpc = join(grpc, jwks, set("collector.clickhouse.url=clickhouse://ch:9000"))
	// es turns on the ClickHouse users from AWS Secrets Manager.
	es = set("collector.clickhouse.externalSecret.enabled=true", "collector.externalSecrets.region=eu-west-1")
	// az is an external authorizer with a shared secret from a Secret.
	az = set("collector.authorizer.address=dns:///authz.example.svc:50051", "collector.authorizer.tokenSecret.name=authz-secret")
	// azes is a custom ingest verifier with the authorizer shared secret from AWS Secrets Manager.
	azes = set("collector.ingest.auth.mode=custom", "collector.authorizer.address=dns:///authz.example.svc:50051", "collector.authorizer.insecure=true",
		"collector.authorizer.tokenSecret.externalSecret.enabled=true", "collector.externalSecrets.region=eu-west-1")
	// natsES is remote-nats with the issuer seed from AWS Secrets Manager.
	natsES = join(set("mode=remote-nats", "agent.enabled=false", "collector.nats.issuerSeed.externalSecret.enabled=true",
		"collector.externalSecrets.region=eu-west-1"), jwks)
	// esmRole sets the IAM role annotation of the External Secrets ServiceAccount.
	esmRole = set(`collector.externalSecrets.serviceAccount.annotations.eks\.amazonaws\.com/role-arn=arn:aws:iam::1:role/esm`)
)

// set returns one --set flag for each value.
func set(values ...string) []string {
	out := make([]string, 0, 2*len(values))
	for _, v := range values {
		out = append(out, "--set", v)
	}
	return out
}

// join concatenates flag lists.
func join(lists ...[]string) []string {
	return slices.Concat(lists...)
}

// helm runs helm template on the chart with args and returns the output and the error.
func helm(t *testing.T, args ...string) (string, error) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil {
		t.Fatal("helm is not in PATH: run the tests with `mise run test`")
	}
	_, file, _, _ := runtime.Caller(0)
	chart := filepath.Join(filepath.Dir(file), "..", "..", "charts", "cost-collector")
	cmd := exec.Command("helm", append([]string{"template", "t", chart}, args...)...)
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// render runs helm template and fails the test on a render error.
func render(t *testing.T, args ...string) string {
	t.Helper()
	out, err := helm(t, args...)
	if err != nil {
		t.Fatalf("render failed: %v\n%s", err, out)
	}
	return out
}

func TestRejects(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		args    []string
		wantErr string
	}{
		{"remote-grpc without a JWK set source", grpc, "collector.ingest.auth.jwks"},
		{"remote-nats without a JWK set source", nats, "collector.ingest.auth.jwks"},
		{"two JWK set sources", join(grpc, jwks, set("collector.ingest.auth.jwks.url=https://idp.example.com/jwks.json")), "collector.ingest.auth.jwks"},
		{"caSecret without url", join(grpc, jwks, set("collector.ingest.auth.jwks.caSecret=ca")), "collector.ingest.auth.jwks.caSecret"},
		{"http url", join(grpc, set("collector.ingest.auth.jwks.url=http://idp.example.com/jwks.json")), "collector.ingest.auth.jwks.url"},

		{"local-grpc with the analytics API and no JWK set source", set("collector.analyticsApi.enabled=true"), "collector.analyticsApi.auth.jwks"},
		{
			"invalid apiBasePath",
			join(set("collector.analyticsApi.enabled=true", "collector.http.apiBasePath=api/v1"), jwksFor("collector.analyticsApi.auth")),
			"collector.http.apiBasePath",
		},
		{"local-grpc with the data API and no JWK set source", set("collector.dataApi.enabled=true"), "collector.dataApi.auth.jwks"},
		{
			"analytics API with two JWK set sources",
			join(set("collector.analyticsApi.enabled=true"), jwksFor("collector.analyticsApi.auth"), set("collector.analyticsApi.auth.jwks.url=https://idp.example.com/jwks.json")),
			"collector.analyticsApi.auth.jwks",
		},
		{
			"data API caSecret without url",
			join(set("collector.dataApi.enabled=true"), jwksFor("collector.dataApi.auth"), set("collector.dataApi.auth.jwks.caSecret=ca")),
			"collector.dataApi.auth.jwks.caSecret",
		},
		{
			"analytics API http url",
			set("collector.analyticsApi.enabled=true", "collector.analyticsApi.auth.jwks.url=http://idp.example.com/jwks.json"),
			"collector.analyticsApi.auth.jwks.url",
		},
		{
			"agent and analytics API accept the same tokens",
			join(grpc, jwks, set("collector.analyticsApi.enabled=true"), jwksFor("collector.analyticsApi.auth"), set("collector.analyticsApi.auth.requiredRole=cost-agent")),
			"collector.ingest.auth and collector.analyticsApi.auth accept the same tokens",
		},
		{
			"analytics and data API accept the same tokens",
			join(set("collector.analyticsApi.enabled=true"), jwksFor("collector.analyticsApi.auth"),
				set("collector.dataApi.enabled=true"), jwksFor("collector.dataApi.auth"), set("collector.dataApi.auth.requiredRole=cost-reader")),
			"collector.analyticsApi.auth and collector.dataApi.auth accept the same tokens",
		},

		{"remote-grpc agent without tenantId", join(agrpc, set("agent.clusterName=prod")), "mode remote-grpc with agent.enabled=true needs agent.tenantId."},
		{"remote-grpc agent without clusterName", join(agrpc, set("agent.tenantId=t1")), "mode remote-grpc with agent.enabled=true needs agent.clusterName."},
		{"remote-nats agent without tenantId", join(anats, set("agent.clusterName=prod")), "mode remote-nats with agent.enabled=true needs agent.tenantId."},
		{"remote-nats agent without clusterName", join(anats, set("agent.tenantId=t1")), "mode remote-nats with agent.enabled=true needs agent.clusterName."},

		{
			"externalSecret without url",
			join(grpc, jwks, es, set("collector.clickhouse.externalSecret.secret=s")),
			"collector.clickhouse.externalSecret needs collector.clickhouse.url",
		},
		{"externalSecret without secret", join(chgrpc, es), "collector.clickhouse.externalSecret.secret"},
		{
			"externalSecret without region",
			join(chgrpc, set("collector.clickhouse.externalSecret.enabled=true", "collector.clickhouse.externalSecret.secret=s")),
			"collector.externalSecrets.region",
		},
		{"authorizer externalSecret without secret", join(grpc, azes), "collector.authorizer.tokenSecret.externalSecret.secret"},
		{
			"authorizer externalSecret without region",
			join(grpc, azes, set("collector.authorizer.tokenSecret.externalSecret.secret=authz/shared", "collector.externalSecrets.region=")),
			"collector.externalSecrets.region",
		},

		{"issuerSeed externalSecret without secret", natsES, "collector.nats.issuerSeed.externalSecret.secret"},
		{"issuerSeed with an unknown format", join(nats, jwks, set("collector.nats.issuerSeed.format=pem")), "collector.nats.issuerSeed.format"},
		{
			"issuerSeed externalSecret without region",
			join(natsES, set("collector.nats.issuerSeed.externalSecret.secret=nats/seed", "collector.externalSecrets.region=")),
			"collector.externalSecrets.region",
		},

		{"custom ingest without authorizer.address", join(grpc, set("collector.ingest.auth.mode=custom")), "collector.authorizer.address"},
		{
			"custom ingest without authorizer.tokenSecret.name",
			join(grpc, set("collector.ingest.auth.mode=custom", "collector.authorizer.address=dns:///authz.example.svc:50051")),
			"collector.authorizer.tokenSecret.name or collector.authorizer.tokenSecret.externalSecret",
		},
		{"unknown ingest auth mode", join(grpc, set("collector.ingest.auth.mode=foo")), "collector.ingest.auth.mode"},
		{
			"unknown analytics API auth mode",
			set("collector.analyticsApi.enabled=true", "collector.analyticsApi.auth.mode=foo"),
			"collector.analyticsApi.auth.mode",
		},
		{
			"authorizer insecure with caSecret",
			join(grpc, az, set("collector.ingest.auth.mode=custom", "collector.authorizer.insecure=true", "collector.authorizer.caSecret=ca")),
			"collector.authorizer.insecure",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, err := helm(t, tc.args...)
			if err == nil {
				t.Fatalf("render works, want an error with %q", tc.wantErr)
			}
			if !strings.Contains(out, tc.wantErr) {
				t.Fatalf("error has no %q:\n%s", tc.wantErr, out)
			}
		})
	}
}

func TestRenders(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		args   []string
		has    []string
		hasNot []string
	}{
		{
			name: "apiBasePath default with an API on",
			args: join(set("collector.analyticsApi.enabled=true"), jwksFor("collector.analyticsApi.auth")),
			has:  []string{"--http-api-base-path=/api/v1"},
		},
		{
			name: "apiBasePath set",
			args: join(set("collector.analyticsApi.enabled=true", "collector.http.apiBasePath=/cost-collector/v1"), jwksFor("collector.analyticsApi.auth")),
			has:  []string{"--http-api-base-path=/cost-collector/v1"},
		},
		{
			name: "apiDocsEnabled default",
			args: join(set("collector.analyticsApi.enabled=true"), jwksFor("collector.analyticsApi.auth")),
			has:  []string{"--http-api-docs-enabled=true"},
		},
		{
			name: "apiDocsEnabled false",
			args: join(set("collector.analyticsApi.enabled=true", "collector.http.apiDocsEnabled=false"), jwksFor("collector.analyticsApi.auth")),
			has:  []string{"--http-api-docs-enabled=false"},
		},
		{
			name:   "apiBasePath not passed with both APIs off",
			args:   join(grpc, jwks),
			hasNot: []string{"--http-api-base-path", "--http-api-docs-enabled"},
		},
		{
			name: "remote-grpc with jwks.value",
			args: join(grpc, jwks),
			has: []string{
				"--cost-schedule=0 5,20,35,50 * * * *",
				"--auth-ingest-jwks-file=/var/run/cost-collector/jwks/jwks.json",
				"name: t-cost-collector-collector-jwks",
				"checksum/jwks:",
				"mountPath: /var/run/cost-collector/jwks",
			},
			hasNot: []string{
				"--auth-ingest-jwks-url", "--auth-ingest-tenant-claim", "--auth-ingest-role-claim", "--auth-ingest-required-role",
				"--auth-ingest-algorithms", "--auth-ingest-jwks-refresh-interval", "--auth-ingest-issuer", "--auth-ingest-audience",
			},
		},
		{
			name: "local-grpc cost flags",
			args: set("collector.cost.schedule=@every 20m", "collector.cost.recomputePeriod=3h"),
			has:  []string{"--cost-schedule=@every 20m", "--cost-recompute-period=3h"},
		},
		{
			name: "remote-nats with jwks.value",
			args: join(nats, jwks),
			has: []string{
				"--cost-schedule=0 5,20,35,50 * * * *", "--cost-recompute-period=2h", "kind: StatefulSet",
				"--auth-ingest-jwks-file=/var/run/cost-collector/jwks/jwks.json", "checksum/jwks:",
			},
		},
		{
			name:   "remote-grpc with jwks.existingSecret and a custom key",
			args:   join(grpc, set("collector.ingest.auth.jwks.existingSecret=idp-jwks", "collector.ingest.auth.jwks.key=keys.json")),
			has:    []string{"--auth-ingest-jwks-file=/var/run/cost-collector/jwks/keys.json", "secretName: idp-jwks"},
			hasNot: []string{"kind: ConfigMap"},
		},
		{
			name:   "remote-grpc with jwks.existingConfigMap",
			args:   join(grpc, set("collector.ingest.auth.jwks.existingConfigMap=idp-jwks")),
			has:    []string{"--auth-ingest-jwks-file=/var/run/cost-collector/jwks/jwks.json", "name: idp-jwks"},
			hasNot: []string{"kind: ConfigMap"},
		},
		{
			name: "remote-grpc with jwks.url and caSecret",
			args: join(grpc, set("collector.ingest.auth.jwks.url=https://idp.example.com/jwks.json", "collector.ingest.auth.jwks.caSecret=idp-ca")),
			has: []string{
				"--auth-ingest-jwks-url=https://idp.example.com/jwks.json",
				"--auth-ingest-jwks-ca-file=/var/run/cost-collector/jwks-ca/ca.crt",
				"secretName: idp-ca",
			},
			hasNot: []string{"--auth-ingest-jwks-file"},
		},
		{
			name: "remote-grpc with changed auth values",
			args: join(grpc, jwks, set(
				"collector.ingest.auth.jwks.refreshInterval=5m", "collector.ingest.auth.jwks.minRefreshInterval=2m",
				"collector.ingest.auth.issuer=https://issuer.example.com", "collector.ingest.auth.audience=cost",
				"collector.ingest.auth.tenantClaim=org", "collector.ingest.auth.roleClaim=roles", "collector.ingest.auth.requiredRole=agent",
				"collector.ingest.auth.algorithms={ES256}", "collector.ingest.auth.clockSkew=30s",
			)),
			has: []string{
				"--auth-ingest-jwks-refresh-interval=5m", "--auth-ingest-jwks-min-refresh-interval=2m",
				"--auth-ingest-issuer=https://issuer.example.com", "--auth-ingest-audience=cost",
				"--auth-ingest-tenant-claim=org", "--auth-ingest-role-claim=roles", "--auth-ingest-required-role=agent",
				"--auth-ingest-algorithms=ES256", "--auth-ingest-clock-skew=30s",
			},
		},
		{
			name: "issuer with a double quote",
			args: join(grpc, jwks, set(`collector.ingest.auth.issuer=a"b`)),
			has:  []string{`- "--auth-ingest-issuer=a\"b"`},
		},
		{
			name:   "local-grpc",
			args:   jwks,
			hasNot: []string{"--auth-", "kind: ConfigMap", "--tenant-id"},
		},
		{
			name: "agent and analytics API: same role, other JWK set",
			args: join(grpc, jwks, set("collector.analyticsApi.enabled=true", "collector.analyticsApi.auth.jwks.existingSecret=api-jwks",
				"collector.analyticsApi.auth.requiredRole=cost-agent")),
			has: []string{"--auth-analytics-api-required-role=cost-agent"},
		},
		{
			name: "local-grpc: agent verifier off, same role as the agent",
			args: join(set("collector.analyticsApi.enabled=true"), jwksFor("collector.analyticsApi.auth"), set("collector.analyticsApi.auth.requiredRole=cost-agent")),
			has:  []string{"--auth-analytics-api-required-role=cost-agent"},
		},
		{
			name: "local-grpc with both APIs and jwks.value",
			args: join(set("collector.analyticsApi.enabled=true"), jwksFor("collector.analyticsApi.auth"), set("collector.dataApi.enabled=true"), jwksFor("collector.dataApi.auth")),
			has: []string{
				"--analytics-api-enabled=true", "--data-api-enabled=true",
				"--auth-analytics-api-jwks-file=/var/run/cost-collector/analytics-api-jwks/jwks.json",
				"--auth-data-api-jwks-file=/var/run/cost-collector/data-api-jwks/jwks.json",
				"name: t-cost-collector-collector-analytics-api-jwks", "name: t-cost-collector-collector-data-api-jwks",
				"checksum/analytics-api-jwks:", "checksum/data-api-jwks:",
				"mountPath: /var/run/cost-collector/analytics-api-jwks", "mountPath: /var/run/cost-collector/data-api-jwks",
			},
			hasNot: []string{
				"--auth-ingest-jwks", "--auth-analytics-api-required-role", "--auth-data-api-required-role",
				"--auth-analytics-api-tenant-claim", "checksum/jwks:", "--api-enabled",
			},
		},
		{
			name:   "local-grpc with only the data API",
			args:   join(set("collector.dataApi.enabled=true"), jwksFor("collector.dataApi.auth")),
			has:    []string{"--data-api-enabled=true"},
			hasNot: []string{"--analytics-api-enabled", "analytics-api-jwks"},
		},
		{
			name: "remote-nats with the analytics API and jwks.url and caSecret",
			args: join(nats, jwks, set("collector.analyticsApi.enabled=true", "collector.analyticsApi.auth.jwks.url=https://idp.example.com/jwks.json",
				"collector.analyticsApi.auth.jwks.caSecret=idp-ca")),
			has: []string{
				"--auth-ingest-jwks-file=/var/run/cost-collector/jwks/jwks.json",
				"--auth-analytics-api-jwks-url=https://idp.example.com/jwks.json",
				"--auth-analytics-api-jwks-ca-file=/var/run/cost-collector/analytics-api-jwks-ca/ca.crt",
				"mountPath: /var/run/cost-collector/analytics-api-jwks-ca",
			},
			hasNot: []string{"--auth-analytics-api-jwks-file"},
		},
		{
			name: "remote-grpc with changed data API auth values",
			args: join(grpc, jwks, set(
				"collector.dataApi.enabled=true", "collector.dataApi.auth.jwks.existingSecret=api-jwks",
				"collector.dataApi.auth.jwks.refreshInterval=5m", "collector.dataApi.auth.jwks.minRefreshInterval=2m",
				"collector.dataApi.auth.issuer=https://issuer.example.com", "collector.dataApi.auth.audience=cost-ui",
				"collector.dataApi.auth.tenantClaim=org", "collector.dataApi.auth.roleClaim=roles", "collector.dataApi.auth.requiredRole=user",
				"collector.dataApi.auth.algorithms={ES256}", "collector.dataApi.auth.clockSkew=30s",
			)),
			has: []string{
				"secretName: api-jwks",
				"--auth-data-api-jwks-refresh-interval=5m", "--auth-data-api-jwks-min-refresh-interval=2m",
				"--auth-data-api-issuer=https://issuer.example.com", "--auth-data-api-audience=cost-ui",
				"--auth-data-api-tenant-claim=org", "--auth-data-api-role-claim=roles", "--auth-data-api-required-role=user",
				"--auth-data-api-algorithms=ES256", "--auth-data-api-clock-skew=30s",
			},
			hasNot: []string{"--auth-ingest-required-role"},
		},

		{
			name:   "remote-grpc agent with tenantId and clusterName",
			args:   join(agrpc, set("agent.tenantId=t1", "agent.clusterName=prod")),
			has:    []string{"--tenant-id=t1", "--cluster-name=prod"},
			hasNot: []string{"--token-tenant-claim"},
		},
		{
			name:   "remote-nats agent with tenantId and clusterName",
			args:   join(anats, set("agent.tenantId=t1", "agent.clusterName=prod")),
			has:    []string{"--tenant-id=t1", "--cluster-name=prod"},
			hasNot: []string{"--ready-failure-threshold"},
		},
		{
			name: "remote-nats agent with readyFailureThreshold",
			args: join(anats, set("agent.tenantId=t1", "agent.clusterName=prod", "agent.readyFailureThreshold=3")),
			has:  []string{"--ready-failure-threshold=3"},
		},

		{
			name: "externalSecret with serve and migrate secrets",
			args: join(chgrpc, es, esmRole, set("collector.serviceAccount.name=cost-collector",
				"collector.clickhouse.externalSecret.secret=ch/serve", "collector.clickhouse.externalSecret.migrateSecret=ch/migrate")),
			has: []string{
				"kind: SecretStore", "name: cost-collector-esm", "eks.amazonaws.com/role-arn: arn:aws:iam::1:role/esm",
				`region: "eu-west-1"`, `key: "ch/serve"`, `key: "ch/migrate"`, `refreshInterval: "1h"`,
				"secretName: t-cost-collector-collector-clickhouse", "secretName: t-cost-collector-collector-clickhouse-migrate",
				"--clickhouse-password-file=/etc/cost-collector/clickhouse/password",
				"--clickhouse-password-file=/etc/cost-collector/clickhouse-migrate/password",
			},
		},
		{
			name: "externalSecret with the serve secret only: migrate uses the serve user",
			args: join(chgrpc, es, set("collector.clickhouse.externalSecret.secret=s", "collector.externalSecrets.refreshInterval=10m")),
			has: []string{
				"name: t-cost-collector-collector-esm", "secretName: t-cost-collector-collector-clickhouse",
				"name: t-cost-collector-collector-aws-secrets", `refreshInterval: "10m"`,
			},
			hasNot: []string{"t-cost-collector-collector-clickhouse-migrate"},
		},
		{
			name:   "externalSecret writes into existingSecret",
			args:   join(chgrpc, es, set("collector.clickhouse.externalSecret.secret=s", "collector.clickhouse.existingSecret=mine")),
			has:    []string{"secretName: mine", "  name: mine"},
			hasNot: []string{"secretName: t-cost-collector-collector-clickhouse"},
		},
		{
			name:   "no externalSecret",
			args:   join(chgrpc, set("collector.clickhouse.existingSecret=mine")),
			hasNot: []string{"kind: SecretStore", "kind: ExternalSecret", "-esm"},
		},
		{
			name: "authorizer externalSecret only: one SecretStore without ClickHouse",
			args: join(grpc, azes, esmRole, set("collector.authorizer.tokenSecret.externalSecret.secret=authz/shared",
				"collector.externalSecrets.serviceAccount.name=cost-collector-esm")),
			has: []string{
				"kind: SecretStore", "name: cost-collector-esm", "eks.amazonaws.com/role-arn: arn:aws:iam::1:role/esm",
				"name: t-cost-collector-collector-aws-secrets", "kind: ExternalSecret", "name: t-cost-collector-collector-authorizer",
				`key: "authz/shared"`, "secretKey: token", "secretName: t-cost-collector-collector-authorizer",
				"--authorizer-token-file=/var/run/cost-collector/authorizer/token",
			},
			hasNot: []string{"property:", "clickhouse"},
		},
		{
			name: "authorizer externalSecret writes into tokenSecret.name and key",
			args: join(grpc, azes, set("collector.authorizer.tokenSecret.externalSecret.secret=authz/shared",
				"collector.authorizer.tokenSecret.name=authz-secret", "collector.authorizer.tokenSecret.key=secret")),
			has: []string{
				"  name: authz-secret", "secretName: authz-secret", "secretKey: secret",
				"--authorizer-token-file=/var/run/cost-collector/authorizer/secret",
			},
		},
		{
			name: "authorizer externalSecret without a custom verifier",
			args: join(grpc, jwks, set("collector.authorizer.tokenSecret.externalSecret.enabled=true",
				"collector.authorizer.tokenSecret.externalSecret.secret=authz/shared")),
			hasNot: []string{"kind: SecretStore", "kind: ExternalSecret"},
		},

		{
			name: "issuerSeed externalSecret: ExternalSecret in place of the seed Secret",
			args: join(natsES, esmRole, set("collector.nats.issuerSeed.externalSecret.secret=nats/seed")),
			has: []string{
				"kind: SecretStore", "name: t-cost-collector-collector-aws-secrets", "kind: ExternalSecret",
				"name: t-cost-collector-collector-issuer", `key: "nats/seed"`, "secretKey: seed",
				"secretName: t-cost-collector-collector-issuer",
				"--nats-callout-issuer-seed-file=/var/run/cost-collector/issuer/seed",
			},
			hasNot: []string{"kind: Secret\n"},
		},
		{
			name: "issuerSeed externalSecret writes into existingSecret and key",
			args: join(natsES, set("collector.nats.issuerSeed.externalSecret.secret=nats/seed",
				"collector.nats.issuerSeed.existingSecret=my-seed", "collector.nats.issuerSeed.key=k")),
			has: []string{"  name: my-seed", "secretName: my-seed", "secretKey: k", "- key: k"},
		},
		{
			name: "issuerSeed format defaults to nkey",
			args: join(nats, jwks),
			has:  []string{"--nats-callout-issuer-seed-format=nkey"},
		},
		{
			name: "issuerSeed format secret",
			args: join(natsES, set("collector.nats.issuerSeed.externalSecret.secret=nats/seed", "collector.nats.issuerSeed.format=secret")),
			has:  []string{"--nats-callout-issuer-seed-format=secret"},
		},
		{
			name:   "issuerSeed externalSecret off in local-grpc",
			args:   set("collector.nats.issuerSeed.externalSecret.enabled=true", "collector.nats.issuerSeed.externalSecret.secret=nats/seed"),
			hasNot: []string{"kind: SecretStore", "kind: ExternalSecret"},
		},

		{
			name: "extraObjects as map and as string",
			args: join(grpc, jwks, []string{"-f", "testdata/extra-objects-values.yaml"}),
			has:  []string{"t-extra", "name: t-raw"},
		},
		{
			name:   "no extraObjects",
			args:   join(grpc, jwks),
			hasNot: []string{"t-extra"},
		},

		{
			name: "remote-grpc custom ingest, no JWK set",
			args: join(grpc, az, set("collector.ingest.auth.mode=custom", "collector.authorizer.insecure=true")),
			has: []string{
				"--auth-ingest-mode=custom", "--authorizer-address=dns:///authz.example.svc:50051",
				"--authorizer-token-file=/var/run/cost-collector/authorizer/token", "--authorizer-insecure",
				"/var/run/cost-collector/authorizer/", "secretName: authz-secret",
			},
			hasNot: []string{
				"--auth-ingest-jwks", "--auth-ingest-required-role", "--authorizer-timeout",
				"--authorizer-max-cache-ttl", "--authorizer-ca-file", "kind: ConfigMap",
			},
		},
		{
			name: "remote-nats custom ingest with CA and changed timeouts",
			args: join(nats, az, set("collector.ingest.auth.mode=custom", "collector.authorizer.caSecret=authz-ca",
				"collector.authorizer.timeout=3s", "collector.authorizer.maxCacheTtl=1m", "collector.authorizer.tokenSecret.key=secret")),
			has: []string{
				"--auth-ingest-mode=custom", "--authorizer-token-file=/var/run/cost-collector/authorizer/secret",
				"--authorizer-ca-file=/var/run/cost-collector/authorizer-ca/ca.crt", "--authorizer-timeout=3s",
				"--authorizer-max-cache-ttl=1m", "secretName: authz-ca",
			},
			hasNot: []string{"--authorizer-insecure"},
		},
		{
			name:   "local-grpc custom analytics API, no JWK set",
			args:   join(az, set("collector.authorizer.insecure=true", "collector.analyticsApi.enabled=true", "collector.analyticsApi.auth.mode=custom")),
			has:    []string{"--auth-analytics-api-mode=custom", "--authorizer-address=", "/var/run/cost-collector/authorizer/"},
			hasNot: []string{"--auth-analytics-api-jwks", "--auth-ingest"},
		},
		{
			name:   "remote-grpc jwt ingest and custom data API",
			args:   join(grpc, az, jwks, set("collector.dataApi.enabled=true", "collector.dataApi.auth.mode=custom")),
			has:    []string{"--auth-data-api-mode=custom", "--auth-ingest-jwks-file="},
			hasNot: []string{"--auth-data-api-jwks", "--auth-ingest-mode"},
		},
		{
			name:   "all jwt",
			args:   join(grpc, jwks),
			hasNot: []string{"--authorizer-", "-mode=custom", "authorizer"},
		},
		{
			name:   "authorizer values without a custom verifier",
			args:   join(grpc, az, jwks),
			hasNot: []string{"--authorizer-", "authz-secret"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out := render(t, tc.args...)
			for _, s := range tc.has {
				if !strings.Contains(out, s) {
					t.Errorf("output has no %q", s)
				}
			}
			for _, s := range tc.hasNot {
				if strings.Contains(out, s) {
					t.Errorf("output has %q", s)
				}
			}
		})
	}
}

// object is the part of a rendered object that the tests read.
type object struct {
	Kind     string `json:"kind"`
	Metadata struct {
		Name      string `json:"name"`
		Namespace string `json:"namespace"`
	} `json:"metadata"`
}

// objects splits a helm template output into its objects.
func objects(t *testing.T, out string) []object {
	t.Helper()
	var objs []object
	for _, doc := range strings.Split(out, "\n---") {
		var o object
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			t.Fatalf("parse object: %v\n%s", err, doc)
		}
		if o.Kind != "" {
			objs = append(objs, o)
		}
	}
	return objs
}

// count returns the number of objects of kind.
func count(objs []object, kind string) int {
	n := 0
	for _, o := range objs {
		if o.Kind == kind {
			n++
		}
	}
	return n
}

func TestSharedSecretStore(t *testing.T) {
	t.Parallel()
	out := render(t, join(chgrpc, azes, set("collector.authorizer.tokenSecret.externalSecret.secret=authz/shared",
		"collector.clickhouse.externalSecret.enabled=true", "collector.clickhouse.externalSecret.secret=ch/serve"))...)
	objs := objects(t, out)
	if n := count(objs, "SecretStore"); n != 1 {
		t.Errorf("want 1 SecretStore, got %d", n)
	}
	if n := count(objs, "ExternalSecret"); n != 2 {
		t.Errorf("want 2 ExternalSecrets, got %d", n)
	}
}

// TestNamespace checks that every namespaced object has metadata.namespace.
// A `helm template -n` render then goes to the correct namespace also with `kubectl apply`.
func TestNamespace(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		args []string
	}{
		{"local-grpc", set("collector.clickhouse.url=clickhouse://ch:9000")},
		{"remote-grpc agent", set("mode=remote-grpc", "collector.enabled=false", "agent.transport.collectorEndpoint=dns:///c:9090",
			"agent.token.value=tok", "agent.tenantId=t1", "agent.clusterName=prod")},
		{"remote-grpc collector, all extras", join(chgrpc, set(
			"collector.replicaCount=3", "collector.nats.issuerSeed.value=SEED", "collector.networkPolicy.enabled=true",
			"collector.grpc.ingress.enabled=true", "collector.grpc.ingress.hosts={g.example.com}",
			"collector.grpc.grpcRoute.enabled=true", "collector.grpc.grpcRoute.parentRefs[0].name=gw",
			"collector.http.ingress.enabled=true", "collector.http.ingress.hosts={h.example.com}",
			"collector.clickhouse.externalSecret.enabled=true", "collector.externalSecrets.region=eu-west-1",
			"collector.clickhouse.externalSecret.secret=a", "collector.clickhouse.externalSecret.migrateSecret=b",
			"collector.analyticsApi.enabled=true", "collector.dataApi.enabled=true",
		), jwksFor("collector.analyticsApi.auth"), jwksFor("collector.dataApi.auth"))},
		{"remote-nats collector", join(nats, jwks, set("collector.nats.websocket.ingress.enabled=true",
			"collector.nats.websocket.ingress.hosts={n.example.com}"))},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out := render(t, append([]string{"-n", "ns-check"}, tc.args...)...)
			for _, o := range objects(t, out) {
				if !strings.HasPrefix(o.Kind, "Cluster") && o.Metadata.Namespace != "ns-check" {
					t.Errorf("%s/%s has namespace %q, want ns-check", o.Kind, o.Metadata.Name, o.Metadata.Namespace)
				}
			}
		})
	}
}
