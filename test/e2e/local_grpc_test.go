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
			"--set", "agent.report.window="+reportWindow,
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

	It("starts the job stream", func() {
		Eventually(func(g Gomega) {
			expectJobStreamReady(g, namespace, localSelector, 1)
		}, timeout, interval).Should(Succeed())
	})

	It("runs each container from its own image", func() {
		out, err := utils.Kubectl("-n", namespace, "get", "pods", "-l", localSelector,
			"-o", `jsonpath={range .items[0].spec.containers[*]}{.name}={.image}{"\n"}{end}`)
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Fields(out)).To(ConsistOf(
			"cost-agent="+agentImage(),
			"cost-collector="+collectorImage(),
		))
	})

	It("lets the agent watch every namespace and change none", func() {
		sa := "system:serviceaccount:" + namespace + ":" + release + "-cost-collector-agent"
		for _, check := range []struct {
			verb, target string
			allowed      bool
		}{
			{"get", "namespace/kube-system", true},
			{"get", "namespace/default", true},
			{"list", "namespaces", true},
			{"watch", "namespaces", true},
			{"delete", "namespace/default", false},
		} {
			// With --quiet, can-i prints nothing and exits 0 for "yes" and 1 for "no".
			_, err := utils.Kubectl("auth", "can-i", check.verb, check.target, "--as", sa, "--quiet")
			Expect(err == nil).To(Equal(check.allowed), "%s %s", check.verb, check.target)
		}
	})

	It("receives reports over the Unix socket", func() {
		clusterID, err := kubeSystemUID()
		Expect(err).NotTo(HaveOccurred())
		Expect(clusterID).NotTo(BeEmpty())

		Eventually(func(g Gomega) {
			lines, err := collectorReceived(namespace, localSelector)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(lines).To(ContainElement(And(
				HaveField("Transport", "grpc"),
				HaveField("TenantID", "local"),
				HaveField("ClusterID", clusterID),
			)))
		}, timeout, interval).Should(Succeed())
	})

	It("reports the Pods and the Nodes of the cluster", func() {
		out, err := utils.Kubectl("get", "nodes", "-o", "name")
		Expect(err).NotTo(HaveOccurred())
		nodes := len(strings.Fields(out))
		Expect(nodes).To(BeNumerically(">", 0))

		Eventually(func(g Gomega) {
			lines, err := collectorReceived(namespace, localSelector)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(lines).To(ContainElement(And(
				HaveField("Chunk", "1/1"),
				HaveField("Pods", BeNumerically(">", 0)),
				HaveField("Nodes", nodes),
			)))
		}, timeout, interval).Should(Succeed())
	})
})
