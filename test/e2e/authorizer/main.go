// Command authorizer is a fake AuthorizerService for the e2e tests. Do not use it in production.
//
// It listens on :50051 without TLS. It reads the shared secret from /secret/token on each call and the
// known tokens from the env variable AUTHZ_TOKENS (token=tenant,token=tenant,...). A known token gets
// ALLOW with cache_ttl 0 for each API. Any other token gets DENY. A wrong shared secret gets UNAUTHENTICATED.
package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"strings"
	"syscall"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	authzv1 "github.com/lablabs/cost-collector/gen/go/cost/authz/v1"
)

const (
	listenAddress = ":50051"
	secretFile    = "/secret/token"
	tokensEnv     = "AUTHZ_TOKENS" //nolint:gosec // The name of an env variable, not a credential.
)

func main() {
	if err := run(); err != nil {
		slog.Error("authorizer stopped", "error", err)
		os.Exit(1)
	}
}

// run serves the fake authorizer until SIGTERM or SIGINT.
func run() error {
	tokens, err := parseTokens(os.Getenv(tokensEnv))
	if err != nil {
		return err
	}
	lis, err := net.Listen("tcp", listenAddress) //nolint:gosec // The pod must accept calls from other pods.
	if err != nil {
		return err
	}
	srv := grpc.NewServer()
	authzv1.RegisterAuthorizerServiceServer(srv, &authorizer{tokens: tokens, secretFile: secretFile})

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM, os.Interrupt)
	defer stop()
	go func() {
		<-ctx.Done()
		// Stop at once: the outage tests need a fast stop.
		srv.Stop()
	}()
	slog.Info("authorizer listening", "address", listenAddress, "tokens", len(tokens))
	return srv.Serve(lis)
}

// parseTokens reads the list token=tenant,token=tenant into a map.
func parseTokens(raw string) (map[string]string, error) {
	tokens := map[string]string{}
	for _, pair := range strings.Split(raw, ",") {
		if pair = strings.TrimSpace(pair); pair == "" {
			continue
		}
		token, tenant, ok := strings.Cut(pair, "=")
		if !ok || token == "" || tenant == "" {
			return nil, fmt.Errorf("%s: entry %d is not token=tenant", tokensEnv, len(tokens)+1)
		}
		tokens[token] = tenant
	}
	return tokens, nil
}

// authorizer answers Authorize from a fixed token map.
type authorizer struct {
	authzv1.UnimplementedAuthorizerServiceServer

	tokens     map[string]string
	secretFile string
}

// Authorize checks the shared secret and returns ALLOW for a known token and DENY for any other token.
func (a *authorizer) Authorize(ctx context.Context, req *authzv1.AuthorizeRequest) (*authzv1.AuthorizeResponse, error) {
	if err := a.checkSecret(ctx); err != nil {
		slog.Warn("bad shared secret", "api", req.GetApi().String())
		return nil, err
	}
	log := slog.With("api", req.GetApi().String(), "transport", req.GetTransport().String(), "tokenHash", hash(req.GetToken()))
	tenant, ok := a.tokens[req.GetToken()]
	if !ok {
		log.Info("decision", "decision", "deny")
		return &authzv1.AuthorizeResponse{Decision: authzv1.Decision_DECISION_DENY, Reason: "unknown token"}, nil
	}
	log.Info("decision", "decision", "allow", "tenant", tenant)
	return &authzv1.AuthorizeResponse{
		Decision:  authzv1.Decision_DECISION_ALLOW,
		TenantIds: []string{tenant},
		Subject:   "e2e",
		TokenId:   hash(req.GetToken()),
		CacheTtl:  durationpb.New(0),
	}, nil
}

// checkSecret compares the bearer value of the call with the shared secret file.
func (a *authorizer) checkSecret(ctx context.Context) error {
	want, err := os.ReadFile(a.secretFile)
	if err != nil {
		return status.Error(codes.Internal, "shared secret not readable")
	}
	md, _ := metadata.FromIncomingContext(ctx)
	got := ""
	if v := md.Get("authorization"); len(v) > 0 {
		got = strings.TrimPrefix(v[0], "Bearer ")
	}
	if subtle.ConstantTimeCompare([]byte(got), []byte(strings.TrimSpace(string(want)))) != 1 {
		return status.Error(codes.Unauthenticated, "bad shared secret")
	}
	return nil
}

// hash returns the first 8 hex digits of the token SHA-256, so the log never has the token.
func hash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:4])
}
