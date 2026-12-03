package natsserver

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/go-logr/logr"
	"github.com/nats-io/nats.go/jetstream"
	"google.golang.org/protobuf/proto"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/collector/store"
	"github.com/lablabs/cost-collector/internal/identity"
	"github.com/lablabs/cost-collector/internal/report"
)

const (
	// StreamName is the name of the ingest stream.
	StreamName = "COST_INGEST"
	// ConsumerName is the durable name of the collector consumer.
	ConsumerName = "collector"
	// HeaderClusterName is the message header with the cluster name.
	HeaderClusterName = "Cost-Cluster-Name"

	// streamSubjects is the subject filter of the ingest stream.
	streamSubjects = "cost.agent.v1.>"
	// consumerFilter is the subject filter of the collector consumer. It covers the whole stream,
	// so the consumer acknowledges or terminates every stored message.
	consumerFilter = streamSubjects
	// duplicateWindow is the time in which the stream drops a message with a known Nats-Msg-Id.
	duplicateWindow = 2 * time.Minute
	// streamRetention removes a message from the stream when the consumer acknowledges or terminates it.
	streamRetention = jetstream.WorkQueuePolicy
	// streamMaxAge is the longest time that the stream keeps a message the consumer has not handled.
	streamMaxAge = 72 * time.Hour
	// streamMaxBytes is the largest size of the stream on disk.
	streamMaxBytes = 512 << 20
	// streamDiscard removes the oldest messages when the stream reaches a limit.
	streamDiscard = jetstream.DiscardOld
	// StreamRetryInterval is the time between two attempts of WaitForStream and EnsureConsumer.
	StreamRetryInterval = 2 * time.Second
)

// nakDelay is the time before JetStream delivers a message again after a store failure. Tests change it.
var nakDelay = 10 * time.Second

// ErrStreamRetention is returned when the existing ingest stream has another retention policy.
// JetStream cannot change the retention to or from work queue, so retries do not help.
var ErrStreamRetention = errors.New("ingest stream has the wrong retention policy")

// EnsureStream creates the ingest stream or updates its config, and returns the stream.
func EnsureStream(ctx context.Context, js jetstream.JetStream, replicas int) (jetstream.Stream, error) {
	s, err := js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:       StreamName,
		Subjects:   []string{streamSubjects},
		Storage:    jetstream.FileStorage,
		Replicas:   replicas,
		Duplicates: duplicateWindow,
		Retention:  streamRetention,
		MaxAge:     streamMaxAge,
		MaxBytes:   streamMaxBytes,
		Discard:    streamDiscard,
		// Tenants share the stream, so no client may remove or replace messages.
		DenyDelete:        true,
		DenyPurge:         true,
		AllowRollup:       false,
		AllowMsgTTL:       false,
		AllowMsgSchedules: false,
	})
	if err != nil {
		if old, ierr := js.Stream(ctx, StreamName); ierr == nil && old.CachedInfo().Config.Retention != streamRetention {
			return nil, fmt.Errorf("%w: stream %s has retention %s, want %s, and JetStream cannot change it: "+
				"delete the stream %s (dev only, this drops its messages): %w",
				ErrStreamRetention, StreamName, old.CachedInfo().Config.Retention, streamRetention, StreamName, err)
		}
		return nil, fmt.Errorf("ensure stream %s: %w", StreamName, err)
	}
	return s, nil
}

// WaitForStream calls EnsureStream every interval until it succeeds or ctx is done.
// A new cluster has no meta leader yet, so the first attempts can fail.
func WaitForStream(ctx context.Context, js jetstream.JetStream, replicas int, interval time.Duration, log logr.Logger) (jetstream.Stream, error) {
	var s jetstream.Stream
	err := retry(ctx, interval, log, func() error {
		var err error
		s, err = EnsureStream(ctx, js, replicas)
		return err
	})
	return s, err
}

// retry calls fn every interval until fn returns nil or ctx is done. It logs each failure.
// It returns ErrStreamRetention at once, because a retry cannot fix it.
func retry(ctx context.Context, interval time.Duration, log logr.Logger, fn func() error) error {
	for {
		err := fn()
		if err == nil || errors.Is(err, ErrStreamRetention) {
			return err
		}
		log.Info("waiting for JetStream", "error", err.Error())
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: last error: %w", ctx.Err(), err)
		case <-time.After(interval):
		}
	}
}

