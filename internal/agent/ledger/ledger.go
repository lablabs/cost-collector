package ledger

import (
	"maps"
	"math"
	"sort"
	"sync"
	"time"

	"google.golang.org/protobuf/encoding/protowire"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/timestamppb"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
)

const (
	defaultChunkSize     = 1000
	defaultMaxChunkBytes = 512 << 10
)

// Field numbers of the repeated fields of ReportRequest, read from the proto descriptor.
var (
	reportFields    = (&costv1.ReportRequest{}).ProtoReflect().Descriptor().Fields()
	nodesField      = reportFields.ByName("nodes").Number()
	namespacesField = reportFields.ByName("namespaces").Number()
	podsField       = reportFields.ByName("pods").Number()
)

// Ledger keeps the entries of all Pods, Nodes and Namespaces, safe for concurrent use.
type Ledger struct {
	mu         sync.RWMutex
	pods       map[string]PodEntry
	nodes      map[string]NodeEntry
	namespaces map[string]NamespaceEntry
	podLabels  LabelFilter
}

// BuildParams holds the window and the header values of one report.
type BuildParams struct {
	WindowStart, WindowEnd, ObservedFrom, ObservedTo, ComputedAt time.Time
	Session, AgentVersion                                        string
	// ClusterID and ClusterName go into every chunk.
	ClusterID, ClusterName string
	ChunkSize              int // <= 0 means 1000
	MaxChunkBytes          int // <= 0 means 512 KiB
}

// New returns an empty Ledger with the options opts.
func New(opts ...Option) *Ledger {
	l := &Ledger{
		pods:       map[string]PodEntry{},
		nodes:      map[string]NodeEntry{},
		namespaces: map[string]NamespaceEntry{},
	}
	for _, o := range opts {
		o(l)
	}
	return l
}

// WindowStart returns the start of the window of length w that holds t, aligned to the Unix epoch in UTC.
func WindowStart(t time.Time, w time.Duration) time.Time {
	n := t.UnixNano()
	r := n % int64(w)
	if r < 0 {
		r += int64(w)
	}
	return time.Unix(0, n-r).UTC()
}

// UpsertPod stores a copy of e with the labels that the pod label filter keeps; an earlier stored end time is kept.
func (l *Ledger) UpsertPod(e PodEntry) {
	e.Labels = l.podLabels.Apply(e.Labels)
	e.Requests = maps.Clone(e.Requests)
	e.Limits = maps.Clone(e.Limits)
	l.mu.Lock()
	defer l.mu.Unlock()
	if old, ok := l.pods[e.UID]; ok && keepStored(old.EndedAt, e.EndedAt) {
		e.EndedAt, e.EndReason = old.EndedAt, old.EndReason
	}
	l.pods[e.UID] = e
}

// EndPod sets the end of a known Pod when it is earlier than the stored end. It ignores a zero at.
func (l *Ledger) EndPod(uid string, at time.Time, reason costv1.EndReason) {
	l.mu.Lock()
	defer l.mu.Unlock()
	p, ok := l.pods[uid]
	if !ok || at.IsZero() || (!p.EndedAt.IsZero() && !p.EndedAt.After(at)) {
		return
	}
	p.EndedAt, p.EndReason = at, reason
	l.pods[uid] = p
}

// UpsertNode stores a copy of e; an earlier stored end time is kept.
func (l *Ledger) UpsertNode(e NodeEntry) {
	e.Labels = maps.Clone(e.Labels)
	e.Capacity = maps.Clone(e.Capacity)
	e.Allocatable = maps.Clone(e.Allocatable)
	l.mu.Lock()
	defer l.mu.Unlock()
	if old, ok := l.nodes[e.UID]; ok && keepStored(old.EndedAt, e.EndedAt) {
		e.EndedAt = old.EndedAt
	}
	l.nodes[e.UID] = e
}

// EndNode sets the end of a known Node when it is earlier than the stored end. It ignores a zero at.
func (l *Ledger) EndNode(uid string, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	n, ok := l.nodes[uid]
	if !ok || at.IsZero() || (!n.EndedAt.IsZero() && !n.EndedAt.After(at)) {
		return
	}
	n.EndedAt = at
	l.nodes[uid] = n
}

// UpsertNamespace stores a copy of e.
func (l *Ledger) UpsertNamespace(e NamespaceEntry) {
	e.Labels = maps.Clone(e.Labels)
	l.mu.Lock()
	defer l.mu.Unlock()
	l.namespaces[e.Name] = e
}

