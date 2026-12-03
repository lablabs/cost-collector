package identity

import (
	"bytes"
	"context"
	"encoding/base64"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
)

func rawToken(payload string) string {
	return "e30." + base64.RawURLEncoding.EncodeToString([]byte(payload)) + "."
}

func TestDevTokenRoundTrip(t *testing.T) {
	tok, err := NewDevToken("acme", time.Unix(2000000000, 0))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(tok, ".") != 2 || !strings.HasSuffix(tok, ".") {
		t.Fatalf("bad token shape: %q", tok)
	}
	got, err := TenantFromToken(tok)
	if err != nil || got != "acme" {
		t.Fatalf("tenant = %q, %v", got, err)
	}
	exp, ok := ExpiryFromToken(tok)
	if !ok || exp.Unix() != 2000000000 {
		t.Fatalf("exp = %v, %v", exp, ok)
	}
	p, err := NewDevVerifier(logr.Discard()).Verify(context.Background(), tok)
	if err != nil || p.TenantID != "acme" {
		t.Fatalf("verify = %+v, %v", p, err)
	}
}

func TestDevTokenNoExpiry(t *testing.T) {
	tok, err := NewDevToken("acme", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := ExpiryFromToken(tok); ok {
		t.Fatal("zero expiry must be omitted")
	}
	if _, ok := ExpiryFromToken("garbage"); ok {
		t.Fatal("malformed token has no expiry")
	}
}

func TestNewDevTokenRejectsInvalidTenant(t *testing.T) {
	if _, err := NewDevToken("a.b", time.Time{}); err == nil {
		t.Fatal("want error")
	}
}

func TestTenantFromTokenRejects(t *testing.T) {
	for _, tok := range []string{
		"", "not-a-jwt", "a.b", "a.!!!.c", "a.b.c.d",
		rawToken("{}"), rawToken(`{"tenant_id":"a.b"}`), rawToken(`{"tenant_id":42}`),
		rawToken("not json"),
	} {
		if _, err := TenantFromToken(tok); err == nil {
			t.Errorf("%q: want error", tok)
		}
		if _, err := NewDevVerifier(logr.Discard()).Verify(context.Background(), tok); err == nil {
			t.Errorf("%q: verify want error", tok)
		}
	}
}

func TestDevVerifierLogsWarning(t *testing.T) {
	var lines []string
	log := funcr.New(func(prefix, args string) { lines = append(lines, args) }, funcr.Options{})
	v := NewDevVerifier(log)
	if len(lines) != 1 || !strings.Contains(lines[0], DevWarning) {
		t.Fatalf("construction lines: %q", lines)
	}
	tok, _ := NewDevToken("acme", time.Time{})
	if _, err := v.Verify(context.Background(), tok); err != nil {
		t.Fatal(err)
	}
	if len(lines) != 2 || !strings.Contains(lines[1], DevWarning) || !strings.Contains(lines[1], `"tenantID"="acme"`) {
		t.Fatalf("verify lines: %q", lines)
	}
}

func TestDevVerifierStartWarningPassesWarnLevel(t *testing.T) {
	for _, lvl := range []slog.Level{slog.LevelWarn, slog.LevelError} {
		var buf bytes.Buffer
		log := logr.FromSlogHandler(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: lvl}))
		NewDevVerifier(log)
		if !strings.Contains(buf.String(), DevWarning) {
			t.Errorf("level %v: start-up warning is filtered out: %q", lvl, buf.String())
		}
	}
}

func TestDevVerifierChecksExpiry(t *testing.T) {
	now := time.Unix(1_800_000_000, 0)
	v := NewDevVerifier(logr.Discard()).(*devVerifier)
	v.now = func() time.Time { return now }

	past, _ := NewDevToken("acme", now.Add(-time.Second))
	if _, err := v.Verify(context.Background(), past); err == nil || !strings.Contains(err.Error(), "expired") {
		t.Errorf("expired token: err = %v, want an error that contains expired", err)
	}
	future, _ := NewDevToken("acme", now.Add(time.Hour))
	if p, err := v.Verify(context.Background(), future); err != nil || p.TenantID != "acme" || p.ExpiresAt.IsZero() {
		t.Errorf("future exp: %+v, %v", p, err)
	}
	noExp, _ := NewDevToken("acme", time.Time{})
	if p, err := v.Verify(context.Background(), noExp); err != nil || p.TenantID != "acme" || !p.ExpiresAt.IsZero() {
		t.Errorf("no exp: %+v, %v", p, err)
	}
	for _, p := range []string{`{"tenant_id":"acme","exp":"soon"}`, `{"tenant_id":"acme","exp":1e300}`} {
		if _, err := v.Verify(context.Background(), rawToken(p)); err == nil {
			t.Errorf("%s: want an error for a malformed exp", p)
		}
	}
}

func TestExpiryFromTokenRejectsOutOfRange(t *testing.T) {
	for _, p := range []string{
		`{"tenant_id":"acme","exp":1e300}`,
		`{"tenant_id":"acme","exp":-1e300}`,
		`{"tenant_id":"acme","exp":9223372036854775807}`,
		`{"tenant_id":"acme","exp":"soon"}`,
	} {
		if exp, ok := ExpiryFromToken(rawToken(p)); ok {
			t.Errorf("%s: ExpiryFromToken = %v, true; want false", p, exp)
		}
	}
	if exp, ok := ExpiryFromToken(rawToken(`{"tenant_id":"acme","exp":1800000000.5}`)); !ok || exp.Unix() != 1800000000 {
		t.Errorf("fractional exp = %v, %v", exp, ok)
	}
}
