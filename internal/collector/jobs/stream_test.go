package jobs

import (
	"context"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
)

func TestEnsureStreamConfig(t *testing.T) {
	_, js := startJetStream(t)
	ctx := context.Background()
	s, err := EnsureStream(ctx, js, 1)
	if err != nil {
		t.Fatal(err)
	}
	cfg := s.CachedInfo().Config
	if cfg.Name != StreamName || len(cfg.Subjects) != 1 || cfg.Subjects[0] != "cost.jobs.>" {
		t.Errorf("name/subjects: %+v", cfg)
	}
	if cfg.Storage != jetstream.FileStorage || cfg.Replicas != 1 || cfg.Retention != jetstream.LimitsPolicy ||
		cfg.MaxMsgsPerSubject != 1 || cfg.Discard != jetstream.DiscardOld || !cfg.AllowMsgSchedules || !cfg.AllowRollup {
		t.Errorf("config: %+v", cfg)
	}
	if _, err := EnsureStream(ctx, js, 1); err != nil {
		t.Errorf("second call: %v", err)
	}
}

func TestScheduleFiresTrigger(t *testing.T) {
	_, js := startJetStream(t)
	ctx := context.Background()
	s, err := EnsureStream(ctx, js, 1)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := EnsureSchedule(ctx, js, s, "t", "@every 1s"); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(3 * time.Second)
	for {
		m, err := s.GetLastMsgForSubject(ctx, RunSubject("t"))
		if err == nil {
			if m.Header.Get("Nats-Schedule") != "" {
				t.Errorf("trigger carries Nats-Schedule header")
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("no trigger within 3s: %v", err)
		}
		time.Sleep(100 * time.Millisecond)
	}
}

func TestEnsureScheduleSameCronNoPublish(t *testing.T) {
	_, js := startJetStream(t)
	ctx := context.Background()
	s, err := EnsureStream(ctx, js, 1)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := EnsureSchedule(ctx, js, s, "j", "0 5 * * * *")
	if err != nil || !pub {
		t.Fatalf("first: %v %v", pub, err)
	}
	m1, err := s.GetLastMsgForSubject(ctx, ScheduleSubject("j"))
	if err != nil {
		t.Fatal(err)
	}
	pub, err = EnsureSchedule(ctx, js, s, "j", "0 5 * * * *")
	if err != nil || pub {
		t.Fatalf("second: %v %v", pub, err)
	}
	m2, err := s.GetLastMsgForSubject(ctx, ScheduleSubject("j"))
	if err != nil {
		t.Fatal(err)
	}
	if m1.Sequence != m2.Sequence {
		t.Errorf("sequence changed %d -> %d", m1.Sequence, m2.Sequence)
	}
}

func TestEnsureScheduleNewCronReplaces(t *testing.T) {
	_, js := startJetStream(t)
	ctx := context.Background()
	s, err := EnsureStream(ctx, js, 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []string{"0 5 * * * *", "0 6 * * * *"} {
		pub, err := EnsureSchedule(ctx, js, s, "j", c)
		if err != nil || !pub {
			t.Fatalf("%s: %v %v", c, pub, err)
		}
	}
	m, err := s.GetLastMsgForSubject(ctx, ScheduleSubject("j"))
	if err != nil {
		t.Fatal(err)
	}
	if got := m.Header.Get("Nats-Schedule"); got != "0 6 * * * *" {
		t.Errorf("schedule header %q", got)
	}
	info, err := s.Info(ctx, jetstream.WithSubjectFilter(ScheduleSubject("j")))
	if err != nil {
		t.Fatal(err)
	}
	if n := info.State.Subjects[ScheduleSubject("j")]; n != 1 {
		t.Errorf("messages on schedule subject = %d", n)
	}
}
