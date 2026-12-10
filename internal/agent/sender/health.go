package sender

import (
	"errors"
	"net/http"
	"sync"

	"github.com/go-logr/logr"
	"google.golang.org/grpc/status"
)

// Class is the class of one send result.
type Class int

// The classes of a send result.
const (
	// ClassOK means that the collector accepted the report.
	ClassOK Class = iota
	// ClassTokenRejected means that the collector rejected the agent token.
	ClassTokenRejected
	// ClassUnavailable means that the agent got no decision from the collector.
	ClassUnavailable
)

// String returns the log name of the class.
func (c Class) String() string {
	switch c {
	case ClassOK:
		return "ok"
	case ClassTokenRejected:
		return "token_rejected"
	default:
		return "collector_unavailable"
	}
}

// Classify returns the class of the send result err.
func Classify(err error) Class {
	switch {
	case err == nil:
		return ClassOK
	case errors.Is(err, ErrTokenRejected):
		return ClassTokenRejected
	default:
		return ClassUnavailable
	}
}

// Log messages of Health.
const (
	msgTokenRejected = "collector rejected the agent token; check that the key exists, is not revoked and is not expired"
	msgUnavailable   = "collector not reachable; the agent retries"
)

// Health counts the failed sends in a row and serves the collector readiness check.
type Health struct {
	threshold int
	log       logr.Logger

	mu       sync.Mutex
	failures int
	last     Class
}

// NewHealth returns a Health that fails its check after threshold failed sends in a row.
// A threshold below 1 counts as 1.
func NewHealth(threshold int, log logr.Logger) *Health {
	return &Health{threshold: max(threshold, 1), log: log, last: ClassOK}
}

// Record adds one send result. A nil err resets the failure counter. It logs each failure and each state change.
func (h *Health) Record(err error) {
	class := Classify(err)
	h.mu.Lock()
	defer h.mu.Unlock()
	if class == ClassOK {
		if h.failures >= h.threshold {
			h.log.Info("agent ready again")
		}
		h.failures, h.last = 0, ClassOK
		return
	}
	h.failures++
	h.last = class
	code, detail := errorCode(err)
	kv := []any{"reason", class.String(), "code", code, "detail", detail, "failures", h.failures, "threshold", h.threshold}
	if class == ClassTokenRejected {
		h.log.Error(err, msgTokenRejected, kv...)
	} else {
		h.log.Info(msgUnavailable, kv...)
	}
	if h.failures == h.threshold {
		h.log.Info("agent not ready", "reason", class.String())
	}
}

// Check returns an error that names the class of the last failure after threshold failed sends in a row.
// Its signature matches healthz.Checker.
func (h *Health) Check(_ *http.Request) error {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.failures < h.threshold {
		return nil
	}
	if h.last == ClassTokenRejected {
		return ErrTokenRejected
	}
	return ErrUnreachable
}

// errorCode returns the gRPC code and status message of err. For an error without a gRPC status,
// it returns the error text of the cause and an empty detail.
func errorCode(err error) (code, detail string) {
	var gs interface{ GRPCStatus() *status.Status }
	if errors.As(err, &gs) && gs.GRPCStatus() != nil {
		s := gs.GRPCStatus()
		return s.Code().String(), s.Message()
	}
	return cause(err).Error(), ""
}

// cause returns err without the ErrTokenRejected or ErrUnreachable wrap.
func cause(err error) error {
	if m, ok := err.(interface{ Unwrap() []error }); ok {
		errs := m.Unwrap()
		if len(errs) == 2 && (errs[0] == ErrTokenRejected || errs[0] == ErrUnreachable) { //nolint:errorlint // Compare the exact wrap.
			return errs[1]
		}
	}
	return err
}
