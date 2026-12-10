package ledger

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/protobuf/proto"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
)

func hm(hms string) time.Time {
	t, err := time.Parse("2006-01-02 15:04:05", "2026-12-03 "+hms)
	if err != nil {
		panic(err)
	}
	return t.UTC()
}

func params() BuildParams {
	return BuildParams{
		WindowStart: hm("10:00:00"), WindowEnd: hm("10:15:00"),
		ObservedFrom: hm("10:00:00"), ObservedTo: hm("10:15:00"),
		ComputedAt: hm("10:15:01"), Session: "s1", AgentVersion: "v1",
	}
}

func podsByUID(r *costv1.ReportRequest) map[string]*costv1.PodUsage {
	m := map[string]*costv1.PodUsage{}
	for _, p := range r.Pods {
		m[p.Uid] = p
	}
	return m
}

func TestBuildRescheduleExample(t *testing.T) {
	l := New()
	l.UpsertNode(NodeEntry{UID: "nb", Name: "node-b", CreatedAt: hm("07:00:00")})
	l.UpsertNode(NodeEntry{UID: "nc", Name: "node-c", CreatedAt: hm("07:00:00")})
	l.UpsertPod(PodEntry{UID: "abc", Namespace: "ns", Name: "a", NodeName: "node-b", ScheduledAt: hm("08:12:40")})
	l.UpsertPod(PodEntry{UID: "xyz", Namespace: "ns", Name: "x", NodeName: "node-c", ScheduledAt: hm("10:07:31")})
	l.EndPod("abc", hm("10:07:46"), costv1.EndReason_END_REASON_DELETED)
	l.EndNode("nb", hm("10:09:00"))

	reps := l.Build(params())
	if len(reps) != 1 {
		t.Fatalf("chunks = %d, want 1", len(reps))
	}
	r := reps[0]
	pods := podsByUID(r)
	if got := pods["abc"].RunSeconds; got != 466 {
		t.Errorf("abc run = %d, want 466", got)
	}
	if got := pods["abc"].NodeUid; got != "nb" {
		t.Errorf("abc node uid = %q", got)
	}
	if got := pods["xyz"].RunSeconds; got != 449 {
		t.Errorf("xyz run = %d, want 449", got)
	}
	if pods["abc"].EndedAt.AsTime() != hm("10:07:46") || pods["abc"].EndReason != costv1.EndReason_END_REASON_DELETED {
		t.Errorf("abc end = %v %v", pods["abc"].EndedAt, pods["abc"].EndReason)
	}
	if pods["xyz"].EndedAt != nil {
		t.Errorf("xyz EndedAt = %v, want nil", pods["xyz"].EndedAt)
	}
	if len(r.Nodes) != 2 || r.Nodes[0].Name != "node-b" || r.Nodes[0].RunSeconds != 540 || r.Nodes[1].RunSeconds != 900 {
		t.Errorf("nodes = %v", r.Nodes)
	}
	if r.AgentSession != "s1" || r.AgentVersion != "v1" || r.ChunkCount != 1 {
		t.Errorf("header = %v", r)
	}
}

func TestBuildEndAfterWindow(t *testing.T) {
	l := New()
	l.UpsertPod(PodEntry{UID: "p", Name: "p", ScheduledAt: hm("09:00:00")})
	l.EndPod("p", hm("10:15:02"), costv1.EndReason_END_REASON_DELETED)
	if got := podsByUID(l.Build(params())[0])["p"].RunSeconds; got != 900 {
		t.Errorf("run = %d, want 900", got)
	}
}

func TestBuildPartialWindow(t *testing.T) {
	l := New()
	l.UpsertPod(PodEntry{UID: "p", Name: "p", ScheduledAt: hm("09:00:00")})
	p := params()
	p.WindowStart, p.WindowEnd, p.ObservedTo = hm("10:15:00"), hm("10:30:00"), hm("10:22:10")
	if got := podsByUID(l.Build(p)[0])["p"].RunSeconds; got != 430 {
		t.Errorf("run = %d, want 430", got)
	}
}

func TestBuildSkipsPendingAndEnded(t *testing.T) {
	l := New()
	l.UpsertPod(PodEntry{UID: "pending", Name: "a"})
	l.UpsertPod(PodEntry{UID: "old", Name: "b", ScheduledAt: hm("09:00:00"), EndedAt: hm("09:59:00")})
	l.UpsertPod(PodEntry{UID: "live", Name: "c", ScheduledAt: hm("09:00:00")})
	pods := podsByUID(l.Build(params())[0])
	if len(pods) != 1 || pods["live"] == nil {
		t.Errorf("pods = %v", pods)
	}
}

