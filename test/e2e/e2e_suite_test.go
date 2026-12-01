//go:build e2e

// Package e2e tests cost-agent and cost-collector together in a kind cluster.
//
// Run it with `mise run test:e2e`. The task creates the cluster, builds the
// image and loads it into kind before it starts this suite.
package e2e

import (
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/lablabs/cost-collector/test/utils"
)

func TestE2E(t *testing.T) {
	RegisterFailHandler(Fail)
	RunSpecs(t, "cost-collector e2e suite")
}

// The suite installs and deletes objects. Refuse to run against any cluster
// other than the e2e kind cluster.
var _ = BeforeSuite(func() {
	want := "kind-" + utils.Env("KIND_CLUSTER", "cost-collector-e2e")
	out, err := utils.Kubectl("config", "current-context")
	Expect(err).NotTo(HaveOccurred())
	Expect(strings.TrimSpace(out)).To(Equal(want), "the current kubectl context must be the e2e kind cluster")
})
