package sender

import (
	"context"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/protobuf/types/known/timestamppb"
	"k8s.io/apimachinery/pkg/util/uuid"
	"sigs.k8s.io/controller-runtime/pkg/manager"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
)

// exampleText is the text of each example message.
const exampleText = "hello from cost-agent"

// Runnable is a manager.Runnable that also tells the manager to run it on the leader only.
type Runnable interface {
	manager.Runnable
	manager.LeaderElectionRunnable
}

// exampleRunnable sends one example message on each tick.
type exampleRunnable struct {
	s        Sender
	interval time.Duration
	log      logr.Logger
}

// NewExampleRunnable returns a runnable that sends an example message each interval.
// It runs only on the leader.
func NewExampleRunnable(s Sender, interval time.Duration, log logr.Logger) Runnable {
	return &exampleRunnable{s: s, interval: interval, log: log}
}

// NeedLeaderElection returns true: only the leader sends.
func (r *exampleRunnable) NeedLeaderElection() bool { return true }

// Start sends a message on each tick until ctx is done. It logs send errors and continues.
func (r *exampleRunnable) Start(ctx context.Context) error {
	defer func() {
		if err := r.s.Close(); err != nil {
			r.log.Error(err, "close sender")
		}
	}()
	t := time.NewTicker(r.interval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return nil
		case <-t.C:
			m := &costv1.ExampleMessage{
				Id:     string(uuid.NewUUID()),
				SentAt: timestamppb.Now(),
				Text:   exampleText,
			}
			if err := r.s.Send(ctx, m); err != nil {
				r.log.Error(err, "send example message", "id", m.Id)
			}
		}
	}
}
