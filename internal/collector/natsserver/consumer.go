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
	// consumerFilter is the subject filter of the collector consumer.
	consumerFilter = "cost.agent.v1.data.>"
	// duplicateWindow is the time in which the stream drops a message with a known Nats-Msg-Id.
	duplicateWindow = 2 * time.Minute
	// StreamRetryInterval is the time between two attempts of WaitForStream.
	StreamRetryInterval = 2 * time.Second
)

// EnsureStream creates the ingest stream or updates its config, and returns the stream.
func EnsureStream(ctx context.Context, js jetstream.JetStream, replicas int) (jetstream.Stream, error) {
	s, err := js.CreateOrUpdateStream(ctx, jetstream.StreamConfig{
		Name:       StreamName,
		Subjects:   []string{streamSubjects},
		Storage:    jetstream.FileStorage,
		Replicas:   replicas,
		Duplicates: duplicateWindow,
		// Tenants share the stream, so no client may remove or replace messages.
		DenyDelete:        true,
		DenyPurge:         true,
		AllowRollup:       false,
		AllowMsgTTL:       false,
		AllowMsgSchedules: false,
	})
	if err != nil {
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
func retry(ctx context.Context, interval time.Duration, log logr.Logger, fn func() error) error {
	for {
		err := fn()
		if err == nil {
			return nil
		}
		log.Info("waiting for JetStream", "error", err.Error())
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w: last error: %w", ctx.Err(), err)
		case <-time.After(interval):
		}
	}
}

// Consume reads the agent data from stream s with the durable consumer "collector" until ctx is done.
// It logs and acknowledges each valid message, and logs and terminates each invalid message.
func Consume(ctx context.Context, s jetstream.Stream, log logr.Logger) error {
	log = log.WithName("consumer")
	cons, err := s.CreateOrUpdateConsumer(ctx, jetstream.ConsumerConfig{
		Durable:       ConsumerName,
		AckPolicy:     jetstream.AckExplicitPolicy,
		FilterSubject: consumerFilter,
	})
	if err != nil {
		return fmt.Errorf("create consumer %s: %w", ConsumerName, err)
	}
	cc, err := cons.Consume(func(m jetstream.Msg) { handleMsg(m, log) },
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

// handleMsg logs and acknowledges one valid message, or logs and terminates an invalid message.
func handleMsg(m jetstream.Msg, log logr.Logger) {
	subject := m.Subject()
	tenantID, clusterID, req, err := decodeMsg(m)
	if err != nil {
		log.Info("dropped", "transport", "nats", "subject", subject, "reason", err.Error())
		if err := m.TermWithReason(err.Error()); err != nil {
			log.Error(err, "terminate message", "subject", subject)
		}
		return
	}
	ex := req.GetExample()
	log.Info("received", "transport", "nats",
		"tenantID", tenantID, "clusterID", clusterID, "clusterName", m.Headers().Get(HeaderClusterName),
		"id", ex.GetId(), "text", ex.GetText(), "sentAt", ex.GetSentAt().AsTime())
	if err := m.Ack(); err != nil {
		log.Error(err, "acknowledge message", "subject", subject)
	}
}

// decodeMsg checks the message ID header and the subject and decodes the payload.
// A JetStream PubAck that a tenant directs to a data subject has no headers, so the header check drops it.
func decodeMsg(m jetstream.Msg) (tenantID, clusterID string, req *costv1.SendRequest, err error) {
	if m.Headers().Get(jetstream.MsgIDHeader) == "" {
		return "", "", nil, errors.New("no " + jetstream.MsgIDHeader + " header")
	}
	if tenantID, clusterID, err = parseDataSubject(m.Subject()); err != nil {
		return "", "", nil, err
	}
	req = &costv1.SendRequest{}
	if err := proto.Unmarshal(m.Data(), req); err != nil {
		return "", "", nil, fmt.Errorf("decode payload: %w", err)
	}
	return tenantID, clusterID, req, nil
}

// parseDataSubject returns the tenant ID and the cluster ID of a subject cost.agent.v1.data.<tenant>.<cluster>.
func parseDataSubject(subject string) (string, string, error) {
	t := strings.Split(subject, ".")
	if len(t) != 6 || !strings.HasPrefix(subject, dataSubjectPrefix) {
		return "", "", fmt.Errorf("subject %q is not %s<tenant>.<cluster>", subject, dataSubjectPrefix)
	}
	return t[4], t[5], nil
}