func TestBuildEmptyWindow(t *testing.T) {
	l := New()
	l.UpsertNamespace(NamespaceEntry{UID: "n1", Name: "default", Labels: map[string]string{"a": "b"}})
	reps := l.Build(params())
	if len(reps) != 1 || reps[0].ChunkCount != 1 || len(reps[0].Pods) != 0 || len(reps[0].Namespaces) != 1 {
		t.Errorf("reps = %v", reps)
	}
	l.DeleteNamespace("default")
	if got := len(l.Build(params())[0].Namespaces); got != 0 {
		t.Errorf("namespaces after delete = %d", got)
	}
}

func TestBuildChunks(t *testing.T) {
	l := New()
	for i := 0; i < 2500; i++ {
		l.UpsertPod(PodEntry{UID: fmt.Sprintf("u%04d", i), Namespace: "ns", Name: fmt.Sprintf("p%04d", i), ScheduledAt: hm("09:00:00")})
	}
	l.UpsertNode(NodeEntry{UID: "n", Name: "n", CreatedAt: hm("07:00:00")})
	l.UpsertNamespace(NamespaceEntry{UID: "ns", Name: "ns"})
	reps := l.Build(params())
	if len(reps) != 3 {
		t.Fatalf("chunks = %d", len(reps))
	}
	want := []int{1000, 1000, 500}
	for i, r := range reps {
		if len(r.Pods) != want[i] || r.ChunkIndex != uint32(i) || r.ChunkCount != 3 {
			t.Errorf("chunk %d: pods=%d idx=%d count=%d", i, len(r.Pods), r.ChunkIndex, r.ChunkCount)
		}
		if i > 0 && (len(r.Nodes) != 0 || len(r.Namespaces) != 0) {
			t.Errorf("chunk %d has nodes or namespaces", i)
		}
		if !r.ComputedAt.AsTime().Equal(reps[0].ComputedAt.AsTime()) || r.AgentSession != "s1" {
			t.Errorf("chunk %d header differs", i)
		}
	}
	if len(reps[0].Nodes) != 1 || len(reps[0].Namespaces) != 1 {
		t.Errorf("chunk 0 nodes/namespaces missing")
	}
	if reps[1].Pods[0].Name != "p1000" {
		t.Errorf("order: %s", reps[1].Pods[0].Name)
	}
}

func TestBuildNodeUIDOfReusedName(t *testing.T) {
	l := New()
	l.UpsertNode(NodeEntry{UID: "old", Name: "n1", CreatedAt: hm("07:00:00")})
	l.EndNode("old", hm("10:05:00"))
	l.UpsertNode(NodeEntry{UID: "new", Name: "n1", CreatedAt: hm("10:06:00")})
	l.UpsertPod(PodEntry{UID: "p", Name: "p", NodeName: "n1", ScheduledAt: hm("10:07:00")})
	if got := podsByUID(l.Build(params())[0])["p"].NodeUid; got != "new" {
		t.Errorf("node uid = %q", got)
	}
	l.EndNode("new", hm("10:10:00"))
	if got := podsByUID(l.Build(params())[0])["p"].NodeUid; got != "new" {
		t.Errorf("node uid after end = %q, want latest ended", got)
	}
}

func TestUpsertKeepsEarlierEnd(t *testing.T) {
	l := New()
	l.UpsertPod(PodEntry{UID: "p", Name: "p", ScheduledAt: hm("09:00:00")})
	l.EndPod("p", hm("10:07:46"), costv1.EndReason_END_REASON_DELETED)
	l.UpsertPod(PodEntry{UID: "p", Name: "p", ScheduledAt: hm("09:00:00")})
	if got := l.pods["p"]; !got.EndedAt.Equal(hm("10:07:46")) || got.EndReason != costv1.EndReason_END_REASON_DELETED {
		t.Errorf("end = %v %v", got.EndedAt, got.EndReason)
	}

	l.UpsertPod(PodEntry{UID: "q", Name: "q", ScheduledAt: hm("09:00:00"), EndedAt: hm("10:03:00"), EndReason: costv1.EndReason_END_REASON_SUCCEEDED})
	l.EndPod("q", hm("10:10:00"), costv1.EndReason_END_REASON_DELETED)
	if got := l.pods["q"]; !got.EndedAt.Equal(hm("10:03:00")) || got.EndReason != costv1.EndReason_END_REASON_SUCCEEDED {
		t.Errorf("q end = %v %v", got.EndedAt, got.EndReason)
	}
	// An earlier end from upsert replaces a later stored end.
	l.UpsertPod(PodEntry{UID: "p", Name: "p", ScheduledAt: hm("09:00:00"), EndedAt: hm("10:01:00"), EndReason: costv1.EndReason_END_REASON_FAILED})
	if got := l.pods["p"]; !got.EndedAt.Equal(hm("10:01:00")) || got.EndReason != costv1.EndReason_END_REASON_FAILED {
		t.Errorf("p end = %v %v", got.EndedAt, got.EndReason)
	}
}

