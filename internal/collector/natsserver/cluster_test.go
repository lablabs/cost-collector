package natsserver

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/lablabs/cost-collector/internal/auth/authtest"
)

const (
	// clusterWait is the longest time the cluster test waits for a cluster state.
	clusterWait = 20 * time.Second
	// clusterPoll is the time between two checks of a cluster state.
	clusterPoll = 100 * time.Millisecond
	// clusterSize is the number of nodes in the cluster test.
	clusterSize = 3
)

// clusterNode is one node of the test cluster with its config and its callout service.
type clusterNode struct {
	cfg  Config
	e    *Embedded
	stop func() // Stops the callout service and the node.
}

// startClusterNode starts a node with cfg and runs one callout service on it that verifies tokens of iss.
// It retries Start once, because the route port from freePort can be taken for a short time.
func startClusterNode(t *testing.T, cfg Config, iss *authtest.Issuer) *clusterNode {
	t.Helper()
	e, err := Start(cfg, logr.Discard())
	if err != nil {
		time.Sleep(500 * time.Millisecond)
		if e, err = Start(cfg, logr.Discard()); err != nil {
			t.Fatalf("Start %s: %v", cfg.ServerName, err)
		}
	}
	issuer, err := ParseIssuerSeed(cfg.IssuerSeed, cfg.IssuerSeedFormat)
	if err != nil {
		e.Shutdown()
		t.Fatal(err)
	}
	co, err := e.ConnectCallout()
	if err != nil {
		e.Shutdown()
		t.Fatalf("ConnectCallout %s: %v", cfg.ServerName, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- RunCallout(ctx, co, issuer, iss.Verifier(t), logr.Discard()) }()

	n := &clusterNode{cfg: cfg, e: e}
	stopped := false
	n.stop = func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := <-done; err != nil {
			t.Errorf("RunCallout %s: %v", cfg.ServerName, err)
		}
		co.Close()
		e.Shutdown()
	}
	t.Cleanup(n.stop)
	return n
}

// leaderMetaInfo returns the JetStream meta cluster state that the meta leader sees, or nil if no node leads.
// Only the Raft leader tracks whether each peer is current, so the state of a follower is not used.
func leaderMetaInfo(nodes []*clusterNode) *server.MetaClusterInfo {
	for _, n := range nodes {
		if !n.e.srv.JetStreamIsLeader() {
			continue
		}
		jsz, err := n.e.srv.Jsz(nil)
		if err != nil || jsz == nil {
			return nil
		}
		return jsz.Meta
	}
	return nil
}

// waitFor calls cond every clusterPoll until it returns "" or clusterWait passes.
// cond returns the reason why the state is not reached yet.
func waitFor(t *testing.T, what string, cond func() string) {
	t.Helper()
	deadline := time.Now().Add(clusterWait)
	for {
		reason := cond()
		if reason == "" {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s not reached after %s: %s", what, clusterWait, reason)
		}
		time.Sleep(clusterPoll)
	}
}

// publishUntilAck publishes one message with msgID until JetStream acknowledges it.
// The stream can have no leader for a short time after a node stops, so the first attempts can fail.
// The message ID makes the retries safe: the stream stores the message only once.
func publishUntilAck(t *testing.T, js jetstream.JetStream, msgID string) {
	t.Helper()
	waitFor(t, "publish ack for "+msgID, func() string {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_, err := js.Publish(ctx, "cost.agent.v1.data.acme", []byte(msgID), jetstream.WithMsgID(msgID))
		if err != nil {
			return err.Error()
		}
		return ""
	})
}

// streamReplicasCurrent returns "" when stream info shows a leader and clusterSize-1 current replicas.
func streamReplicasCurrent(js jetstream.JetStream) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	s, err := js.Stream(ctx, StreamName)
	if err != nil {
		return err.Error()
	}
	info, err := s.Info(ctx)
	if err != nil {
		return err.Error()
	}
	if info.Config.Replicas != clusterSize {
		return fmt.Sprintf("config replicas = %d", info.Config.Replicas)
	}
	if info.Cluster == nil || info.Cluster.Leader == "" {
		return "stream has no leader"
	}
	// Cluster.Replicas lists the peers other than the leader.
	if len(info.Cluster.Replicas) != clusterSize-1 {
		return fmt.Sprintf("leader %s with %d replicas", info.Cluster.Leader, len(info.Cluster.Replicas))
	}
	for _, r := range info.Cluster.Replicas {
		if !r.Current || r.Offline {
			return fmt.Sprintf("replica %s: current=%t offline=%t", r.Name, r.Current, r.Offline)
		}
	}
	return ""
}

