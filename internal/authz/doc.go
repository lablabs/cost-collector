// Package authz asks an external gRPC authorizer (contract cost.authz.v1) if a bearer token may use one API.
//
// The Client sends the shared secret from a file, checks the answer and keeps allow and deny answers in a bounded cache.
// A Verifier binds the Client to one API and one transport and implements identity.Verifier.
package authz
