//go:build clickhouse

package store

import (
	"context"
	"testing"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/identity"
)

func TestOpen_SpecialCharPassword(t *testing.T) {
	const password = "p@ss/w?rd%1"
	db := adminDB(t)
	exec(t, db, "DROP USER IF EXISTS cc_user")
	exec(t, db, "CREATE USER cc_user IDENTIFIED WITH sha256_password BY 'p@ss/w?rd%1'")
	t.Cleanup(func() { exec(t, db, "DROP USER IF EXISTS cc_user") })

	c := baseConfig
	c.Username, c.Password = "cc_user", password
	ch, err := Open(context.Background(), c)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = ch.Close() })
	if err := ch.Ping(context.Background()); err != nil {
		t.Fatalf("Ping: %v", err)
	}
}

// openMigrated returns a ClickHouse writer on a new, migrated database.
func openMigrated(t *testing.T) (*ClickHouse, Config) {
	t.Helper()
	c := testConfig(t)
	if _, err := newTestMigrator(t, c).Up(context.Background()); err != nil {
		t.Fatalf("Up: %v", err)
	}
	ch, err := Open(context.Background(), c)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = ch.Close() })
	return ch, c
}

var writeBase = time.Date(2026, 3, 4, 10, 0, 0, 0, time.UTC)

// writeBatch builds a chunk with 2 Pods, 1 Node and 1 Namespace.
func writeBatch(tenant, reportID string, computed time.Time, runSeconds uint32) Batch {
	ts := timestamppb.New
	return Batch{
		Identity:   identity.Identity{TenantID: tenant, ClusterID: "c1", ClusterName: "prod"},
		ReportID:   reportID,
		Transport:  "grpc",
		ReceivedAt: computed,
		Report: &costv1.ReportRequest{
			WindowStart: ts(writeBase), WindowEnd: ts(writeBase.Add(15 * time.Minute)),
			ObservedFrom: ts(writeBase), ObservedTo: ts(writeBase.Add(15 * time.Minute)),
			ComputedAt: ts(computed), AgentSession: "s", AgentVersion: "v1",
			ChunkIndex: 0, ChunkCount: 1,
			Pods: []*costv1.PodUsage{
				{Uid: "p1", Namespace: "ns", Name: "a", NodeName: "n1", RunSeconds: runSeconds,
					Requests: map[string]int64{"cpu": 500}, Labels: map[string]string{"app": "a"},
					ScheduledAt: ts(writeBase), Workload: &costv1.Workload{Kind: "Deployment", Name: "a"}},
				{Uid: "p2", Namespace: "ns", Name: "b", NodeName: "n1", RunSeconds: 60, ScheduledAt: ts(writeBase)},
			},
			Nodes: []*costv1.NodeUsage{{
				Uid: "n1", Name: "n1", ProviderId: "aws:///eu-west-1a/i-0abc",
				Labels: map[string]string{
					"topology.kubernetes.io/zone": "eu-west-1a", "karpenter.sh/capacity-type": "spot",
				},
				CreatedAt: ts(writeBase),
			}},
			Namespaces: []*costv1.NamespaceInfo{{Uid: "u1", Name: "ns"}},
		},
	}
}

// countRows counts the rows of a table without FINAL.
func countRows(t *testing.T, c Config, table string) uint64 {
	t.Helper()
	var n uint64
	err := adminDB(t).QueryRowContext(context.Background(), "SELECT count() FROM "+c.Database+"."+table).Scan(&n)
	if err != nil {
		t.Fatalf("count %s: %v", table, err)
	}
	return n
}

