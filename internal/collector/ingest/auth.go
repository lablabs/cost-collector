package ingest

import (
	"context"
	"strings"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/lablabs/cost-collector/internal/identity"
)

const (
	// MDClusterID is the metadata key that carries the cluster ID.
	MDClusterID = "cost-cluster-id"
	// MDClusterName is the metadata key that carries the optional cluster name.
	MDClusterName = "cost-cluster-name"

	// localTenant is the tenant ID of calls on listeners without authentication.
	localTenant = "local"
)

// ingestMethodPrefix is the method prefix of the calls that need an identity.
const ingestMethodPrefix = "/cost.v1.IngestService/"

type listenerKey struct{}

// ctxStream is a grpc.ServerStream that returns a replaced context.
type ctxStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s *ctxStream) Context() context.Context { return s.ctx }

// listenerName returns the name of the listener that accepted the call.
func listenerName(ctx context.Context) string {
	n, _ := ctx.Value(listenerKey{}).(string)
	return n
}

// listenerInterceptor puts the listener name in the context of each stream.
func listenerInterceptor(name string) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, _ *grpc.StreamServerInfo, h grpc.StreamHandler) error {
		return h(srv, &ctxStream{ServerStream: ss, ctx: context.WithValue(ss.Context(), listenerKey{}, name)})
	}
}

// StreamAuthInterceptor builds the interceptor that finds the identity of each IngestService stream
// and stores it in the context. Other services, such as health and reflection, pass without a check.
func StreamAuthInterceptor(mode AuthMode, v identity.Verifier) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo, h grpc.StreamHandler) error {
		if !strings.HasPrefix(info.FullMethod, ingestMethodPrefix) {
			return h(srv, ss)
		}
		ctx := ss.Context()
		md, _ := metadata.FromIncomingContext(ctx)
		id := identity.Identity{TenantID: localTenant}

		if mode == AuthToken {
			vals := md.Get("authorization")
			if len(vals) == 0 {
				return status.Error(codes.Unauthenticated, "missing authorization metadata")
			}
			token, ok := strings.CutPrefix(vals[0], "Bearer ")
			if !ok || token == "" {
				return status.Error(codes.Unauthenticated, "authorization must be a Bearer token")
			}
			tenant, err := v.Verify(ctx, token)
			if err != nil {
				return status.Error(codes.Unauthenticated, "invalid token")
			}
			id.TenantID = tenant
		}

		if vals := md.Get(MDClusterID); len(vals) > 0 {
			id.ClusterID = vals[0]
		}
		if err := identity.ValidSubjectToken("cluster_id", id.ClusterID); err != nil {
			return status.Errorf(codes.InvalidArgument, "metadata %s: %v", MDClusterID, err)
		}
		if vals := md.Get(MDClusterName); len(vals) > 0 {
			id.ClusterName = vals[0]
		}
		return h(srv, &ctxStream{ServerStream: ss, ctx: identity.WithIdentity(ctx, id)})
	}
}
