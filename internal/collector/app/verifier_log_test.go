package app

import (
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
)

// captureLog returns a logger that writes each log line to the returned buffer.
func captureLog() (logr.Logger, *syncBuffer) {
	var buf syncBuffer
	return funcr.New(func(prefix, args string) { _, _ = buf.Write([]byte(prefix + " " + args + "\n")) }, funcr.Options{}), &buf
}

func TestVerifierRejectionLogNamesConsumer(t *testing.T) {
	tests := []struct {
		name    string
		opts    func() AuthOptions
		want    string
		notWant string
	}{
		{"analytics api", func() AuthOptions { return NewOptions().AnalyticsAPI.Auth }, "auth-analytics-api", ""},
		{"data api", func() AuthOptions { return NewOptions().DataAPI.Auth }, "auth-data-api", ""},
		{"ingest", func() AuthOptions { return NewOptions().IngestAuth }, "token rejected", "-api"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := tc.opts()
			a.JWKSFile = writeJWKS(t)
			log, buf := captureLog()
			v, _, err := newVerifierFrom(t.Context(), log, a)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := v.Verify(t.Context(), "garbage"); err == nil {
				t.Fatal("garbage token accepted")
			}
			out := buf.String()
			if !strings.Contains(out, "token rejected") || !strings.Contains(out, tc.want) {
				t.Fatalf("log = %q, want token rejected and %q", out, tc.want)
			}
			if tc.notWant != "" && strings.Contains(out, tc.notWant) {
				t.Fatalf("log = %q, must not contain %q", out, tc.notWant)
			}
		})
	}
}

func TestFirstLoadFailureMessage(t *testing.T) {
	tests := []struct {
		name string
		opts func() AuthOptions
		want string
	}{
		{"analytics api", func() AuthOptions { return NewOptions().AnalyticsAPI.Auth }, "the API answers 503 until a load works"},
		{"data api", func() AuthOptions { return NewOptions().DataAPI.Auth }, "the API answers 503 until a load works"},
		{"ingest", func() AuthOptions { return NewOptions().IngestAuth }, "/readyz stays unready until a load works"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			a := tc.opts()
			a.JWKSURL = "https://127.0.0.1:1/jwks.json"
			log, buf := captureLog()
			_, ready, err := newVerifierFrom(t.Context(), log, a)
			if err != nil {
				t.Fatal(err)
			}
			if ready() {
				t.Fatal("ready with an unreachable key server")
			}
			if !strings.Contains(buf.String(), "first load of the JWK set failed; "+tc.want) {
				t.Fatalf("log = %q, want %q", buf.String(), tc.want)
			}
		})
	}
}
