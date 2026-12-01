//go:build e2e

package e2e

import (
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/lablabs/cost-collector/test/utils"
)

var _ = Describe("local-grpc mode", Ordered, func() {
	const (
		release   = "cost-local"
		namespace = "cost-local-e2e"
	)

	BeforeAll(func() {
		By("installing the Helm chart in local-grpc mode")
		Expect(helmInstall(release, namespace,
			"--set", "mode=local-grpc",
			"--set", "agent.transport.sendInterval="+sendInterval,
		)).To(Succeed())
	})

	AfterAll(func() {
		dumpLogs(namespace, localSelector)
		helmUninstall(release, namespace)
	})

	It("runs one pod with two ready containers", func() {
		Eventually(func(g Gomega) {
			out, err := utils.Kubectl("-n", namespace, "get", "pods", "-l", localSelector,
				"-o", `jsonpath={range .items[*]}{.metadata.name}{"|"}{range .status.containerStatuses[*]}{.name}={.ready},{end}{"\n"}{end}`)
			g.Expect(err).NotTo(HaveOccurred())
			pods := strings.Fields(out)
			g.Expect(pods).To(HaveLen(1))
			_, statuses, _ := strings.Cut(pods[0], "|")
			g.Expect(strings.Split(strings.TrimSuffix(statuses, ","), ",")).To(ConsistOf("cost-collector=true", "cost-agent=true"))
		}, timeout, interval).Should(Succeed())
	})

	It("receives messages over the Unix socket", func() {
		clusterID, err := kubeSystemUID()
		Expect(err).NotTo(HaveOccurred())
		Expect(clusterID).NotTo(BeEmpty())

		Eventually(func(g Gomega) {
			lines, err := collectorReceived(namespace, localSelector, "cost-collector")
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(lines).To(ContainElement(And(
				HaveField("Transport", "grpc"),
				HaveField("TenantID", "local"),
				HaveField("ClusterID", clusterID),
			)))
		}, timeout, interval).Should(Succeed())
	})
})
