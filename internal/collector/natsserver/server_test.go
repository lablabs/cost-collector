package natsserver

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"
)

// testConfig returns a single-node Config with a random client port and a temporary store.
func testConfig(t *testing.T) Config {
	t.Helper()
	kp, err := nkeys.CreateAccount()
	if err != nil {
		t.Fatal(err)
	}
	seed, err := kp.Seed()
	if err != nil {
		t.Fatal(err)
	}
	return Config{
		Public:         true,
		ServerName:     "test-0",
		ClientListen:   "127.0.0.1:-1",
		StoreDir:       t.TempDir(),
		StreamReplicas: 1,
		IssuerSeed:     seed,
	}
}

// startTest starts an embedded server and shuts it down at the end of the test.
func startTest(t *testing.T) *Embedded {
	t.Helper()
	e, err := Start(testConfig(t), logr.Discard())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(e.Shutdown)
	return e
}

func TestParseIssuerSeed(t *testing.T) {
	acc, _ := nkeys.CreateAccount()
	accSeed, _ := acc.Seed()
	accPub, _ := acc.PublicKey()
	user, _ := nkeys.CreateUser()
	userSeed, _ := user.Seed()

	kp, err := ParseIssuerSeed(append(append([]byte{}, accSeed...), '\n'), SeedFormatNKey)
	if err != nil {
		t.Fatalf("account seed: %v", err)
	}
	if pub, _ := kp.PublicKey(); pub != accPub {
		t.Errorf("public key = %q, want %q", pub, accPub)
	}
	if _, err := ParseIssuerSeed(userSeed, SeedFormatNKey); err == nil {
		t.Error("user seed: want error")
	}
	if _, err := ParseIssuerSeed([]byte("garbage"), SeedFormatNKey); err == nil {
		t.Error("garbage: want error")
	}
}

func TestParseIssuerSeedDerivesFromRandomSecret(t *testing.T) {
	secret := []byte("0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c4b5a69788796a5b4c3d2e1f0")

	kp, err := ParseIssuerSeed(secret, SeedFormatSecret)
	if err != nil {
		t.Fatalf("random secret: %v", err)
	}
	seed, _ := kp.Seed()
	if prefix, _, err := nkeys.DecodeSeed(seed); err != nil || prefix != nkeys.PrefixByteAccount {
		t.Fatalf("derived seed is not an account seed: prefix %v, err %v", prefix, err)
	}
	pub, _ := kp.PublicKey()
	// Fixed vector, checked against an independent HKDF-SHA256 + Ed25519 + NKey encoding.
	// A change of the derivation changes the account key of every install.
	if want := "AD7SMMJRUGZYFS4UNIZKT5PHLHSDS46XFEUX5X6SEFMC334ZZD4ZFOAS"; pub != want {
		t.Errorf("public key = %q, want %q", pub, want)
	}

	again, err := ParseIssuerSeed(append(append([]byte{}, secret...), '\n'), SeedFormatSecret)
	if err != nil {
		t.Fatalf("random secret with newline: %v", err)
	}
	if p, _ := again.PublicKey(); p != pub {
		t.Errorf("trailing newline changed the key: %q, want %q", p, pub)
	}

	other, err := ParseIssuerSeed([]byte(strings.Repeat("a", 64)), SeedFormatSecret)
	if err != nil {
		t.Fatalf("other secret: %v", err)
	}
	if p, _ := other.PublicKey(); p == pub {
		t.Error("two secrets gave the same key")
	}
}

func TestParseIssuerSeedRejects(t *testing.T) {
	acc, _ := nkeys.CreateAccount()
	accSeed, _ := acc.Seed()
	// Change one character in the middle: the CRC16 of the seed always catches it. The last character
	// is no good: it holds 2 padding bits, so some changes decode to the same seed.
	broken := append([]byte{}, accSeed...)
	if broken[20] == 'A' {
		broken[20] = 'B'
	} else {
		broken[20] = 'A'
	}

	for _, tc := range []struct {
		name   string
		in     []byte
		format SeedFormat
	}{
		{"nkey: random secret", []byte(strings.Repeat("a", 64)), SeedFormatNKey},
		{"nkey: broken account seed", broken, SeedFormatNKey},
		{"nkey: truncated seed", accSeed[:len(accSeed)-2], SeedFormatNKey},
		{"secret: short", []byte(strings.Repeat("a", 31)), SeedFormatSecret},
		{"secret: whitespace only", []byte(" \n"), SeedFormatSecret},
		{"unknown format", accSeed, SeedFormat("pem")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ParseIssuerSeed(tc.in, tc.format); err == nil {
				t.Error("want error")
			}
		})
	}
}

