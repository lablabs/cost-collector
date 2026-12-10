// Package sender sends agent data to the collector.
package sender

import (
	"context"
	"errors"
	"fmt"
	"time"

	"google.golang.org/protobuf/proto"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/report"
)

// Sender sends one report chunk to the collector and returns after the ack.
type Sender interface {
	// Send sends one chunk. It returns an error if the collector does not ack it.
	// A permanent error (see IsPermanent) means that a resend of the same chunk fails again.
	Send(ctx context.Context, c Chunk) error
	// Close releases the connection.
	Close() error
}

// Chunk is one encoded report chunk with the header fields that the report ID and the logs need.
type Chunk struct {
	// Data is the ReportRequest in the protobuf wire format.
	Data []byte
	// WindowStart is window_start of the chunk.
	WindowStart time.Time
	// ComputedAt is computed_at of the chunk.
	ComputedAt time.Time
	// Index is chunk_index and Count is chunk_count.
	Index, Count uint32
}

// NewChunk encodes r into a Chunk.
func NewChunk(r *costv1.ReportRequest) (Chunk, error) {
	data, err := proto.Marshal(r)
	if err != nil {
		return Chunk{}, fmt.Errorf("encode report chunk: %w", err)
	}
	return Chunk{
		Data:        data,
		WindowStart: r.GetWindowStart().AsTime(),
		ComputedAt:  r.GetComputedAt().AsTime(),
		Index:       r.GetChunkIndex(),
		Count:       r.GetChunkCount(),
	}, nil
}

// ID returns the report ID of the chunk for the cluster clusterID.
func (c Chunk) ID(clusterID string) string {
	return report.ChunkID(clusterID, c.WindowStart, c.ComputedAt, c.Index)
}

// ErrPermanent marks a send error that a retry cannot fix. The Reporter drops the chunk.
var ErrPermanent = errors.New("permanent send error")

// permanent wraps err with ErrPermanent. It returns nil for a nil err.
func permanent(err error) error {
	if err == nil {
		return nil
	}
	return fmt.Errorf("%w: %w", ErrPermanent, err)
}

// IsPermanent reports whether err is a permanent send error.
func IsPermanent(err error) bool {
	return errors.Is(err, ErrPermanent)
}

// ErrTokenRejected marks a send error where the collector rejected the agent token.
var ErrTokenRejected = errors.New("collector rejected the token")

// ErrUnreachable marks a send error where the agent got no decision from the collector.
var ErrUnreachable = errors.New("collector not reachable")
