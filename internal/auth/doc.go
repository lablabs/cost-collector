// Package auth verifies the JWT bearer tokens of the agents and signs tokens for development and tests.
//
// The verifier accepts only asymmetric algorithms. It finds the key by the kid header in a JWK set from a KeySource.
package auth
