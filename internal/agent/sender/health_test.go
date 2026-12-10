package sender

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

func TestClassify(t *testing.T) {
	tests := []struct {
		err  error
		want Class
	}{
		{nil, ClassOK},
		{fmt.Errorf("%w: %w", ErrTokenRejected, errors.New("x")), ClassTokenRejected},
		{fmt.Errorf("%w: %w", ErrUnreachable, errors.New("x")), ClassUnavailable},
		{errors.New("other"), ClassUnavailable},
	}
	for _, tc := range tests {
		if got := Classify(tc.err); got != tc.want {
			t.Errorf("Classify(%v) = %v, want %v", tc.err, got, tc.want)
		}
	}
}

func tokenErr() error {
	return fmt.Errorf("%w: %w", ErrTokenRejected, status.Error(codes.Unauthenticated, "token expired"))
}

func unreachableErr() error {
	return fmt.Errorf("%w: %w", ErrUnreachable, status.Error(codes.Unavailable, "authorizer unavailable"))
}

func TestHealthThreshold(t *testing.T) {
	h := NewHealth(3, logr.Discard())
	if err := h.Check(nil); err != nil {
		t.Fatalf("Check at start = %v, want nil", err)
	}
	h.Record(tokenErr())
	h.Record(tokenErr())
	if err := h.Check(nil); err != nil {
		t.Fatalf("Check after 2 failures = %v, want nil", err)
	}
	h.Record(tokenErr())
	if err := h.Check(nil); err == nil || err.Error() != "collector rejected the token" {
		t.Fatalf("Check after 3 failures = %v, want collector rejected the token", err)
	}
	h.Record(nil)
	if err := h.Check(nil); err != nil {
		t.Fatalf("Check after ok = %v, want nil", err)
	}
}

func TestHealthLastClassWins(t *testing.T) {
	h := NewHealth(3, logr.Discard())
	h.Record(tokenErr())
	h.Record(tokenErr())
	h.Record(unreachableErr())
	if err := h.Check(nil); err == nil || err.Error() != "collector not reachable" {
		t.Fatalf("Check = %v, want collector not reachable", err)
	}
}

func TestHealthLogs(t *testing.T) {
	logs := &logSink{}
	h := NewHealth(2, logs.logger())
	h.Record(tokenErr())
	h.Record(tokenErr())
	h.Record(unreachableErr())
	h.Record(nil)
	h.Record(nil)

	lines := logs.lines
	if len(lines) != 5 {
		t.Fatalf("got %d log lines, want 5:\n%s", len(lines), logs.text())
	}
	tokenMsg := `"msg"="collector rejected the agent token; check that the key exists, is not revoked and is not expired"`
	for i, want := range []string{
		tokenMsg + ` "error"=`,
		tokenMsg + ` "error"=`,
		`"msg"="agent not ready" "reason"="token_rejected"`,
		`"msg"="collector not reachable; the agent retries"`,
		`"msg"="agent ready again"`,
	} {
		if !strings.Contains(lines[i], want) {
			t.Errorf("line %d = %s, want %s", i, lines[i], want)
		}
	}
	for i, want := range []string{
		`"reason"="token_rejected" "code"="Unauthenticated" "detail"="token expired" "failures"=1 "threshold"=2`,
		`"reason"="token_rejected" "code"="Unauthenticated" "detail"="token expired" "failures"=2 "threshold"=2`,
	} {
		if !strings.Contains(lines[i], want) {
			t.Errorf("line %d = %s, want %s", i, lines[i], want)
		}
	}
	unavailable := `"reason"="collector_unavailable" "code"="Unavailable" "detail"="authorizer unavailable" "failures"=3 "threshold"=2`
	if !strings.Contains(lines[3], unavailable) || strings.Contains(lines[3], `"error"=`) {
		t.Errorf("line 3 = %s, want an info line with %s", lines[3], unavailable)
	}
	if strings.Count(logs.text(), `"agent not ready"`) != 1 || strings.Count(logs.text(), `"agent ready again"`) != 1 {
		t.Errorf("state lines not logged once:\n%s", logs.text())
	}
}

func TestHealthLogsNATSCode(t *testing.T) {
	logs := &logSink{}
	h := NewHealth(5, logs.logger())
	h.Record(fmt.Errorf("%w: %w", ErrUnreachable, errors.New("not connected to NATS (RECONNECTING): nats: no servers")))
	want := `"code"="not connected to NATS (RECONNECTING): nats: no servers" "detail"=""`
	if !strings.Contains(logs.text(), want) {
		t.Errorf("log = %s, want %s", logs.text(), want)
	}
}
