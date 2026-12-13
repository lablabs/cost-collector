package natsserver

import (
	"context"
	"fmt"
	"time"

	"github.com/go-logr/logr"
	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nkeys"

	"github.com/lablabs/cost-collector/internal/identity"
)

const (
	// calloutSubject is the subject on which the server sends authorization requests.
	calloutSubject = "$SYS.REQ.USER.AUTH"
	// calloutQueue is the queue group of the callout service, so one replica answers each request.
	calloutQueue = "cost-callout"
	// userJWTMaxAge is the longest life of a user JWT that the callout issues.
	userJWTMaxAge = time.Hour
	// dataSubjectPrefix is the start of the agent data subject; the tenant ID follows it.
	dataSubjectPrefix = "cost.agent.v1.data."
	// tenantInboxPrefix is the start of the tenant inbox; the tenant ID follows it.
	// JetStream publish acks come back on the tenant inbox. Each tenant has its own
	// inbox, so a tenant cannot read the acks of other tenants or the collector's fetches.
	tenantInboxPrefix = "_INBOX."
	// verifyTimeout limits one token check. It is below the server auth timeout (2s without TLS),
	// so a slow verifier gives a rejection and not a server timeout.
	verifyTimeout = 1500 * time.Millisecond
)

// RunCallout answers authorization requests on nc until ctx is done.
// It verifies the connect token with v and issues a user JWT in account COST, signed with issuer.
func RunCallout(ctx context.Context, nc *nats.Conn, issuer nkeys.KeyPair, v identity.Verifier, log logr.Logger) error {
	log = log.WithName("callout")
	sub, err := nc.QueueSubscribe(calloutSubject, calloutQueue, func(m *nats.Msg) {
		handleAuthRequest(ctx, m, issuer, v, log)
	})
	if err != nil {
		return fmt.Errorf("subscribe %s: %w", calloutSubject, err)
	}
	<-ctx.Done()
	if err := sub.Unsubscribe(); err != nil && !nc.IsClosed() {
		return fmt.Errorf("unsubscribe %s: %w", calloutSubject, err)
	}
	return nil
}

// handleAuthRequest answers one authorization request. It never logs the token.
func handleAuthRequest(ctx context.Context, m *nats.Msg, issuer nkeys.KeyPair, v identity.Verifier, log logr.Logger) {
	req, err := jwt.DecodeAuthorizationRequestClaims(string(m.Data))
	if err != nil {
		// Without the user nkey and the server ID there is no valid answer. The login times out.
		log.Error(err, "decode authorization request")
		return
	}
	resp := jwt.NewAuthorizationResponseClaims(req.UserNkey)
	resp.Audience = req.Server.ID

	vctx, cancel := context.WithTimeout(ctx, verifyTimeout)
	p, err := v.Verify(vctx, req.ConnectOptions.Token)
	cancel()
	if err == nil {
		// The tenant ID becomes part of the permission subjects. Do not trust the verifier for that.
		err = identity.ValidSubjectToken("tenant_id", p.TenantID)
	}
	if err == nil {
		resp.Jwt, err = userJWT(req.UserNkey, p, issuer)
	}
	if err != nil {
		log.Info("login rejected", "reason", err.Error())
		resp.Error = "login rejected"
	} else {
		// No subject: it can be personal data. tokenID (jti) identifies the token.
		kv := []any{"tenantID", p.TenantID, "kid", p.KeyID}
		if p.TokenID != "" {
			kv = append(kv, "jti", p.TokenID)
		}
		log.Info("login accepted", kv...)
	}

	signed, err := resp.Encode(issuer)
	if err != nil {
		log.Error(err, "encode authorization response")
		return
	}
	if err := m.Respond([]byte(signed)); err != nil {
		log.Error(err, "send authorization response")
	}
}

// userJWT returns a user JWT for the tenant of p in account COST, signed with issuer.
// The JWT expires after userJWTMaxAge, or at p.ExpiresAt if that is set and earlier.
func userJWT(userNkey string, p identity.Principal, issuer nkeys.KeyPair) (string, error) {
	tenantID := p.TenantID
	uc := jwt.NewUserClaims(userNkey)
	uc.Name = tenantID
	uc.Audience = AccountCost
	uc.Pub.Allow.Add(dataSubjectPrefix + tenantID)
	uc.Sub.Allow.Add(tenantInboxPrefix + tenantID + ".>")
	expires := time.Now().Add(userJWTMaxAge)
	if !p.ExpiresAt.IsZero() && p.ExpiresAt.Before(expires) {
		expires = p.ExpiresAt
	}
	uc.Expires = expires.Unix()
	signed, err := uc.Encode(issuer)
	if err != nil {
		return "", fmt.Errorf("encode user JWT: %w", err)
	}
	return signed, nil
}
