package sender

import (
	"errors"
	"fmt"
	"testing"

	"google.golang.org/protobuf/proto"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/report"
)

// mustChunk encodes r into a Chunk.
func mustChunk(t *testing.T, r *costv1.ReportRequest) Chunk {
	t.Helper()
	c, err := NewChunk(r)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestNewChunk(t *testing.T) {
	r := rep(3)
	r.ChunkIndex, r.ChunkCount = 1, 2
	c := mustChunk(t, r)
	got := &costv1.ReportRequest{}
	if err := proto.Unmarshal(c.Data, got); err != nil {
		t.Fatal(err)
	}
	if !proto.Equal(got, r) {
		t.Errorf("decoded = %v, want %v", got, r)
	}
	if !c.WindowStart.Equal(r.GetWindowStart().AsTime()) || c.Index != 1 || c.Count != 2 {
		t.Errorf("chunk = %+v", c)
	}
	if got, want := c.ID("c1"), report.ID("c1", r); got != want {
		t.Errorf("ID = %s, want %s", got, want)
	}
}

func TestIsPermanent(t *testing.T) {
	base := errors.New("bad")
	if IsPermanent(base) || IsPermanent(nil) {
		t.Error("plain error or nil is permanent")
	}
	err := fmt.Errorf("send: %w", permanent(base))
	if !IsPermanent(err) || !errors.Is(err, base) {
		t.Errorf("wrapped permanent error: IsPermanent = %v, Is(base) = %v", IsPermanent(err), errors.Is(err, base))
	}
	if permanent(nil) != nil {
		t.Error("permanent(nil) is not nil")
	}
}