func TestWrite_RoundTrip(t *testing.T) {
	ch, c := openMigrated(t)
	if err := ch.Write(context.Background(), writeBatch("t1", "r1", writeBase.Add(20*time.Minute), 100)); err != nil {
		t.Fatalf("Write: %v", err)
	}
	db := adminDB(t)
	rows, err := db.QueryContext(context.Background(),
		"SELECT tenant_id, pod_uid, requests['cpu'], run_seconds FROM "+c.Database+".pod_usage FINAL ORDER BY pod_uid")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var got int
	for rows.Next() {
		var tenant, uid string
		var cpu int64
		var run uint32
		if err := rows.Scan(&tenant, &uid, &cpu, &run); err != nil {
			t.Fatal(err)
		}
		if tenant != "t1" {
			t.Errorf("tenant = %q, want t1", tenant)
		}
		if uid == "p1" && (cpu != 500 || run != 100) {
			t.Errorf("p1 cpu=%d run=%d, want 500 and 100", cpu, run)
		}
		got++
	}
	if got != 2 {
		t.Errorf("pod rows = %d, want 2", got)
	}
	var inst, zone, capType string
	err = db.QueryRowContext(context.Background(),
		"SELECT instance_id, zone, capacity_type FROM "+c.Database+".node_usage FINAL").Scan(&inst, &zone, &capType)
	if err != nil {
		t.Fatal(err)
	}
	if inst != "i-0abc" || zone != "eu-west-1a" || capType != "spot" {
		t.Errorf("node = %q %q %q", inst, zone, capType)
	}
	if n := countRows(t, c, "namespace_info"); n != 1 {
		t.Errorf("namespace_info rows = %d, want 1", n)
	}
	if n := countRows(t, c, "report_log"); n != 1 {
		t.Errorf("report_log rows = %d, want 1", n)
	}
}

func TestWrite_SameChunkTwice(t *testing.T) {
	ch, c := openMigrated(t)
	b := writeBatch("t1", "r1", writeBase.Add(20*time.Minute), 100)
	for range 2 {
		if err := ch.Write(context.Background(), b); err != nil {
			t.Fatalf("Write: %v", err)
		}
	}
	for table, want := range map[string]uint64{"pod_usage": 2, "node_usage": 1, "namespace_info": 1, "report_log": 1} {
		if n := countRows(t, c, table); n != want {
			t.Errorf("%s rows = %d, want %d", table, n, want)
		}
	}
}

func TestWrite_LaterReportReplaces(t *testing.T) {
	ch, c := openMigrated(t)
	if err := ch.Write(context.Background(), writeBatch("t1", "r1", writeBase.Add(20*time.Minute), 100)); err != nil {
		t.Fatal(err)
	}
	if err := ch.Write(context.Background(), writeBatch("t1", "r2", writeBase.Add(21*time.Minute), 200)); err != nil {
		t.Fatal(err)
	}
	var run uint32
	err := adminDB(t).QueryRowContext(context.Background(),
		"SELECT run_seconds FROM "+c.Database+".pod_usage FINAL WHERE pod_uid = 'p1'").Scan(&run)
	if err != nil {
		t.Fatal(err)
	}
	if run != 200 {
		t.Errorf("run_seconds = %d, want 200", run)
	}
}

func TestWrite_TenantIsolation(t *testing.T) {
	ch, c := openMigrated(t)
	for _, id := range []string{"t1", "t2"} {
		if err := ch.Write(context.Background(), writeBatch(id, "r-"+id, writeBase.Add(20*time.Minute), 100)); err != nil {
			t.Fatal(err)
		}
	}
	var n uint64
	err := adminDB(t).QueryRowContext(context.Background(),
		"SELECT count() FROM "+c.Database+".pod_usage FINAL WHERE tenant_id = 't1'").Scan(&n)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Errorf("t1 pod rows = %d, want 2", n)
	}
}

func TestWrite_SameReportIDTwoTenants(t *testing.T) {
	ch, c := openMigrated(t)
	for _, id := range []string{"t1", "t2"} {
		if err := ch.Write(context.Background(), writeBatch(id, "same-report", writeBase.Add(20*time.Minute), 100)); err != nil {
			t.Fatal(err)
		}
	}
	for _, id := range []string{"t1", "t2"} {
		var pods, logs uint64
		db := adminDB(t)
		if err := db.QueryRowContext(context.Background(),
			"SELECT count() FROM "+c.Database+".pod_usage WHERE tenant_id = ?", id).Scan(&pods); err != nil {
			t.Fatal(err)
		}
		if err := db.QueryRowContext(context.Background(),
			"SELECT count() FROM "+c.Database+".report_log WHERE tenant_id = ?", id).Scan(&logs); err != nil {
			t.Fatal(err)
		}
		if pods != 2 || logs != 1 {
			t.Errorf("%s: pod rows = %d, report_log rows = %d, want 2 and 1", id, pods, logs)
		}
	}
}

func TestWrite_Timeout(t *testing.T) {
	ch, _ := openMigrated(t)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	if err := ch.Write(ctx, writeBatch("t1", "r1", writeBase.Add(20*time.Minute), 100)); err == nil {
		t.Fatal("Write with an expired context returned nil")
	}
}
