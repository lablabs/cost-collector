//go:build e2e

// Package e2e tests cost-agent and cost-collector together in a kind cluster.
//
// Run it with `mise run e2e:test`. The task creates the cluster, builds the
// image and loads it into kind before it starts this suite.
package e2e

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/lablabs/cost-collector/test/utils"
)

func TestE2E(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "cost-collector e2e suite")
}

// The suite installs and deletes objects. Every kubectl and helm call pins
// the context kind-$KIND_CLUSTER. Refuse to run when that context does not exist.
var _ = BeforeSuite(func() {
	_, err := utils.Run("kubectl", "config", "get-contexts", utils.KubeContext())
	Expect(err).NotTo(HaveOccurred(), "the kubeconfig must have the e2e kind cluster context")
})

// Remove the JWK set files that authKeys created.
var _ = AfterSuite(func() {
	removeAuthKeys()
})
