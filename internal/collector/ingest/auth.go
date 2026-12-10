package ingest

import (
	"context"
	"errors"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/lablabs/cost-collector/internal/identity"
)

const (
	// localTenant is the tenant ID of calls on listeners without authentication.
	localTenant = "local"
)

// ingestMethodPrefix is the method prefix of the calls that need an identity.
const ingestMethodPrefix = "/cost.v1.IngestService/"

type listenerKey struct{}

// listenerName returns the name of the listener that accepted the call.
func listenerName(ctx context.Context) string {
	n, _ := ctx.Value(listenerKey{}).(string)
	return n
}

// listenerUnaryInterceptor puts the listener name in the context of each unary call.
func listenerUnaryInterceptor(name string) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, _ *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		return h(context.WithValue(ctx, listenerKey{}, name), req)
	}
}

// authenticate checks the token of a call and returns its tenant identity. The cluster comes from the message.
func authenticate(ctx context.Context, mode AuthMode, v identity.Verifier) (identity.Identity, error) {
	md, _ := metadata.FromIncomingContext(ctx)
	id := identity.Identity{TenantID: localTenant}

	if mode == AuthToken {
		vals := md.Get("authorization")
		if len(vals) == 0 {
			return id, status.Error(codes.Unauthenticated, "missing authorization metadata")
		}
		token, ok := strings.CutPrefix(vals[0], "Bearer ")
		if !ok || token == "" {
			return id, status.Error(codes.Unauthenticated, "authorization must be a Bearer token")
		}
		p, err := v.Verify(ctx, token)
		if err != nil {
			if errors.Is(err, identity.ErrUnavailable) {
				return id, status.Error(codes.Unavailable, "auth service unavailable")
			}
			return id, status.Error(codes.Unauthenticated, "invalid token")
		}
		id.TenantID = p.TenantID
	}

	return id, nil
}

// UnaryAuthInterceptor finds the identity of each IngestService call and stores it in the context.
// Other services, such as health and reflection, pass without a check.
func UnaryAuthInterceptor(mode AuthMode, v identity.Verifier) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo, h grpc.UnaryHandler) (any, error) {
		if !strings.HasPrefix(info.FullMethod, ingestMethodPrefix) {
			return h(ctx, req)
		}
		id, err := authenticate(ctx, mode, v)
		if err != nil {
			return nil, err
		}
		return h(identity.WithIdentity(ctx, id), req)
	}
}