func TestThreeNodeCluster(t *testing.T) {
	if testing.Short() {
		t.Skip("starts a 3-node cluster; skipped in -short mode")
	}
	seed := testConfig(t).IssuerSeed
	iss := authtest.NewIssuer(t, "ES256")
	routes := make([]string, clusterSize)
	ports := make([]int, clusterSize)
	for i := range ports {
		ports[i] = freePort(t)
		routes[i] = fmt.Sprintf("nats://127.0.0.1:%d", ports[i])
	}
	nodes := make([]*clusterNode, clusterSize)
	for i := range nodes {
		nodes[i] = startClusterNode(t, Config{
			Public:         true,
			ServerName:     fmt.Sprintf("node-%d", i+1),
			ClientListen:   "127.0.0.1:-1",
			ClusterName:    "cost",
			ClusterListen:  fmt.Sprintf("127.0.0.1:%d", ports[i]),
			Routes:         routes,
			StoreDir:       t.TempDir(),
			StreamReplicas: clusterSize,
			IssuerSeed:     seed,
		}, iss)
	}

	waitFor(t, "meta leader", func() string {
		for _, n := range nodes {
			if n.e.srv.JetStreamIsLeader() {
				return ""
			}
		}
		return "no node is the JetStream meta leader"
	})

	// The collector and the agent connect to node 1, which runs for the whole test.
	cc, err := nodes[0].e.ConnectCollector()
	if err != nil {
		t.Fatalf("ConnectCollector: %v", err)
	}
	t.Cleanup(cc.Close)
	collectorJS, err := jetstream.New(cc)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), clusterWait)
	defer cancel()
	if _, err := WaitForStream(ctx, collectorJS, clusterSize, 500*time.Millisecond, logr.Discard()); err != nil {
		t.Fatalf("EnsureStream with %d replicas: %v", clusterSize, err)
	}

	tok := iss.AgentToken(t, "acme", time.Now().Add(24*time.Hour))
	ac, err := nats.Connect(nodes[0].e.ClientURL(), nats.Token(tok), nats.Timeout(5*time.Second),
		nats.CustomInboxPrefix("_INBOX.acme"))
	if err != nil {
		t.Fatalf("agent connect to node 1: %v", err)
	}
	t.Cleanup(ac.Close)
	agentJS, err := jetstream.New(ac)
	if err != nil {
		t.Fatal(err)
	}
	publishUntilAck(t, agentJS, "m1")

	// Two of three nodes keep the quorum, so publishing still works without node 3.
	nodes[2].stop()
	publishUntilAck(t, agentJS, "m2")

	// Node 3 restarts with the same name and store dir and rejoins the cluster.
	nodes[2] = startClusterNode(t, nodes[2].cfg, iss)
	waitFor(t, "meta cluster of 3 with node 3 current", func() string {
		meta := leaderMetaInfo(nodes)
		if meta == nil {
			return "no meta leader"
		}
		if meta.Size != clusterSize || meta.Leader == "" {
			return fmt.Sprintf("meta size=%d leader=%q", meta.Size, meta.Leader)
		}
		for _, p := range meta.Replicas {
			if !p.Current || p.Offline {
				return fmt.Sprintf("meta peer %s: current=%t offline=%t", p.Name, p.Current, p.Offline)
			}
		}
		return ""
	})
	waitFor(t, "stream with 3 current replicas", func() string { return streamReplicasCurrent(collectorJS) })

	info := streamInfo(t, collectorJS)
	if info.State.Msgs != 2 {
		t.Errorf("stream messages = %d, want 2", info.State.Msgs)
	}
}
