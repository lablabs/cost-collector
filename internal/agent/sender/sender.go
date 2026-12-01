// Package sender sends agent data to the collector.
package sender

import (
	"context"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
)

// Sender sends messages to the collector.
type Sender interface {
	// Send sends one message. It returns an error if the send fails.
	Send(ctx context.Context, m *costv1.ExampleMessage) error
	// Close ends the open stream and releases the connection.
	Close() error
}
