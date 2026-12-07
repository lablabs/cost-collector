package costs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/go-logr/logr"
)

type computeCall struct{ from, to, at time.Time }

type fakeStore struct {
	last, earliest   time.Time
	hasLast, hasEarl bool
	lateFrom, lateTo time.Time
	hasLate          bool
	sinceArg         time.Time
	calls            []computeCall
	firstComp        time.Time
	hasFirstComp     bool
	failOnCall       int // 1-based; 0 means never
	attempts         int
	err              error
}

func (f *fakeStore) ComputeNodeCost(_ context.Context, from, to, at time.Time) (int64, error) {
	if f.err != nil {
		return 0, f.err
	}
	f.attempts++
	if f.failOnCall != 0 && f.attempts == f.failOnCall {
		return 0, errors.New("compute failed")
	}
	f.calls = append(f.calls, computeCall{from, to, at})
	if !f.hasFirstComp || from.Before(f.firstComp) {
		f.firstComp, f.hasFirstComp = from, true
	}
	f.last, f.hasLast = at, true
	return 1, nil
}
func (f *fakeStore) LastComputedAt(context.Context) (time.Time, bool, error) {
	return f.last, f.hasLast, f.err
}
func (f *fakeStore) EarliestComputed(context.Context) (time.Time, bool, error) {
	return f.firstComp, f.hasFirstComp, f.err
}
func (f *fakeStore) EarliestUsage(context.Context) (time.Time, bool, error) {
	return f.earliest, f.hasEarl, f.err
}
func (f *fakeStore) WindowsReceivedSince(_ context.Context, since time.Time) (time.Time, time.Time, bool, error) {
	f.sinceArg = since
	return f.lateFrom, f.lateTo, f.hasLate, f.err
}

func ts(s string) time.Time {
	t, err := time.Parse("2006-01-02 15:04", s)
	if err != nil {
		panic(err)
	}
	return t
}

func runJob(t *testing.T, f *fakeStore, now string) error {
	t.Helper()
	j := NewNodeCostJob(JobConfig{RecomputePeriod: 2 * time.Hour}, f, func() time.Time { return ts(now) }, logr.Discard())
	return j.Run(context.Background())
}

func TestJobBackfill(t *testing.T) {
	f := &fakeStore{earliest: ts("2026-12-04 20:48"), hasEarl: true}
	if err := runJob(t, f, "2026-12-07 10:05"); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) < 3 {
		t.Fatalf("calls = %d, want at least 3", len(f.calls))
	}
	if first := f.calls[len(f.calls)-1]; !first.from.Equal(ts("2026-12-04 20:45")) {
		t.Fatalf("oldest from = %v", first.from)
	}
	for i, c := range f.calls {
		if c.to.Sub(c.from) > 24*time.Hour {
			t.Fatalf("call %d longer than 24h", i)
		}
		if i > 0 && !c.to.Equal(f.calls[i-1].from) {
			t.Fatalf("call %d: gap or overlap", i)
		}
		if !c.at.Equal(ts("2026-12-07 10:05")) {
			t.Fatalf("call %d computedAt = %v", i, c.at)
		}
	}
	if newest := f.calls[0]; !newest.to.Equal(ts("2026-12-07 10:15")) {
		t.Fatalf("newest to = %v", newest.to)
	}
}

func TestJobNoData(t *testing.T) {
	f := &fakeStore{}
	if err := runJob(t, f, "2026-12-07 10:05"); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 0 {
		t.Fatalf("calls = %v", f.calls)
	}
}

func TestJobRecent(t *testing.T) {
	f := &fakeStore{last: ts("2026-12-07 10:05"), hasLast: true, firstComp: ts("2026-12-01 00:00"), hasFirstComp: true, earliest: ts("2026-12-01 00:00"), hasEarl: true}
	if err := runJob(t, f, "2026-12-07 10:20"); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 1 {
		t.Fatalf("calls = %v", f.calls)
	}
	if c := f.calls[0]; !c.from.Equal(ts("2026-12-07 08:15")) || !c.to.Equal(ts("2026-12-07 10:30")) {
		t.Fatalf("call = %v", c)
	}
	if !f.sinceArg.Equal(ts("2026-12-07 10:00")) {
		t.Fatalf("since = %v, want last-5m", f.sinceArg)
	}
}

func TestJobLateReports(t *testing.T) {
	f := &fakeStore{
		last: ts("2026-12-07 10:05"), hasLast: true, firstComp: ts("2026-12-01 00:00"), hasFirstComp: true, earliest: ts("2026-12-01 00:00"), hasEarl: true,
		lateFrom: ts("2026-12-06 09:00"), lateTo: ts("2026-12-06 09:30"), hasLate: true,
	}
	if err := runJob(t, f, "2026-12-07 10:20"); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 2 {
		t.Fatalf("calls = %v", f.calls)
	}
	late := f.calls[0]
	if !late.from.Equal(ts("2026-12-06 09:00")) || !late.to.Equal(ts("2026-12-06 09:30")) {
		t.Fatalf("late call = %v", late)
	}
	if !late.at.Equal(f.calls[1].at) {
		t.Fatal("computedAt differs between calls")
	}
}