// DeleteNamespace removes the Namespace with the given name.
func (l *Ledger) DeleteNamespace(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.namespaces, name)
}

// Prune removes the Pods and Nodes that ended before the given time.
func (l *Ledger) Prune(before time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for uid, p := range l.pods {
		if !p.EndedAt.IsZero() && p.EndedAt.Before(before) {
			delete(l.pods, uid)
		}
	}
	for uid, n := range l.nodes {
		if !n.EndedAt.IsZero() && n.EndedAt.Before(before) {
			delete(l.nodes, uid)
		}
	}
}

// Build returns the chunks of the report for one window, as new proto objects.
func (l *Ledger) Build(p BuildParams) []*costv1.ReportRequest {
	size := p.ChunkSize
	if size <= 0 {
		size = defaultChunkSize
	}
	l.mu.RLock()
	defer l.mu.RUnlock()

	nodeUIDs := l.nodeUIDsByName()
	var pods []*costv1.PodUsage
	for _, e := range l.pods {
		if e.ScheduledAt.IsZero() {
			continue
		}
		secs, ok := runSeconds(e.ScheduledAt, e.EndedAt, p)
		if !ok {
			continue
		}
		pods = append(pods, podUsage(e, nodeUIDs[e.NodeName], secs))
	}
	sort.Slice(pods, func(i, j int) bool {
		a, b := pods[i], pods[j]
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		if a.Name != b.Name {
			return a.Name < b.Name
		}
		return a.Uid < b.Uid
	})

	var nodes []*costv1.NodeUsage
	for _, e := range l.nodes {
		if secs, ok := runSeconds(e.CreatedAt, e.EndedAt, p); ok {
			nodes = append(nodes, nodeUsage(e, secs))
		}
	}
	sort.Slice(nodes, func(i, j int) bool {
		if nodes[i].Name != nodes[j].Name {
			return nodes[i].Name < nodes[j].Name
		}
		return nodes[i].Uid < nodes[j].Uid
	})

	var nss []*costv1.NamespaceInfo
	for _, e := range l.namespaces {
		nss = append(nss, &costv1.NamespaceInfo{Uid: e.UID, Name: e.Name, Labels: maps.Clone(e.Labels)})
	}
	sort.Slice(nss, func(i, j int) bool { return nss[i].Name < nss[j].Name })

	maxBytes := p.MaxChunkBytes
	if maxBytes <= 0 {
		maxBytes = defaultMaxChunkBytes
	}
	bounds := chunkBounds(pods, nodes, nss, size, maxBytes, headerSize(p))
	reports := make([]*costv1.ReportRequest, len(bounds))
	for i, b := range bounds {
		r := &costv1.ReportRequest{
			WindowStart:  timestamppb.New(p.WindowStart),
			WindowEnd:    timestamppb.New(p.WindowEnd),
			ObservedFrom: timestamppb.New(p.ObservedFrom),
			ObservedTo:   timestamppb.New(p.ObservedTo),
			ComputedAt:   timestamppb.New(p.ComputedAt),
			AgentSession: p.Session,
			AgentVersion: p.AgentVersion,
			ClusterId:    p.ClusterID,
			ClusterName:  p.ClusterName,
			ChunkIndex:   uint32(i),
			ChunkCount:   uint32(len(bounds)), //nolint:gosec // A report has few chunks.
			Pods:         pods[b[0]:b[1]:b[1]],
		}
		if i == 0 {
			r.Nodes, r.Namespaces = nodes, nss
		}
		reports[i] = r
	}
	return reports
}

// headerSize returns the encoded size of a chunk without nodes, namespaces and Pods.
// It uses the largest chunk index and count, so the real header is never larger.
func headerSize(p BuildParams) int {
	return proto.Size(&costv1.ReportRequest{
		WindowStart:  timestamppb.New(p.WindowStart),
		WindowEnd:    timestamppb.New(p.WindowEnd),
		ObservedFrom: timestamppb.New(p.ObservedFrom),
		ObservedTo:   timestamppb.New(p.ObservedTo),
		ComputedAt:   timestamppb.New(p.ComputedAt),
		AgentSession: p.Session,
		AgentVersion: p.AgentVersion,
		ClusterId:    p.ClusterID,
		ClusterName:  p.ClusterName,
		ChunkIndex:   math.MaxUint32,
		ChunkCount:   math.MaxUint32,
	})
}

// fieldSize returns the encoded size of m as one item of the repeated message field num.
func fieldSize(num protowire.Number, m proto.Message) int {
	return protowire.SizeTag(num) + protowire.SizeBytes(proto.Size(m))
}