func TestNodeEarlierEnd(t *testing.T) {
	l := New()
	l.UpsertNode(NodeEntry{UID: "n", Name: "n", CreatedAt: hm("07:00:00")})
	l.EndNode("n", hm("10:05:00"))
	l.EndNode("n", hm("10:09:00"))
	l.UpsertNode(NodeEntry{UID: "n", Name: "n", CreatedAt: hm("07:00:00")})
	if got := l.nodes["n"].EndedAt; !got.Equal(hm("10:05:00")) {
		t.Errorf("ended = %v", got)
	}
}

func TestEndUnknownUID(t *testing.T) {
	l := New()
	l.EndPod("x", hm("10:00:00"), costv1.EndReason_END_REASON_DELETED)
	l.EndNode("x", hm("10:00:00"))
	if len(l.pods) != 0 || len(l.nodes) != 0 {
		t.Errorf("entries created")
	}
}

func TestPruneKeepsEndAtBoundary(t *testing.T) {
	l := New()
	l.UpsertPod(PodEntry{UID: "a", EndedAt: hm("10:14:59")})
	l.UpsertPod(PodEntry{UID: "b", EndedAt: hm("10:15:00")})
	l.UpsertPod(PodEntry{UID: "c"})
	l.UpsertNode(NodeEntry{UID: "na", EndedAt: hm("10:14:59")})
	l.UpsertNode(NodeEntry{UID: "nb", EndedAt: hm("10:15:00")})
	l.Prune(hm("10:15:00"))
	if _, ok := l.pods["a"]; ok || l.pods["b"].UID == "" || l.pods["c"].UID == "" {
		t.Errorf("pods = %v", l.pods)
	}
	if _, ok := l.nodes["na"]; ok || l.nodes["nb"].UID == "" {
		t.Errorf("nodes = %v", l.nodes)
	}
}

func TestWindowStart(t *testing.T) {
	cases := []struct {
		in   time.Time
		w    time.Duration
		want time.Time
	}{
		{hm("10:07:12"), 15 * time.Minute, hm("10:00:00")},
		{hm("10:15:00"), 15 * time.Minute, hm("10:15:00")},
		{hm("10:07:12"), 10 * time.Second, hm("10:07:10")},
	}
	for _, c := range cases {
		if got := WindowStart(c.in, c.w); !got.Equal(c.want) {
			t.Errorf("WindowStart(%v,%v) = %v, want %v", c.in, c.w, got, c.want)
		}
	}
	loc, err := time.LoadLocation("Europe/Bratislava")
	if err != nil {
		t.Skip(err)
	}
	local := hm("10:07:12").In(loc)
	if got := WindowStart(local, 15*time.Minute); !got.Equal(hm("10:00:00")) {
		t.Errorf("zoned = %v", got)
	}
}

func TestBuildIsolatedFromCallerMaps(t *testing.T) {
	l := New()
	labels := map[string]string{"a": "1"}
	req := map[string]int64{"cpu": 100}
	l.UpsertPod(PodEntry{UID: "p", Name: "p", Labels: labels, Requests: req, ScheduledAt: hm("09:00:00"), Workload: Workload{Kind: "Job", Name: "j"}})
	nl := map[string]string{"n": "1"}
	l.UpsertNode(NodeEntry{UID: "n", Name: "n", Labels: nl, Capacity: map[string]int64{"cpu": 1}, CreatedAt: hm("07:00:00")})
	labels["a"] = "changed"
	req["cpu"] = 999
	nl["n"] = "changed"

	r := l.Build(params())[0]
	p := r.Pods[0]
	if p.Labels["a"] != "1" || p.Requests["cpu"] != 100 || r.Nodes[0].Labels["n"] != "1" {
		t.Errorf("ledger aliases caller maps: %v %v %v", p.Labels, p.Requests, r.Nodes[0].Labels)
	}
	if p.Workload == nil || p.Workload.Kind != "Job" {
		t.Errorf("workload = %v", p.Workload)
	}
	// Changing a built object must not change the next build.
	p.Labels["a"] = "mut"
	r.Nodes[0].Labels["n"] = "mut"
	r2 := l.Build(params())[0]
	if r2.Pods[0].Labels["a"] != "1" || r2.Nodes[0].Labels["n"] != "1" {
		t.Errorf("build shares maps between calls")
	}
}

