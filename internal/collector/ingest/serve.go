package ingest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"

	"github.com/go-logr/logr"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/identity"
)

// Listener pairs a ListenSpec with its open net.Listener.
type Listener struct {
	Spec ListenSpec
	L    net.Listener
}

// Serve opens one listener per spec and serves the ingest service on each until ctx is done.
func Serve(ctx context.Context, log logr.Logger, specs []ListenSpec, v identity.Verifier) error {
	var ls []Listener
	closeAll := func() {
		for _, l := range ls {
			closeListener(l)
		}
	}
	for _, spec := range specs {
		l, err := listen(spec)
		if err != nil {
			closeAll()
			return err
		}
		ls = append(ls, Listener{Spec: spec, L: l})
	}
	return ServeListeners(ctx, log, ls, v)
}

// listen opens the listener of one spec. A unix socket gets mode 0660 and replaces a stale file.
func listen(spec ListenSpec) (net.Listener, error) {
	if spec.Network != "unix" {
		l, err := net.Listen(spec.Network, spec.Address)
		if err != nil {
			return nil, fmt.Errorf("listen %s: %w", spec.Raw, err)
		}
		return l, nil
	}
	if err := os.Remove(spec.Address); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("listen %s: remove stale socket: %w", spec.Raw, err)
	}
	l, err := net.Listen("unix", spec.Address)
	if err != nil {
		return nil, fmt.Errorf("listen %s: %w", spec.Raw, err)
	}
	if err := os.Chmod(spec.Address, 0o660); err != nil { //nolint:gosec // The socket group must connect, so mode 0660 is by design.
		_ = l.Close()
		return nil, fmt.Errorf("listen %s: chmod socket: %w", spec.Raw, err)
	}
	return l, nil
}

// closeListener closes a listener and removes the file of a unix socket.
func closeListener(l Listener) {
	_ = l.L.Close()
	if l.Spec.Network == "unix" {
		_ = os.Remove(l.Spec.Address)
	}
}

// ServeListeners serves the ingest service on open listeners until ctx is done or one server fails.
// It returns nil after a clean shutdown.
func ServeListeners(ctx context.Context, log logr.Logger, ls []Listener, v identity.Verifier) error {
	servers := make([]*grpc.Server, len(ls))
	errc := make(chan error, len(ls))
	for i, l := range ls {
		gs := grpc.NewServer(grpc.ChainStreamInterceptor(
			listenerInterceptor(l.Spec.Raw),
			StreamAuthInterceptor(l.Spec.Auth, v),
		))
		costv1.RegisterIngestServiceServer(gs, NewServer(log))
		hs := health.NewServer()
		hs.SetServingStatus("", grpc_health_v1.HealthCheckResponse_SERVING)
		grpc_health_v1.RegisterHealthServer(gs, hs)
		reflection.Register(gs)
		servers[i] = gs
		go func() {
			log.Info("serving gRPC", "listener", l.Spec.Raw, "auth", string(l.Spec.Auth))
			errc <- gs.Serve(l.L)
		}()
	}

	var first error
	select {
	case first = <-errc:
		if first == nil {
			first = errors.New("gRPC server stopped unexpectedly")
		}
	case <-ctx.Done():
	}

	var wg sync.WaitGroup
	for _, gs := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			gs.GracefulStop()
		}()
	}
	wg.Wait()
	for _, l := range ls {
		closeListener(l)
	}
	return first
}
