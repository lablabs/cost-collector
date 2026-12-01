//go:build e2e

// Package e2e tests cost-agent and cost-collector together in a kind cluster.
//
// Run it with `mise run test:e2e`. The task creates the cluster, builds the
// image and loads it into kind before it starts this suite.
package e2e

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
)

func TestE2E(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "cost-collector e2e suite")
}
