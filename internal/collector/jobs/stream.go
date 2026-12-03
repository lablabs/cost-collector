package jobs

import (
	"context"
	"errors"
	"fmt"

	"github.com/nats-io/nats.go/jetstream"
)

const (
	// StreamName is the JetStream stream that holds job schedules and triggers.
	StreamName = "COST_JOBS"
	// ConsumerName is the durable consumer that the runners share.
	ConsumerName = "jobs"

	subjectPrefix = "cost.jobs."
)

// ScheduleSubject returns the subject that holds the schedule message of a job.
func ScheduleSubject(job string) string { return subjectPrefix + "schedule." + job }

// RunSubject returns the subject on which NATS publishes the trigger of a job.
func RunSubject(job string) string { return subjectPrefix + "run." + job }

// EnsureStream creates or updates the job stream with the given replica count.
func EnsureStream(ctx context.Context, js jetstream.JetStream, replicas int) (jetstream.Stream, error) {
	s, err := js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:              StreamName,
		Subjects:          []string{subjectPrefix + ">"},
		Storage:           jetstream.FileStorage,
		Replicas:          replicas,
		Retention:         jetstream.LimitsPolicy,
		MaxMsgsPerSubject: 1,
		Discard:           jetstream.DiscardOld,
		AllowMsgSchedules: true,
		AllowRollup:       true,
	})
	if err != nil {
		return nil, fmt.Errorf("ensure stream %s: %w", StreamName, err)
	}
	return s, nil
}

// EnsureSchedule publishes the schedule message of a job unless the stream already holds the same one and reports whether it published.
func EnsureSchedule(ctx context.Context, js jetstream.JetStream, s jetstream.Stream, job, cron string) (bool, error) {
	target := RunSubject(job)
	m, err := s.GetLastMsgForSubject(ctx, ScheduleSubject(job))
	switch {
	case err == nil:
		if m.Header.Get(jetstream.ScheduleHeader) == cron && m.Header.Get(jetstream.ScheduleTargetHeader) == target {
			return false, nil
		}
	case !errors.Is(err, jetstream.ErrMsgNotFound):
		return false, fmt.Errorf("read schedule of job %s: %w", job, err)
	}
	if _, err := js.Publish(ctx, ScheduleSubject(job), nil,
		jetstream.WithScheduleCron(cron), jetstream.WithScheduleTarget(target)); err != nil {
		return false, fmt.Errorf("publish schedule of job %s: %w", job, err)
	}
	return true, nil
}
