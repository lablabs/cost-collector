package ingest

import (
	"context"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"time"

	"github.com/go-logr/logr"
	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	"google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/reflection"
	"google.golang.org/grpc/status"

	costv1 "github.com/lablabs/cost-collector/gen/go/cost/v1"
	"github.com/lablabs/cost-collector/internal/collector/store"
	"github.com/lablabs/cost-collector/internal/identity"
)

// NoAuthWarning is the log message for a tcp listener without token auth.
const NoAuthWarning = "gRPC listener on the network accepts calls without a token. All calls get the tenant local."

// Listener pairs a ListenSpec with its open net.Listener.
type Listener struct {
	Spec ListenSpec
	L    net.Listener
}

// Serve opens one listener per spec and serves the ingest service on each until ctx is done.
// After ctx is done, each server stops gracefully for at most stopTimeout. Then it stops at once.
func Serve(ctx context.Context, log logr.Logger, specs []ListenSpec, v identity.Verifier, w store.Writer, stopTimeout time.Duration) error {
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
	return ServeListeners(ctx, log, ls, v, w, stopTimeout)
}

// listen opens the listener of one spec. A unix socket gets mode 0660 and replaces a stale socket.
func listen(spec ListenSpec) (net.Listener, error) {
	if spec.Network != "unix" {
		l, err := net.Listen(spec.Network, spec.Address)
		if err != nil {
			return nil, fmt.Errorf("listen %s: %w", spec.Raw, err)
		}
		return l, nil
	}
	if err := removeStaleSocket(spec.Address); err != nil {
		return nil, fmt.Errorf("listen %s: %w", spec.Raw, err)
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

// removeStaleSocket removes the socket file at path. It does nothing if no file exists.
// It returns an error and keeps the file if the file is not a socket.
func removeStaleSocket(path string) error {
	fi, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("check stale socket: %w", err)
	}
	if fi.Mode().Type() != os.ModeSocket {
		return fmt.Errorf("%s exists and is not a socket (mode %s); remove it or use another path", path, fi.Mode())
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove stale socket: %w", err)
	}
	return nil
}

// closeListener closes a listener and removes the file of a unix socket.
func closeListener(l Listener) {
	_ = l.L.Close()
	if l.Spec.Network == "unix" {
		_ = os.Remove(l.Spec.Address)
	}
}

// ServeListeners serves the ingest service on open listeners until ctx is done or one server fails.
// After ctx is done, each server stops gracefully for at most stopTimeout. Then it stops at once.
// It returns nil after a clean shutdown. It returns an error if a listener needs a token and v is nil.
// It logs NoAuthWarning for each tcp listener with auth=none.
func ServeListeners(ctx context.Context, log logr.Logger, ls []Listener, v identity.Verifier, w store.Writer, stopTimeout time.Duration) error {
	for _, l := range ls {
		if l.Spec.Auth == AuthToken && v == nil {
			closeAllListeners(ls)
			return fmt.Errorf("listener %s needs a token verifier", l.Spec.Raw)
		}
	}
	for _, l := range ls {
		if l.Spec.Network == "tcp" && l.Spec.Auth == AuthNone {
			// log.Error, so a log level of warn or error does not hide the warning.
			log.Error(nil, NoAuthWarning, "severity", "warning", "listener", l.Spec.Raw)
		}
	}
	servers := make([]*grpc.Server, len(ls))
	errc := make(chan error, len(ls))
	for i, l := range ls {
		gs := grpc.NewServer(
			grpc.ChainUnaryInterceptor(
				listenerUnaryInterceptor(l.Spec.Raw),
				logUnaryRejections(log, l.Spec.Raw, UnaryAuthInterceptor(l.Spec.Auth, v)),
			),
		)
		costv1.RegisterIngestServiceServer(gs, NewServer(log, w))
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
			stopServer(gs, stopTimeout)
		}()
	}
	wg.Wait()
	closeAllListeners(ls)
	return first
}

// closeAllListeners closes all listeners.
func closeAllListeners(ls []Listener) {
	for _, l := range ls {
		closeListener(l)
	}
}

// stopServer stops gs gracefully. It calls Stop if that takes longer than timeout.
func stopServer(gs *grpc.Server, timeout time.Duration) {
	done := make(chan struct{})
	go func() {
		gs.GracefulStop()
		close(done)
	}()
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case <-done:
	case <-t.C:
		gs.Stop()
		<-done
	}
}

// logUnaryRejections wraps a unary auth interceptor and logs each call it rejects, without the token.
func logUnaryRejections(log logr.Logger, listener string, inner grpc.UnaryServerInterceptor) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		called := false
		resp, err := inner(ctx, req, info, func(ctx context.Context, req any) (any, error) {
			called = true
			return h(ctx, req)
		})
		if !called && err != nil {
			log.V(1).Info("rejected call", "listener", listener, "method", info.FullMethod, "reason", status.Convert(err).Message())
		}
		return resp, err
	}
}