func TestBuildNilWorkload(t *testing.T) {
	l := New()
	l.UpsertPod(PodEntry{UID: "p", Name: "p", ScheduledAt: hm("09:00:00")})
	if w := l.Build(params())[0].Pods[0].Workload; w != nil {
		t.Errorf("workload = %v, want nil", w)
	}
}

func TestLedgerConcurrentUse(t *testing.T) {
	l := New()
	var wg sync.WaitGroup
	for g := 0; g < 4; g++ {
		wg.Add(1)
		go func(g int) {
			defer wg.Done()
			for i := 0; i < 200; i++ {
				uid := fmt.Sprintf("%d-%d", g, i)
				l.UpsertPod(PodEntry{UID: uid, Name: uid, ScheduledAt: hm("09:00:00"), Labels: map[string]string{"a": "b"}})
				l.UpsertNode(NodeEntry{UID: uid, Name: uid, CreatedAt: hm("07:00:00")})
				l.EndPod(uid, hm("10:05:00"), costv1.EndReason_END_REASON_DELETED)
				_ = l.Build(params())
				l.Prune(hm("10:00:00"))
			}
		}(g)
	}
	wg.Wait()
}

func TestBuildIncludesSubSecondRun(t *testing.T) {
	l := New()
	l.UpsertPod(PodEntry{UID: "p", Name: "p", ScheduledAt: hm("10:05:00"), EndedAt: hm("10:05:00").Add(500 * time.Millisecond)})
	l.UpsertPod(PodEntry{UID: "zero", Name: "z", ScheduledAt: hm("10:05:00"), EndedAt: hm("10:05:00")})
	l.UpsertNode(NodeEntry{UID: "n", Name: "n", CreatedAt: hm("10:14:59").Add(400 * time.Millisecond)})
	r := l.Build(params())[0]
	pods := podsByUID(r)
	if len(pods) != 1 || pods["p"] == nil || pods["p"].RunSeconds != 0 {
		t.Errorf("pods = %v, want p with 0 s", pods)
	}
	if len(r.Nodes) != 1 || r.Nodes[0].RunSeconds != 0 {
		t.Errorf("nodes = %v, want n with 0 s", r.Nodes)
	}
}

func TestEndIgnoresZeroTime(t *testing.T) {
	l := New()
	l.UpsertPod(PodEntry{UID: "p", Name: "p", ScheduledAt: hm("09:00:00"), EndedAt: hm("10:05:00"), EndReason: costv1.EndReason_END_REASON_FAILED})
	l.UpsertNode(NodeEntry{UID: "n", Name: "n", CreatedAt: hm("07:00:00"), EndedAt: hm("10:06:00")})
	l.UpsertPod(PodEntry{UID: "live", Name: "live", ScheduledAt: hm("09:00:00")})
	l.UpsertNode(NodeEntry{UID: "nl", Name: "nl", CreatedAt: hm("07:00:00")})
	l.EndPod("p", time.Time{}, costv1.EndReason_END_REASON_DELETED)
	l.EndNode("n", time.Time{})
	l.EndPod("live", time.Time{}, costv1.EndReason_END_REASON_DELETED)
	l.EndNode("nl", time.Time{})
	if got := l.pods["p"]; !got.EndedAt.Equal(hm("10:05:00")) || got.EndReason != costv1.EndReason_END_REASON_FAILED {
		t.Errorf("p end = %v %v", got.EndedAt, got.EndReason)
	}
	if got := l.nodes["n"].EndedAt; !got.Equal(hm("10:06:00")) {
		t.Errorf("n end = %v", got)
	}
	if got := l.pods["live"]; !got.EndedAt.IsZero() || got.EndReason != costv1.EndReason_END_REASON_UNSPECIFIED {
		t.Errorf("live end = %v %v", got.EndedAt, got.EndReason)
	}
	if got := l.nodes["nl"].EndedAt; !got.IsZero() {
		t.Errorf("nl end = %v", got)
	}
}

// bigLabels returns n labels with values of the given length.
func bigLabels(n, valueLen int) map[string]string {
	m := make(map[string]string, n)
	for i := 0; i < n; i++ {
		m[fmt.Sprintf("label-%03d", i)] = strings.Repeat("v", valueLen)
	}
	return m
}