func TestParseIssuerSeedEmptyFormatIsNKey(t *testing.T) {
	acc, _ := nkeys.CreateAccount()
	accSeed, _ := acc.Seed()
	if _, err := ParseIssuerSeed(accSeed, ""); err != nil {
		t.Errorf("account seed with empty format: %v", err)
	}
	if _, err := ParseIssuerSeed([]byte(strings.Repeat("a", 64)), ""); err == nil {
		t.Error("random secret with empty format: want error")
	}
}

func TestStartWithRandomSecret(t *testing.T) {
	cfg := testConfig(t)
	cfg.IssuerSeed = []byte(strings.Repeat("5e", 32) + "\n")
	cfg.IssuerSeedFormat = SeedFormatSecret
	e, err := Start(cfg, logr.Discard())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(e.Shutdown)
	kp, _ := ParseIssuerSeed(cfg.IssuerSeed, SeedFormatSecret)
	if pub, _ := kp.PublicKey(); e.IssuerPublicKey() != pub {
		t.Errorf("IssuerPublicKey = %q, want %q", e.IssuerPublicKey(), pub)
	}
}

func TestStartRejectsBadSeed(t *testing.T) {
	cfg := testConfig(t)
	cfg.IssuerSeed = []byte("garbage")
	if e, err := Start(cfg, logr.Discard()); err == nil {
		e.Shutdown()
		t.Fatal("want error for a bad issuer seed")
	}
}

func TestStartSingleNode(t *testing.T) {
	cfg := testConfig(t)
	e, err := Start(cfg, logr.Discard())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}

	kp, _ := ParseIssuerSeed(cfg.IssuerSeed, SeedFormatNKey)
	if pub, _ := kp.PublicKey(); e.IssuerPublicKey() != pub {
		t.Errorf("IssuerPublicKey = %q, want %q", e.IssuerPublicKey(), pub)
	}
	if e.ClientURL() == "" {
		t.Error("ClientURL is empty")
	}

	// The collector user bypasses the callout, so it connects with no callout service running.
	nc, err := e.ConnectCollector()
	if err != nil {
		t.Fatalf("ConnectCollector: %v", err)
	}
	defer nc.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := js.AccountInfo(ctx); err != nil {
		t.Fatalf("AccountInfo (JetStream in COST): %v", err)
	}

	co, err := e.ConnectCallout()
	if err != nil {
		t.Fatalf("ConnectCallout: %v", err)
	}
	co.Close()

	e.Shutdown()
	e.Shutdown() // Shutdown is idempotent.
}

func TestAnonymousConnectWithoutCallout(t *testing.T) {
	e := startTest(t)
	nc, err := nats.Connect(e.ClientURL(), nats.Token("x"), nats.Timeout(2*time.Second),
		nats.NoReconnect(), nats.RetryOnFailedConnect(false))
	if err == nil {
		nc.Close()
		t.Fatal("want error: no callout service answers")
	}
	if !isTimeoutOrAuth(err) {
		t.Fatalf("want a timeout or authorization error, got %v", err)
	}
}

// isTimeoutOrAuth reports whether err is a network timeout or a NATS authorization error.
func isTimeoutOrAuth(err error) bool {
	var ne net.Error
	return errors.Is(err, nats.ErrAuthorization) || errors.Is(err, os.ErrDeadlineExceeded) ||
		(errors.As(err, &ne) && ne.Timeout()) || strings.Contains(err.Error(), "Authorization Violation")
}

func TestCollectorWrongPasswordFailsAtOnce(t *testing.T) {
	e := startTest(t)
	start := time.Now()
	nc, err := nats.Connect(e.ClientURL(), nats.UserInfo(userCollector, "wrong"), nats.Timeout(5*time.Second))
	if err == nil {
		nc.Close()
		t.Fatal("want error for a wrong password")
	}
	if !isTimeoutOrAuth(err) {
		t.Fatalf("want an authorization error, got %v", err)
	}
	if d := time.Since(start); d > time.Second {
		t.Fatalf("login failed after %s; a bypass user must not wait for the callout", d)
	}
}

func TestStaticUsersOnlyInProcess(t *testing.T) {
	e := startTest(t)
	for _, u := range []string{userCallout, userCollector} {
		nc, err := nats.Connect(e.ClientURL(), nats.UserInfo(u, e.passwords[u]), nats.Timeout(5*time.Second))
		if err == nil {
			nc.Close()
			t.Errorf("user %s: TCP login with the real password must fail", u)
		}
	}
	nc, err := e.ConnectCollector()
	if err != nil {
		t.Fatalf("in-process ConnectCollector: %v", err)
	}
	defer nc.Close()
	js, _ := jetstream.New(nc)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := js.AccountInfo(ctx); err != nil {
		t.Fatalf("AccountInfo: %v", err)
	}
}

