//go:build clickhouse

package costs

import (
	"context"
	"fmt"
	"math"
	"testing"
	"time"

	ch "github.com/ClickHouse/clickhouse-go/v2"
	"github.com/ClickHouse/clickhouse-go/v2/lib/driver"
	"github.com/go-logr/logr/testr"

	"github.com/lablabs/cost-collector/internal/collector/store"
)

const zoneLabel = "topology.k8s.aws/zone-id"

// newTestStore runs the goose migrations on a new database and returns a store on it.
// The store uses a user with INSERT and SELECT only, like the serve user in production.
func newTestStore(t *testing.T) (*Store, string) {
	t.Helper()
	ctx := context.Background()
	db := testDatabase(t)
	admin := store.Config{Protocol: ch.Native, Addr: adminAddr, Database: db, Username: adminUser, Password: adminPassword}
	m, err := store.NewMigrator(ctx, admin, testr.New(t))
	if err != nil {
		t.Fatalf("NewMigrator: %v", err)
	}
	if _, err := m.Up(ctx); err != nil {
		t.Fatalf("Up: %v", err)
	}
	_ = m.Close()

	user := "u_" + db
	adminExec(t,
		"CREATE USER "+user+" IDENTIFIED WITH sha256_password BY 'pw'",
		"GRANT INSERT, SELECT ON "+db+".* TO "+user,
	)
	t.Cleanup(func() { adminExec(t, "DROP USER IF EXISTS "+user, "DROP DATABASE IF EXISTS "+db) })

	s := New(store.Config{Protocol: ch.Native, Addr: adminAddr, Database: db, Username: user, Password: "pw"}, testr.New(t))
	t.Cleanup(func() { _ = s.Close() })
	return s, db
}

// at parses a UTC time in the form "2006-01-02 15:04".
func at(t *testing.T, s string) time.Time {
	t.Helper()
	v, err := time.ParseInLocation("2006-01-02 15:04", s, time.UTC)
	if err != nil {
		t.Fatal(err)
	}
	return v
}

// chTime formats a time as a ClickHouse DateTime literal.
func chTime(v time.Time) string { return v.UTC().Format("2006-01-02 15:04:05") }

// chMilli formats a time as a ClickHouse DateTime64(3) literal.
func chMilli(v time.Time) string { return v.UTC().Format("2006-01-02 15:04:05.000") }

// usage is one node_usage row of a test.
type usage struct {
	uid          string
	capacityType string
	zoneID       string
	instanceType string
	start        time.Time
	runSeconds   uint32
}

// seedUsage inserts node_usage rows with a 15-minute window, tenant t1 and cluster c1 in eu-west-1.
func seedUsage(t *testing.T, db string, rows ...usage) {
	t.Helper()
	for _, r := range rows {
		labels := "map()"
		if r.zoneID != "" {
			labels = fmt.Sprintf("map('%s', '%s')", zoneLabel, r.zoneID)
		}
		adminExec(t, fmt.Sprintf(`INSERT INTO %s.node_usage
			(tenant_id, cluster_id, window_start, window_end, node_uid, node_name, region, instance_type, capacity_type, labels, run_seconds, computed_at)
			VALUES ('t1', 'c1', '%s', '%s', '%s', 'name-%s', 'eu-west-1', '%s', '%s', %s, %d, '%s')`,
			db, chTime(r.start), chTime(r.start.Add(15*time.Minute)), r.uid, r.uid, r.instanceType, r.capacityType, labels, r.runSeconds, chTime(r.start)))
	}
}

// seedSpot inserts one Linux/UNIX spot price in eu-west-1.
func seedSpot(t *testing.T, db, azID, instanceType string, ts time.Time, price string) {
	t.Helper()
	adminExec(t, fmt.Sprintf(`INSERT INTO %s.ec2_spot_prices VALUES ('eu-west-1', '%s', '%s', 'Linux/UNIX', '%s', %s, now64(3))`,
		db, azID, instanceType, chMilli(ts), price))
}

// seedOnDemand inserts one Linux, Shared on-demand price in eu-west-1.
func seedOnDemand(t *testing.T, db, instanceType string, effectiveFrom time.Time, price string) {
	t.Helper()
	adminExec(t, fmt.Sprintf(`INSERT INTO %s.ec2_ondemand_prices VALUES ('eu-west-1', '%s', 'Linux', 'Shared', '%s', '%s', %s, 'sku', now64(3))`,
		db, instanceType, effectiveFrom.Format("20060102"), chTime(effectiveFrom), price))
}

