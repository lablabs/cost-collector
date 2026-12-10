// Package report holds the checks and log fields that the agent and the collector share for a ReportRequest.
package report

import (
	"errors"
	"fmt"
	"time"
	"unicode/utf8"

	"google.golang.org/protobuf/types/known/timestamppb"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/identity"
)

// ID returns the ID of one report chunk: cluster ID, window start, computed_at in nanoseconds and chunk index.
func ID(clusterID string, r *costv1.ReportRequest) string {
	return fmt.Sprintf("%s-%d-%d-%d",
		clusterID,
		r.GetWindowStart().GetSeconds(),
		r.GetComputedAt().AsTime().UnixNano(),
		r.GetChunkIndex())
}

// ChunkID returns the same ID as ID from the header values of a chunk.
func ChunkID(clusterID string, windowStart, computedAt time.Time, chunkIndex uint32) string {
	return fmt.Sprintf("%s-%d-%d-%d", clusterID, windowStart.Unix(), computedAt.UnixNano(), chunkIndex)
}

// maxClusterNameRunes is the longest cluster_name in characters.
const maxClusterNameRunes = 128

// Validate checks a ReportRequest and returns all problems joined in one error.
func Validate(r *costv1.ReportRequest) error {
	var errs []error
	if err := identity.ValidSubjectToken("cluster_id", r.GetClusterId()); err != nil {
		errs = append(errs, err)
	}
	if n := utf8.RuneCountInString(r.GetClusterName()); n > maxClusterNameRunes {
		errs = append(errs, fmt.Errorf("cluster_name has %d characters, the limit is %d", n, maxClusterNameRunes))
	}
	ws, we := r.GetWindowStart(), r.GetWindowEnd()
	var windowSeconds int64
	if ws == nil {
		errs = append(errs, errors.New("window_start is not set"))
	}
	if we == nil {
		errs = append(errs, errors.New("window_end is not set"))
	}
	if ws != nil && we != nil {
		if !we.AsTime().After(ws.AsTime()) {
			errs = append(errs, errors.New("window_end must be after window_start"))
		} else {
			windowSeconds = int64(we.AsTime().Sub(ws.AsTime()) / time.Second)
		}
	}
	if r.GetChunkCount() < 1 {
		errs = append(errs, errors.New("chunk_count must be at least 1"))
	} else if r.GetChunkIndex() >= r.GetChunkCount() {
		errs = append(errs, fmt.Errorf("chunk_index %d must be less than chunk_count %d", r.GetChunkIndex(), r.GetChunkCount()))
	}
	if r.GetObservedTo() == nil {
		errs = append(errs, errors.New("observed_to is not set"))
	}
	if r.GetComputedAt() == nil {
		errs = append(errs, errors.New("computed_at is not set"))
	}
	if windowSeconds > 0 {
		for i, p := range r.GetPods() {
			if int64(p.GetRunSeconds()) > windowSeconds {
				errs = append(errs, fmt.Errorf("pods[%d].run_seconds %d is longer than the window (%d s)", i, p.GetRunSeconds(), windowSeconds))
			}
		}
		for i, n := range r.GetNodes() {
			if int64(n.GetRunSeconds()) > windowSeconds {
				errs = append(errs, fmt.Errorf("nodes[%d].run_seconds %d is longer than the window (%d s)", i, n.GetRunSeconds(), windowSeconds))
			}
		}
	}
	return errors.Join(errs...)
}

// KeysAndValues returns the log fields of a ReportRequest as key and value pairs.
func KeysAndValues(r *costv1.ReportRequest) []any {
	return []any{
		"windowStart", utc(r.GetWindowStart()),
		"windowEnd", utc(r.GetWindowEnd()),
		"observedFrom", utc(r.GetObservedFrom()),
		"observedTo", utc(r.GetObservedTo()),
		"chunk", fmt.Sprintf("%d/%d", r.GetChunkIndex()+1, r.GetChunkCount()),
		"pods", len(r.GetPods()),
		"nodes", len(r.GetNodes()),
		"namespaces", len(r.GetNamespaces()),
	}
}

// utc converts a timestamp to a UTC time. An unset timestamp gives the zero time.
func utc(t *timestamppb.Timestamp) time.Time {
	if t == nil {
		return time.Time{}
	}
	return t.AsTime()
}