func TestJobErrorReturned(t *testing.T) {
	boom := errors.New("boom")
	f := &fakeStore{err: boom}
	if err := runJob(t, f, "2026-12-07 10:05"); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
}

func TestJobBackfillResumes(t *testing.T) {
	f := &fakeStore{
		last: ts("2026-12-07 10:05"), hasLast: true,
		earliest: ts("2026-12-04 20:48"), hasEarl: true,
		firstComp: ts("2026-12-06 00:00"), hasFirstComp: true,
	}
	if err := runJob(t, f, "2026-12-07 10:20"); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 3 {
		t.Fatalf("calls = %v, want 2 gap chunks and the recent range", f.calls)
	}
	if !f.calls[1].from.Equal(ts("2026-12-04 20:45")) || !f.calls[0].to.Equal(ts("2026-12-06 00:00")) || !f.calls[1].to.Equal(f.calls[0].from) {
		t.Fatalf("gap calls = %v", f.calls[:2])
	}
	if !f.calls[2].from.Equal(ts("2026-12-07 08:15")) {
		t.Fatalf("recent call = %v", f.calls[2])
	}
}

func TestJobLateBeforeRecent(t *testing.T) {
	f := &fakeStore{
		last: ts("2026-12-07 10:05"), hasLast: true, firstComp: ts("2026-12-01 00:00"), hasFirstComp: true,
		earliest: ts("2026-12-01 00:00"), hasEarl: true,
		lateFrom: ts("2026-12-06 09:00"), lateTo: ts("2026-12-06 09:30"), hasLate: true,
	}
	if err := runJob(t, f, "2026-12-07 10:20"); err != nil {
		t.Fatal(err)
	}
	if len(f.calls) != 2 || !f.calls[0].from.Equal(ts("2026-12-06 09:00")) || !f.calls[1].from.Equal(ts("2026-12-07 08:15")) {
		t.Fatalf("calls = %v, want late then recent", f.calls)
	}
}

func TestJobLateFailureKeepsMark(t *testing.T) {
	f := &fakeStore{
		last: ts("2026-12-07 10:05"), hasLast: true, firstComp: ts("2026-12-01 00:00"), hasFirstComp: true,
		earliest: ts("2026-12-01 00:00"), hasEarl: true,
		lateFrom: ts("2026-12-06 09:00"), lateTo: ts("2026-12-06 09:30"), hasLate: true,
		failOnCall: 1,
	}
	if err := runJob(t, f, "2026-12-07 10:20"); err == nil {
		t.Fatal("want error")
	}
	if len(f.calls) != 0 || f.attempts != 1 {
		t.Fatalf("calls = %v attempts = %d, recent range must not run", f.calls, f.attempts)
	}
}

func TestJobChunkError(t *testing.T) {
	f := &fakeStore{earliest: ts("2026-12-04 20:48"), hasEarl: true, failOnCall: 2}
	if err := runJob(t, f, "2026-12-07 10:05"); err == nil {
		t.Fatal("want error")
	}
	if len(f.calls) != 1 || f.attempts != 2 {
		t.Fatalf("calls = %v attempts = %d, want stop at the second chunk", f.calls, f.attempts)
	}
}

func TestJobBackfillResumesAfterChunkFailure(t *testing.T) {
	f := &fakeStore{earliest: ts("2026-12-04 20:48"), hasEarl: true, failOnCall: 2}
	if err := runJob(t, f, "2026-12-07 10:05"); err == nil {
		t.Fatal("run 1: want error")
	}
	if len(f.calls) != 1 || !f.calls[0].to.Equal(ts("2026-12-07 10:15")) {
		t.Fatalf("run 1 calls = %v, want only the newest chunk", f.calls)
	}
	written := f.calls[0].from
	f.calls, f.failOnCall = nil, 0

	if err := runJob(t, f, "2026-12-07 10:20"); err != nil {
		t.Fatal(err)
	}
	// The gap [earliest, written) in newest-first chunks, then the recent range.
	if len(f.calls) < 2 {
		t.Fatalf("run 2 calls = %v", f.calls)
	}
	if !f.calls[0].to.Equal(written) {
		t.Fatalf("gap ends at %v, want %v", f.calls[0].to, written)
	}
	gapLast := f.calls[len(f.calls)-2]
	if !gapLast.from.Equal(ts("2026-12-04 20:45")) {
		t.Fatalf("gap starts at %v", gapLast.from)
	}
	for i := 1; i < len(f.calls)-1; i++ {
		if !f.calls[i].to.Equal(f.calls[i-1].from) {
			t.Fatalf("gap or overlap at call %d: %v", i, f.calls)
		}
	}
}