// chunkBounds splits the Pods into chunks of at most size Pods and at most maxBytes encoded bytes.
// Chunk 0 also holds the nodes and namespaces. A Pod that is larger than maxBytes goes in its own chunk.
// It returns the [start, end) Pod index of each chunk, and at least one chunk.
func chunkBounds(pods []*costv1.PodUsage, nodes []*costv1.NodeUsage, nss []*costv1.NamespaceInfo, size, maxBytes, header int) [][2]int {
	cur := header
	for _, n := range nodes {
		cur += fieldSize(nodesField, n)
	}
	for _, ns := range nss {
		cur += fieldSize(namespacesField, ns)
	}
	// Chunk 0 with nodes or namespaces is not empty, so it can close before its first Pod.
	hasContent := cur > header
	var bounds [][2]int
	start := 0
	for i, pod := range pods {
		n := fieldSize(podsField, pod)
		if (i > start || hasContent) && (i-start >= size || cur+n > maxBytes) {
			bounds = append(bounds, [2]int{start, i})
			start, cur, hasContent = i, header, false
		}
		cur += n
	}
	return append(bounds, [2]int{start, len(pods)})
}

// keepStored reports whether the stored end wins over the new end.
func keepStored(stored, next time.Time) bool {
	return !stored.IsZero() && (next.IsZero() || !next.Before(stored))
}

// nodeUIDsByName maps a Node name to the live Node uid, else to the uid of the latest ended Node.
func (l *Ledger) nodeUIDsByName() map[string]string {
	best := map[string]NodeEntry{}
	for _, n := range l.nodes {
		cur, ok := best[n.Name]
		switch {
		case !ok,
			cur.EndedAt.Before(n.EndedAt) && !n.EndedAt.IsZero() && !cur.EndedAt.IsZero(),
			n.EndedAt.IsZero() && !cur.EndedAt.IsZero(),
			n.EndedAt.IsZero() && cur.EndedAt.IsZero() && n.UID < cur.UID:
			best[n.Name] = n
		}
	}
	uids := make(map[string]string, len(best))
	for name, n := range best {
		uids[name] = n.UID
	}
	return uids
}

// runSeconds returns the whole seconds that an object ran in the window, and false when it did not run (end <= start).
func runSeconds(start, ended time.Time, p BuildParams) (uint32, bool) {
	if start.Before(p.WindowStart) {
		start = p.WindowStart
	}
	end := p.ObservedTo
	if !ended.IsZero() && ended.Before(end) {
		end = ended
	}
	if !end.After(start) {
		return 0, false
	}
	return uint32(end.Sub(start) / time.Second), true //nolint:gosec // The run time is at most one window.
}

// optTime converts t to a proto timestamp, or nil when t is zero.
func optTime(t time.Time) *timestamppb.Timestamp {
	if t.IsZero() {
		return nil
	}
	return timestamppb.New(t)
}

// podUsage builds the proto object of a Pod entry with fresh maps.
func podUsage(e PodEntry, nodeUID string, secs uint32) *costv1.PodUsage {
	u := &costv1.PodUsage{
		Uid:         e.UID,
		Namespace:   e.Namespace,
		Name:        e.Name,
		Labels:      maps.Clone(e.Labels),
		NodeName:    e.NodeName,
		NodeUid:     nodeUID,
		Requests:    maps.Clone(e.Requests),
		Limits:      maps.Clone(e.Limits),
		QosClass:    e.QOSClass,
		ScheduledAt: optTime(e.ScheduledAt),
		EndedAt:     optTime(e.EndedAt),
		EndReason:   e.EndReason,
		RunSeconds:  secs,
	}
	if e.Workload != (Workload{}) {
		u.Workload = &costv1.Workload{Kind: e.Workload.Kind, Name: e.Workload.Name}
	}
	return u
}

// nodeUsage builds the proto object of a Node entry with fresh maps.
func nodeUsage(e NodeEntry, secs uint32) *costv1.NodeUsage {
	return &costv1.NodeUsage{
		Uid:         e.UID,
		Name:        e.Name,
		ProviderId:  e.ProviderID,
		Labels:      maps.Clone(e.Labels),
		Capacity:    maps.Clone(e.Capacity),
		Allocatable: maps.Clone(e.Allocatable),
		CreatedAt:   optTime(e.CreatedAt),
		EndedAt:     optTime(e.EndedAt),
		RunSeconds:  secs,
	}
}
