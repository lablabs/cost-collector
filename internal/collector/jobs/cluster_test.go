package jobs

import (
	"fmt"
	"net"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
)

// clusterSize is the number of nodes in the cluster test.
const clusterSize = 3

// freePort returns a TCP port that is free at the time of the call.
func freePort(t *testing.T) int {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

// startCluster starts clusterSize in-process JetStream servers clustered with routes and returns one client per node.
func startCluster(t *testing.T) []jetstream.JetStream {
	t.Helper()
	ports := make([]int, clusterSize)
	routes := ""
	for i := range ports {
		ports[i] = freePort(t)
		if i > 0 {
			routes += ","
		}
		routes += fmt.Sprintf("nats://127.0.0.1:%d", ports[i])
	}
	servers := make([]*server.Server, clusterSize)
	for i := range servers {
		srv, err := server.NewServer(&server.Options{
			ServerName: fmt.Sprintf("node-%d", i+1),
			Host:       "127.0.0.1",
			Port:       server.RANDOM_PORT,
			JetStream:  true,
			StoreDir:   t.TempDir(),
			NoLog:      true,
			NoSigs:     true,
			Cluster:    server.ClusterOpts{Name: "jobs", Host: "127.0.0.1", Port: ports[i]},
			Routes:     server.RoutesFromStr(routes),
		})
		if err != nil {
			t.Fatal(err)
		}
		go srv.Start()
		t.Cleanup(func() { srv.Shutdown(); srv.WaitForShutdown() })
		servers[i] = srv
	}
	clients := make([]jetstream.JetStream, clusterSize)
	for i, srv := range servers {
		if !srv.ReadyForConnections(10 * time.Second) {
			t.Fatalf("node %d not ready", i+1)
		}
		nc, err := nats.Connect("", nats.InProcessServer(srv))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(nc.Close)
		if clients[i], err = jetstream.New(nc); err != nil {
			t.Fatal(err)
		}
	}
	return clients
}

func TestRunnerClusterOneRunPerTrigger(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a 3-node cluster; skipped in -short mode")
	}
	clients := startCluster(t)
	w := watchTriggers(t, clients[0], clusterSize)
	cfg := testConfig()
	cfg.Replicas = clusterSize
	jobs := make([]*fakeJob, clusterSize)
	runners := make([]*runningRunner, clusterSize)
	for i, js := range clients {
		jobs[i] = &fakeJob{name: "trio"}
		runners[i] = startRunner(t, js, cfg, []Schedule{{Job: jobs[i], Cron: "@every 2s"}})
	}
	for _, rr := range runners {
		waitUntil(t, 20*time.Second, "runner ready", rr.r.Ready)
	}
	time.Sleep(7 * time.Second)
	for _, rr := range runners {
		rr.stop(t)
	}
	assertOneRunPerTrigger(t, w, jobs, 2)
}