// costRow is the part of a node_cost row that the tests check.
type costRow struct {
	source string
	price  float64
	cost   float64
	run    uint32
}

// readCost returns the node_cost row of the node n1 and the window from node_cost FINAL. It fails when the row count is not one.
func readCost(t *testing.T, s *Store, db string, start time.Time) costRow {
	t.Helper()
	ctx := context.Background()
	rows, err := testConn(t, s).Query(ctx, fmt.Sprintf(`SELECT price_source, toFloat64(price_per_hour), toFloat64(cost), run_seconds
		FROM %s.node_cost FINAL WHERE node_uid = 'n1' AND window_start = '%s'`, db, chTime(start)))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var out []costRow
	for rows.Next() {
		var r costRow
		if err := rows.Scan(&r.source, &r.price, &r.cost, &r.run); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(out) != 1 {
		t.Fatalf("node_cost rows for n1 at %s = %d, want 1", start, len(out))
	}
	return out[0]
}

// wantCost checks the price source, the price and the cost of a row.
func wantCost(t *testing.T, got costRow, source string, price, cost float64) {
	t.Helper()
	if got.source != source || math.Abs(got.price-price) > 1e-9 || math.Abs(got.cost-cost) > 1e-9 {
		t.Fatalf("got source=%s price=%v cost=%v, want source=%s price=%v cost=%v", got.source, got.price, got.cost, source, price, cost)
	}
}

// compute runs ComputeNodeCost for one day around the window and returns the row count.
func compute(t *testing.T, s *Store, day time.Time, computedAt time.Time) int64 {
	t.Helper()
	n, err := s.ComputeNodeCost(context.Background(), day, day.Add(24*time.Hour), computedAt)
	if err != nil {
		t.Fatalf("ComputeNodeCost: %v", err)
	}
	return n
}

func TestComputeNodeCost(t *testing.T) {
	day := time.Date(2026, 12, 6, 0, 0, 0, 0, time.UTC)
	win := at(t, "2026-12-06 10:00")
	computedAt := time.Date(2026, 12, 6, 10, 20, 0, 123e6, time.UTC)

	t.Run("spot_asof", func(t *testing.T) {
		s, db := newTestStore(t)
		seedUsage(t, db, usage{uid: "n1", capacityType: "spot", zoneID: "euw1-az1", instanceType: "c5.large", start: win, runSeconds: 900})
		seedSpot(t, db, "euw1-az1", "c5.large", at(t, "2026-12-06 08:00"), "0.0400")
		seedSpot(t, db, "euw1-az1", "c5.large", at(t, "2026-12-06 11:00"), "0.0500")
		if n := compute(t, s, day, computedAt); n != 1 {
			t.Fatalf("rows = %d, want 1", n)
		}
		got := readCost(t, s, db, win)
		wantCost(t, got, "spot", 0.04, 0.01)
		if got.run != 900 {
			t.Fatalf("run_seconds = %d, want 900", got.run)
		}
	})

	t.Run("spot_old_price", func(t *testing.T) {
		s, db := newTestStore(t)
		seedUsage(t, db, usage{uid: "n1", capacityType: "spot", zoneID: "euw1-az1", instanceType: "c5.large", start: win, runSeconds: 900})
		seedSpot(t, db, "euw1-az1", "c5.large", win.Add(-72*time.Hour), "0.0400")
		compute(t, s, day, computedAt)
		wantCost(t, readCost(t, s, db, win), "spot", 0.04, 0.01)
	})

	t.Run("spot_no_price_fallback", func(t *testing.T) {
		s, db := newTestStore(t)
		seedUsage(t, db, usage{uid: "n1", capacityType: "spot", zoneID: "euw1-az1", instanceType: "c5.large", start: win, runSeconds: 900})
		seedSpot(t, db, "euw1-az2", "c5.large", at(t, "2026-12-06 08:00"), "0.0400") // other AZ ID
		seedSpot(t, db, "euw1-az1", "m5.large", at(t, "2026-12-06 08:00"), "0.0400") // other instance type
		seedOnDemand(t, db, "c5.large", at(t, "2026-12-01 00:00"), "0.096")
		compute(t, s, day, computedAt)
		wantCost(t, readCost(t, s, db, win), "ondemand_fallback", 0.096, 0.024)
	})

	t.Run("spot_no_zone_label", func(t *testing.T) {
		s, db := newTestStore(t)
		seedUsage(t, db, usage{uid: "n1", capacityType: "spot", instanceType: "c5.large", start: win, runSeconds: 900})
		seedSpot(t, db, "", "c5.large", at(t, "2026-12-06 08:00"), "0.0400")
		seedOnDemand(t, db, "c5.large", at(t, "2026-12-01 00:00"), "0.096")
		compute(t, s, day, computedAt)
		wantCost(t, readCost(t, s, db, win), "ondemand_fallback", 0.096, 0.024)
	})

	t.Run("ondemand_asof", func(t *testing.T) {
		s, db := newTestStore(t)
		w4, w6 := at(t, "2026-12-04 10:00"), at(t, "2026-12-06 10:00")
		seedUsage(t, db,
			usage{uid: "n1", capacityType: "on-demand", instanceType: "m5.large", start: w4, runSeconds: 900},
			usage{uid: "n1", capacityType: "on-demand", instanceType: "m5.large", start: w6, runSeconds: 900},
		)
		seedOnDemand(t, db, "m5.large", at(t, "2026-12-01 00:00"), "0.10")
		seedOnDemand(t, db, "m5.large", at(t, "2026-12-05 00:00"), "0.12")
		if n, err := s.ComputeNodeCost(context.Background(), w4, w6.Add(time.Hour), computedAt); err != nil || n != 2 {
			t.Fatalf("ComputeNodeCost = %d, %v; want 2, nil", n, err)
		}
		wantCost(t, readCost(t, s, db, w4), "ondemand", 0.10, 0.025)
		wantCost(t, readCost(t, s, db, w6), "ondemand", 0.12, 0.03)
	})

	t.Run("ondemand_before_first_publication", func(t *testing.T) {
		s, db := newTestStore(t)
		seedUsage(t, db, usage{uid: "n1", capacityType: "on-demand", instanceType: "m5.large", start: win, runSeconds: 900})
		seedOnDemand(t, db, "m5.large", at(t, "2026-12-10 00:00"), "0.10")
		seedOnDemand(t, db, "m5.large", at(t, "2026-12-20 00:00"), "0.12")
		compute(t, s, day, computedAt)
		wantCost(t, readCost(t, s, db, win), "ondemand", 0.10, 0.025)
	})

	t.Run("unpriced", func(t *testing.T) {
		s, db := newTestStore(t)
		seedUsage(t, db, usage{uid: "n1", capacityType: "on-demand", instanceType: "x9.huge", start: win, runSeconds: 900})
		seedOnDemand(t, db, "m5.large", at(t, "2026-12-01 00:00"), "0.10")
		compute(t, s, day, computedAt)
		wantCost(t, readCost(t, s, db, win), "unpriced", 0, 0)
	})

	t.Run("partial_run", func(t *testing.T) {
		s, db := newTestStore(t)
		seedUsage(t, db, usage{uid: "n1", capacityType: "on-demand", instanceType: "m5.large", start: win, runSeconds: 450})
		seedOnDemand(t, db, "m5.large", at(t, "2026-12-01 00:00"), "1.0")
		compute(t, s, day, computedAt)
		got := readCost(t, s, db, win)
		wantCost(t, got, "ondemand", 1.0, 0.125)
		if got.run != 450 {
			t.Fatalf("run_seconds = %d, want 450", got.run)
		}
	})

	t.Run("rerun_replaces", func(t *testing.T) {
		s, db := newTestStore(t)
		seedUsage(t, db, usage{uid: "n1", capacityType: "on-demand", instanceType: "m5.large", start: win, runSeconds: 900})
		seedOnDemand(t, db, "m5.large", at(t, "2026-12-01 00:00"), "0.10")
		compute(t, s, day, computedAt)
		seedOnDemand(t, db, "m5.large", at(t, "2026-12-03 00:00"), "0.20")
		compute(t, s, day, computedAt.Add(15*time.Minute))
		wantCost(t, readCost(t, s, db, win), "ondemand", 0.20, 0.05)
	})

	t.Run("only_range", func(t *testing.T) {
		s, db := newTestStore(t)
		before, last, after := win.Add(-15*time.Minute), win.Add(45*time.Minute), win.Add(time.Hour)
		seedUsage(t, db,
			usage{uid: "n1", capacityType: "on-demand", instanceType: "m5.large", start: before, runSeconds: 900},
			usage{uid: "n1", capacityType: "on-demand", instanceType: "m5.large", start: win, runSeconds: 900},
			usage{uid: "n1", capacityType: "on-demand", instanceType: "m5.large", start: last, runSeconds: 900},
			usage{uid: "n1", capacityType: "on-demand", instanceType: "m5.large", start: after, runSeconds: 900},
		)
		seedOnDemand(t, db, "m5.large", at(t, "2026-12-01 00:00"), "0.10")
		n, err := s.ComputeNodeCost(context.Background(), win, after, computedAt)
		if err != nil || n != 2 {
			t.Fatalf("ComputeNodeCost = %d, %v; want 2, nil", n, err)
		}
		var total uint64
		if err := testConn(t, s).QueryRow(context.Background(), "SELECT count() FROM "+db+".node_cost").Scan(&total); err != nil {
			t.Fatal(err)
		}
		if total != 2 {
			t.Fatalf("node_cost rows = %d, want 2", total)
		}
		readCost(t, s, db, win)
		readCost(t, s, db, last)
	})

	t.Run("marks", func(t *testing.T) {
		s, db := newTestStore(t)
		ctx := context.Background()

		if _, ok, err := s.LastComputedAt(ctx); err != nil || ok {
			t.Fatalf("LastComputedAt on empty table: ok=%v err=%v, want false, nil", ok, err)
		}
		if _, ok, err := s.EarliestComputed(ctx); err != nil || ok {
			t.Fatalf("EarliestComputed on empty table: ok=%v err=%v, want false, nil", ok, err)
		}
		if _, ok, err := s.EarliestUsage(ctx); err != nil || ok {
			t.Fatalf("EarliestUsage on empty table: ok=%v err=%v, want false, nil", ok, err)
		}
		if _, _, ok, err := s.WindowsReceivedSince(ctx, win); err != nil || ok {
			t.Fatalf("WindowsReceivedSince on empty table: ok=%v err=%v, want false, nil", ok, err)
		}

		seedUsage(t, db,
			usage{uid: "n1", capacityType: "on-demand", instanceType: "m5.large", start: win, runSeconds: 900},
			usage{uid: "n1", capacityType: "on-demand", instanceType: "m5.large", start: at(t, "2026-12-05 23:45"), runSeconds: 900},
		)
		compute(t, s, day, computedAt)
		last, ok, err := s.LastComputedAt(ctx)
		if err != nil || !ok || !last.Equal(computedAt) {
			t.Fatalf("LastComputedAt = %v, %v, %v; want %v, true, nil", last, ok, err, computedAt)
		}
		first, ok, err := s.EarliestUsage(ctx)
		if want := at(t, "2026-12-05 23:45"); err != nil || !ok || !first.Equal(want) {
			t.Fatalf("EarliestUsage = %v, %v, %v; want %v, true, nil", first, ok, err, want)
		}

		if got, ok, err := s.EarliestComputed(ctx); err != nil || !ok || !got.Equal(win) {
			t.Fatalf("EarliestComputed = %v, %v, %v; want %v, true, nil", got, ok, err, win)
		}

		since := at(t, "2026-12-06 12:00")
		for _, r := range []struct {
			start, received time.Time
			minutes         int
		}{
			{at(t, "2026-12-06 08:00"), since, 15},                             // received at the mark: not after it
			{at(t, "2026-12-06 09:00"), since.Add(time.Second), 15},            // late report of an old window
			{at(t, "2026-12-06 11:00"), since.Add(time.Minute), 30},            // a cluster with a 30-minute window
			{at(t, "2026-12-06 10:00"), since.Add(-time.Hour), 15},             // received before the mark
			{at(t, "2026-12-06 10:30"), since.Add(500 * time.Millisecond), 15}, // sub-second received_at after the mark
		} {
			adminExec(t, fmt.Sprintf(`INSERT INTO %s.report_log (tenant_id, cluster_id, report_id, window_start, window_end, received_at)
				VALUES ('t1', 'c1', 'r', '%s', '%s', '%s')`,
				db, chTime(r.start), chTime(r.start.Add(time.Duration(r.minutes)*time.Minute)), chMilli(r.received)))
		}
		from, to, ok, err := s.WindowsReceivedSince(ctx, since)
		if err != nil || !ok {
			t.Fatalf("WindowsReceivedSince: ok=%v err=%v", ok, err)
		}
		if want := at(t, "2026-12-06 09:00"); !from.Equal(want) {
			t.Fatalf("from = %v, want %v", from, want)
		}
		if want := at(t, "2026-12-06 11:30"); !to.Equal(want) {
			t.Fatalf("to = %v, want %v", to, want)
		}
	})
}

// testConn returns the connection of the store; it connects when needed.
func testConn(t *testing.T, s *Store) driver.Conn {
	t.Helper()
	conn, err := s.ready(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return conn
}