// EnsureConsumer creates or updates the durable pull consumer "collector" on stream s.
// It retries every interval until it succeeds or ctx is done.
func EnsureConsumer(ctx context.Context, s jetstream.Stream, interval time.Duration, log logr.Logger) (jetstream.Consumer, error) {
	var cons jetstream.Consumer
	err := retry(ctx, interval, log, func() error {
		var err error
		cons, err = s.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
			Durable:       ConsumerName,
			AckPolicy:     jetstream.AckExplicitPolicy,
			FilterSubject: consumerFilter,
		})
		if err != nil {
			return fmt.Errorf("ensure consumer %s: %w", ConsumerName, err)
		}
		return nil
	})
	return cons, err
}

// Consume reads the agent reports with consumer cons until ctx is done.
// It stores each valid report with w, logs it and acknowledges it. If the store fails, it asks for a new delivery later.
// It logs and terminates each invalid message.
func Consume(ctx context.Context, cons jetstream.Consumer, log logr.Logger, w store.Writer) error {
	log = log.WithName("consumer")
	cc, err := cons.Consume(func(m jetstream.Msg) { handleMsg(ctx, m, log, w) },
		jetstream.ConsumeErrHandler(func(_ jetstream.ConsumeContext, err error) {
			if ctx.Err() == nil {
				log.Error(err, "consume")
			}
		}))
	if err != nil {
		return fmt.Errorf("consume %s: %w", ConsumerName, err)
	}
	<-ctx.Done()
	cc.Stop()
	<-cc.Closed()
	return nil
}

// handleMsg stores, logs and acknowledges one valid report, or logs and terminates an invalid message.
// If the store fails, it asks JetStream to deliver the message again after nakDelay.
func handleMsg(ctx context.Context, m jetstream.Msg, log logr.Logger, w store.Writer) {
	subject := m.Subject()
	tenantID, clusterID, r, err := decodeMsg(m)
	if err != nil {
		log.Info("dropped", "transport", "nats", "subject", subject, "reason", err.Error())
		if err := m.TermWithReason(err.Error()); err != nil {
			log.Error(err, "terminate message", "subject", subject)
		}
		return
	}
	clusterName := m.Headers().Get(HeaderClusterName)
	rid := m.Headers().Get(jetstream.MsgIDHeader)
	b := store.Batch{
		Identity:   identity.Identity{TenantID: tenantID, ClusterID: clusterID, ClusterName: clusterName},
		ReportID:   report.ID(clusterID, r), // The server computes the ID; the agent header is not trusted.
		Transport:  "nats",
		ReceivedAt: time.Now().UTC(),
		Report:     r,
	}
	if err := w.Write(ctx, b); err != nil {
		if ctx.Err() != nil {
			// Shutdown cancelled the write. JetStream delivers the message again, so this is no error.
			log.V(1).Info("store interrupted by shutdown", "transport", "nats", "tenantID", tenantID, "clusterID", clusterID, "id", rid)
		} else {
			log.Error(err, "store failed", "transport", "nats", "tenantID", tenantID, "clusterID", clusterID, "id", rid)
		}
		if err := m.NakWithDelay(nakDelay); err != nil {
			log.Error(err, "request redelivery", "subject", subject)
		}
		return
	}
	kv := []any{"transport", "nats",
		"tenantID", tenantID, "clusterID", clusterID, "clusterName", clusterName, "id", rid}
	log.Info("received", append(kv, report.KeysAndValues(r)...)...)
	if err := m.Ack(); err != nil {
		log.Error(err, "acknowledge message", "subject", subject)
	}
}

// decodeMsg checks the message ID header and the subject, decodes the report and validates it.
// A JetStream PubAck that a tenant directs to a data subject has no headers, so the header check drops it.
func decodeMsg(m jetstream.Msg) (tenantID, clusterID string, r *costv1.ReportRequest, err error) {
	if m.Headers().Get(jetstream.MsgIDHeader) == "" {
		return "", "", nil, errors.New("no " + jetstream.MsgIDHeader + " header")
	}
	if tenantID, clusterID, err = parseDataSubject(m.Subject()); err != nil {
		return "", "", nil, err
	}
	r = &costv1.ReportRequest{}
	if err := proto.Unmarshal(m.Data(), r); err != nil {
		return "", "", nil, fmt.Errorf("decode payload: %w", err)
	}
	if err := report.Validate(r); err != nil {
		return "", "", nil, fmt.Errorf("invalid report: %w", err)
	}
	return tenantID, clusterID, r, nil
}

// parseDataSubject returns the tenant ID and the cluster ID of a subject cost.agent.v1.data.<tenant>.<cluster>.
func parseDataSubject(subject string) (string, string, error) {
	t := strings.Split(subject, ".")
	if len(t) != 6 || !strings.HasPrefix(subject, dataSubjectPrefix) {
		return "", "", fmt.Errorf("subject %q is not %s<tenant>.<cluster>", subject, dataSubjectPrefix)
	}
	return t[4], t[5], nil
}