func TestRestartKeepsStream(t *testing.T) {
	cfg := testConfig(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	e, err := Start(cfg, logr.Discard())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	nc, err := e.ConnectCollector()
	if err != nil {
		t.Fatal(err)
	}
	js, _ := jetstream.New(nc)
	if _, err := js.CreateStream(ctx, jetstream.StreamConfig{Name: "T", Subjects: []string{"cost.agent.v1.>"}}); err != nil {
		t.Fatalf("CreateStream: %v", err)
	}
	if _, err := js.Publish(ctx, "cost.agent.v1.data.a", []byte("x")); err != nil {
		t.Fatalf("Publish: %v", err)
	}
	nc.Close()
	e.Shutdown()

	e2, err := Start(cfg, logr.Discard())
	if err != nil {
		t.Fatalf("second Start: %v", err)
	}
	defer e2.Shutdown()
	nc2, err := e2.ConnectCollector()
	if err != nil {
		t.Fatal(err)
	}
	defer nc2.Close()
	js2, _ := jetstream.New(nc2)
	s, err := js2.Stream(ctx, "T")
	if err != nil {
		t.Fatalf("Stream after restart: %v", err)
	}
	info, err := s.Info(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if info.State.Msgs != 1 {
		t.Fatalf("messages after restart = %d, want 1", info.State.Msgs)
	}
}

func TestStartReturnsFatalPromptly(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	cfg := testConfig(t)
	cfg.ClientListen = l.Addr().String() // The port is in use, so the server fails at start.

	start := time.Now()
	e, err := Start(cfg, logr.Discard())
	if err == nil {
		e.Shutdown()
		t.Fatal("want error for a client port in use")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Start returned after %s, want < 2s", d)
	}
	if !strings.Contains(err.Error(), "listening") {
		t.Errorf("error %q does not name the fatal cause", err)
	}
}

func TestFatalAfterStart(t *testing.T) {
	e := startTest(t)
	select {
	case msg := <-e.Fatal():
		t.Fatalf("Fatal() fired before any fatal error: %q", msg)
	default:
	}
	e.logger.Fatalf("disk %s", "full")
	select {
	case msg := <-e.Fatal():
		if msg != "disk full" {
			t.Fatalf("Fatal() = %q, want %q", msg, "disk full")
		}
	case <-time.After(time.Second):
		t.Fatal("Fatal() did not fire after Fatalf")
	}
}

func TestStartRejectsClusterWithoutRoutes(t *testing.T) {
	cfg := testConfig(t)
	cfg.ClusterName = "cost"
	cfg.ClusterListen = "127.0.0.1:-1"
	start := time.Now()
	e, err := Start(cfg, logr.Discard())
	if err == nil {
		e.Shutdown()
		t.Fatal("want error for a cluster without routes")
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("Start returned after %s, want < 2s", d)
	}
	if !strings.Contains(err.Error(), "routes") {
		t.Errorf("error %q does not name the routes", err)
	}
}

func TestBuildOptionsRejectsBadRoutes(t *testing.T) {
	for _, r := range []string{"http://h:6222", "nats://:6222", "nats://u:p@h:6222", "::bad",
		"nats://u:secret@h:6222", "http://u:secret@h:6222", "nats://u:secret@h:bad port"} {
		cfg := testConfig(t)
		cfg.ClusterName = "cost"
		cfg.ClusterListen = "127.0.0.1:-1"
		cfg.Routes = []string{r}
		_, _, _, err := buildOptions(cfg)
		if err == nil {
			t.Errorf("route %q: want error", r)
			continue
		}
		if strings.Contains(err.Error(), "secret") {
			t.Errorf("route %q: error %q contains the password", r, err)
		}
	}
}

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

// startPair starts two clustered nodes; the second node uses seedB. It returns both nodes.
func startPair(t *testing.T, seedA, seedB []byte, log logr.Logger) (*Embedded, *Embedded) {
	t.Helper()
	return startPairMode(t, seedA, seedB, true, log)
}

// startPairMode is startPair with a choice of public or private nodes.
func startPairMode(t *testing.T, seedA, seedB []byte, public bool, log logr.Logger) (*Embedded, *Embedded) {
	t.Helper()
	pa, pb := freePort(t), freePort(t)
	routes := []string{fmt.Sprintf("nats://127.0.0.1:%d", pa), fmt.Sprintf("nats://127.0.0.1:%d", pb)}
	nodes := make([]*Embedded, 2)
	for i, n := range []struct {
		port int
		seed []byte
	}{{pa, seedA}, {pb, seedB}} {
		cfg := testConfig(t)
		cfg.Public = public
		cfg.ServerName = fmt.Sprintf("node-%d", i)
		cfg.ClusterName = "cost"
		cfg.ClusterListen = fmt.Sprintf("127.0.0.1:%d", n.port)
		cfg.Routes = routes
		cfg.IssuerSeed = n.seed
		e, err := Start(cfg, log)
		if err != nil {
			t.Fatalf("Start node %d: %v", i, err)
		}
		t.Cleanup(e.Shutdown)
		nodes[i] = e
	}
	return nodes[0], nodes[1]
}

func TestClusterRoutesNeedSameSeed(t *testing.T) {
	seed := testConfig(t).IssuerSeed
	var mu sync.Mutex
	var lines []string
	log := funcr.New(func(p, a string) { mu.Lock(); lines = append(lines, p+" "+a); mu.Unlock() },
		funcr.Options{Verbosity: 2})

	a, b := startPair(t, seed, seed, log)
	deadline := time.Now().Add(5 * time.Second)
	for a.srv.NumRoutes() == 0 || b.srv.NumRoutes() == 0 {
		if time.Now().After(deadline) {
			t.Fatal("nodes with the same seed did not form routes")
		}
		time.Sleep(50 * time.Millisecond)
	}
	pw := routePassword(seed)
	mu.Lock()
	for _, l := range lines {
		if strings.Contains(l, pw) {
			t.Errorf("log contains the route password: %s", l)
		}
	}
	mu.Unlock()

	c, d := startPair(t, seed, testConfig(t).IssuerSeed, logr.Discard())
	time.Sleep(2 * time.Second)
	if c.srv.NumRoutes() != 0 || d.srv.NumRoutes() != 0 {
		t.Fatalf("nodes with different seeds formed routes: %d, %d", c.srv.NumRoutes(), d.srv.NumRoutes())
	}
}

func TestStartPrivateNoListener(t *testing.T) {
	port := freePort(t)
	addr := fmt.Sprintf("127.0.0.1:%d", port)
	e, err := Start(Config{ServerName: "priv", ClientListen: addr, StoreDir: t.TempDir(), StreamReplicas: 1}, logr.Discard())
	if err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Cleanup(e.Shutdown)
	if c, err := net.DialTimeout("tcp", addr, time.Second); err == nil {
		c.Close()
		t.Fatal("private server listens on the client port")
	}
	nc, err := e.ConnectCollector()
	if err != nil {
		t.Fatalf("ConnectCollector: %v", err)
	}
	defer nc.Close()
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := js.AccountInfo(ctx); err != nil {
		t.Fatalf("AccountInfo: %v", err)
	}
	if _, err := e.ConnectCallout(); err == nil {
		t.Error("ConnectCallout: want error in private mode")
	}
	if e.IssuerPublicKey() != "" {
		t.Errorf("IssuerPublicKey = %q, want empty", e.IssuerPublicKey())
	}
}

func TestStartPrivateClusterNeedsSeed(t *testing.T) {
	cfg := Config{ServerName: "priv", ClientListen: "127.0.0.1:-1", StoreDir: t.TempDir(), StreamReplicas: 1,
		ClusterName: "cost", ClusterListen: fmt.Sprintf("127.0.0.1:%d", freePort(t)),
		Routes: []string{"nats://127.0.0.1:1"}}
	e, err := Start(cfg, logr.Discard())
	if err == nil {
		e.Shutdown()
		t.Fatal("want error")
	}
	if !strings.Contains(err.Error(), "issuer seed") {
		t.Errorf("error = %v, want it to mention the issuer seed", err)
	}
}

func TestStartPrivateClusterForms(t *testing.T) {
	seed := testConfig(t).IssuerSeed
	a, b := startPairMode(t, seed, seed, false, logr.Discard())
	// The meta group forms only after the meta leader election, which takes several seconds.
	deadline := time.Now().Add(clusterWait)
	for {
		leader := a.srv
		if !leader.JetStreamIsLeader() {
			leader = b.srv
		}
		if leader.JetStreamIsLeader() && len(leader.JetStreamClusterPeers()) == 2 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("private nodes did not form a 2-peer meta cluster")
		}
		time.Sleep(clusterPoll)
	}
}

// TestBuildOptionsNoAdvertise checks that the server does not send the pod addresses of the cluster to
// the clients. Agents outside the cluster cannot reach them; they must reconnect to the public URL.
func TestBuildOptionsNoAdvertise(t *testing.T) {
	for _, clustered := range []bool{false, true} {
		cfg := testConfig(t)
		cfg.WebsocketListen = "127.0.0.1:-1"
		if clustered {
			cfg.ClusterName = "cost"
			cfg.ClusterListen = "127.0.0.1:-1"
			cfg.Routes = []string{"nats://127.0.0.1:6222"}
		}
		opts, _, _, err := buildOptions(cfg)
		if err != nil {
			t.Fatalf("clustered=%v: buildOptions() error = %v", clustered, err)
		}
		if !opts.Cluster.NoAdvertise {
			t.Errorf("clustered=%v: Cluster.NoAdvertise = false, want true", clustered)
		}
	}
}
