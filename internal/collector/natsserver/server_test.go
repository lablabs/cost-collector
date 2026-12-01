package natsserver

import (
	"context"
	"testing"
	"time"

	"github.com/go-logr/logr"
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

	kp, err := ParseIssuerSeed(append(append([]byte{}, accSeed...), '\n'))
	if err != nil {
		t.Fatalf("account seed: %v", err)
	}
	if pub, _ := kp.PublicKey(); pub != accPub {
		t.Errorf("public key = %q, want %q", pub, accPub)
	}
	if _, err := ParseIssuerSeed(userSeed); err == nil {
		t.Error("user seed: want error")
	}
	if _, err := ParseIssuerSeed([]byte("garbage")); err == nil {
		t.Error("garbage: want error")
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

	kp, _ := ParseIssuerSeed(cfg.IssuerSeed)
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
}
