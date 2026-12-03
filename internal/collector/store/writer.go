package store

import (
	"context"
	"time"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/identity"
)

// Batch is one report chunk with the verified identity and the receive data.
type Batch struct {
	Identity   identity.Identity
	ReportID   string
	Transport  string
	ReceivedAt time.Time
	Report     *costv1.ReportRequest
}

// Writer stores one report chunk.
type Writer interface {
	Write(ctx context.Context, b Batch) error
}

// Nop is a Writer that stores nothing.
type Nop struct{}

// Write ignores the batch and returns nil.
func (Nop) Write(context.Context, Batch) error { return nil }
