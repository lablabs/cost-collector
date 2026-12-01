package sender

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
)

type fakeSender struct {
	mu     sync.Mutex
	msgs   []*costv1.ExampleMessage
	closed bool
}

func (f *fakeSender) Send(_ context.Context, m *costv1.ExampleMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.msgs = append(f.msgs, m)
	return nil
}

func (f *fakeSender) Close() error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.closed = true
	return nil
}

func TestExampleRunnable(t *testing.T) {
	f := &fakeSender{}
	r := NewExampleRunnable(f, 10*time.Millisecond, logr.Discard())
	if !r.NeedLeaderElection() {
		t.Fatal("NeedLeaderElection = false")
	}
	run, ok := r.(interface{ Start(context.Context) error })
	if !ok {
		t.Fatal("runnable has no Start")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 80*time.Millisecond)
	defer cancel()
	if err := run.Start(ctx); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.msgs) < 2 {
		t.Fatalf("got %d sends, want at least 2", len(f.msgs))
	}
	seen := map[string]bool{}
	for _, m := range f.msgs {
		if m.Text != "hello from cost-agent" {
			t.Errorf("text = %q", m.Text)
		}
		if m.Id == "" || seen[m.Id] {
			t.Errorf("id %q empty or repeated", m.Id)
		}
		seen[m.Id] = true
	}
	if !f.closed {
		t.Error("sender not closed")
	}
}