func TestBuildSplitsByBytes(t *testing.T) {
	l := New()
	// Each Pod is about 10 KiB, so 1,000 Pods do not fit in one chunk of 512 KiB.
	for i := 0; i < 300; i++ {
		l.UpsertPod(PodEntry{UID: fmt.Sprintf("u%04d", i), Namespace: "ns", Name: fmt.Sprintf("p%04d", i),
			Labels: bigLabels(10, 1000), ScheduledAt: hm("09:00:00")})
	}
	l.UpsertNode(NodeEntry{UID: "n", Name: "n", Labels: bigLabels(10, 1000), CreatedAt: hm("07:00:00")})
	l.UpsertNamespace(NamespaceEntry{UID: "ns", Name: "ns", Labels: bigLabels(10, 1000)})
	reps := l.Build(params())
	if len(reps) < 6 {
		t.Fatalf("chunks = %d, want at least 6", len(reps))
	}
	total := 0
	for i, r := range reps {
		if n := proto.Size(r); n > defaultMaxChunkBytes {
			t.Errorf("chunk %d size = %d, want <= %d", i, n, defaultMaxChunkBytes)
		}
		if r.ChunkIndex != uint32(i) || r.ChunkCount != uint32(len(reps)) {
			t.Errorf("chunk %d: idx=%d count=%d", i, r.ChunkIndex, r.ChunkCount)
		}
		if len(r.Pods) == 0 {
			t.Errorf("chunk %d has no pods", i)
		}
		if cap(r.Pods) != len(r.Pods) {
			t.Errorf("chunk %d: cap %d != len %d", i, cap(r.Pods), len(r.Pods))
		}
		total += len(r.Pods)
	}
	if total != 300 {
		t.Errorf("pods = %d, want 300", total)
	}
	if len(reps[0].Nodes) != 1 || len(reps[0].Namespaces) != 1 {
		t.Errorf("chunk 0 nodes/namespaces missing")
	}
}

func TestBuildMaxChunkBytes(t *testing.T) {
	l := New()
	for i := 0; i < 4; i++ {
		l.UpsertPod(PodEntry{UID: fmt.Sprintf("u%d", i), Namespace: "ns", Name: fmt.Sprintf("p%d", i),
			Labels: bigLabels(1, 3000), ScheduledAt: hm("09:00:00")})
	}
	// One Pod larger than the limit goes in its own chunk.
	l.UpsertPod(PodEntry{UID: "huge", Namespace: "ns", Name: "p2a", Labels: bigLabels(1, 20000), ScheduledAt: hm("09:00:00")})
	p := params()
	p.MaxChunkBytes = 8000
	reps := l.Build(p)
	var got []string
	for _, r := range reps {
		var names []string
		for _, pod := range r.Pods {
			names = append(names, pod.Name)
		}
		got = append(got, strings.Join(names, "+"))
	}
	if want := "p0+p1,p2,p2a,p3"; strings.Join(got, ",") != want {
		t.Errorf("chunks = %s, want %s", strings.Join(got, ","), want)
	}
}

func TestBuildSetsCluster(t *testing.T) {
	l := New()
	for i := 0; i < 2500; i++ {
		l.UpsertPod(PodEntry{UID: fmt.Sprintf("u%04d", i), Namespace: "ns", Name: fmt.Sprintf("p%04d", i), ScheduledAt: hm("09:00:00")})
	}
	p := params()
	p.ClusterID, p.ClusterName = "uid-1", "prod"
	reps := l.Build(p)
	if len(reps) != 3 {
		t.Fatalf("chunks = %d, want 3", len(reps))
	}
	for i, r := range reps {
		if r.GetClusterId() != "uid-1" || r.GetClusterName() != "prod" {
			t.Errorf("chunk %d: cluster_id = %q, cluster_name = %q; want uid-1 and prod", i, r.GetClusterId(), r.GetClusterName())
		}
	}
}

// TestBuildClusterCountsInChunkSize checks that the size estimate includes the cluster fields.
func TestBuildClusterCountsInChunkSize(t *testing.T) {
	l := New()
	for i := 0; i < 40; i++ {
		l.UpsertPod(PodEntry{UID: fmt.Sprintf("u%04d", i), Namespace: "ns", Name: fmt.Sprintf("p%04d", i),
			Labels: bigLabels(1, 900), ScheduledAt: hm("09:00:00")})
	}
	p := params()
	p.ClusterID, p.ClusterName = strings.Repeat("i", 200), strings.Repeat("n", 128)
	p.MaxChunkBytes = 4000
	for i, r := range l.Build(p) {
		if n := proto.Size(r); n > p.MaxChunkBytes {
			t.Errorf("chunk %d size = %d, want <= %d", i, n, p.MaxChunkBytes)
		}
	}
}
