//go:build e2e

package e2e

import (
	"encoding/json"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/lablabs/cost-collector/test/utils"
)

var _ = Describe("remote-nats mode", Ordered, func() {
	const (
		// The agent ClusterRole has the release name, so this release must differ from the remote-grpc agent release.
		collectorRelease = "cost-collector-nats"
		collectorNS      = "cost-collector-nats"
		agentRelease     = "cost-agent-nats"
		agentNS          = "cost-agent-nats"

		tenant      = "e2e-nats"
		clusterName = "kind-e2e-nats"
		replicas    = 3
		natsService = collectorRelease + "-collector-nats"
		// The monitor port has its own ClusterIP Service, so a LoadBalancer client Service does not expose it.
		monitorService = collectorRelease + "-collector-nats-monitor"
		restartedPod   = collectorRelease + "-collector-2"
		collectorPods  = "app.kubernetes.io/component=collector"
		agentPods      = "app.kubernetes.io/component=agent"
		container      = "cost-collector"
	)

	BeforeAll(func() {
		By("installing the collector with 3 NATS nodes")
		seed, err := devIssuerSeed()
		Expect(err).NotTo(HaveOccurred())
		Expect(helmInstall(collectorRelease, collectorNS,
			"--set", "mode=remote-nats",
			"--set", "agent.enabled=false",
			"--set", "collector.replicaCount=3",
			"--set", "collector.nats.issuerSeed.value="+seed,
		)).To(Succeed())

		By("installing the agent with a dev token")
		token, err := devToken(tenant)
		Expect(err).NotTo(HaveOccurred())
		Expect(helmInstall(agentRelease, agentNS,
			"--set", "mode=remote-nats",
			"--set", "collector.enabled=false",
			"--set", "agent.clusterName="+clusterName,
			"--set", "agent.transport.natsUrl=nats://"+natsService+"."+collectorNS+":4222",
			"--set", "agent.transport.sendInterval="+sendInterval,
			"--set", "agent.token.value="+token,
		)).To(Succeed())
	})

	AfterAll(func() {
		dumpLogs(collectorNS, collectorPods)
		dumpLogs(agentNS, agentPods)
		helmUninstall(agentRelease, agentNS)
		helmUninstall(collectorRelease, collectorNS)
	})

	// expectMetaCluster checks that the JetStream meta cluster has a leader and all nodes.
	expectMetaCluster := func(g Gomega) {
		out, err := utils.Kubectl("get", "--raw",
			"/api/v1/namespaces/"+collectorNS+"/services/http:"+monitorService+":monitor/proxy/jsz")
		g.Expect(err).NotTo(HaveOccurred())
		var jsz struct {
			MetaCluster struct {
				Leader      string `json:"leader"`
				ClusterSize int    `json:"cluster_size"`
			} `json:"meta_cluster"`
		}
		g.Expect(json.Unmarshal([]byte(out), &jsz)).To(Succeed())
		g.Expect(jsz.MetaCluster.Leader).NotTo(BeEmpty())
		g.Expect(jsz.MetaCluster.ClusterSize).To(Equal(replicas))
	}

	// tenantLines returns the `received` lines of the e2e tenant from all collector pods.
	tenantLines := func(g Gomega, clusterID string) []receivedLine {
		lines, err := collectorReceived(collectorNS, collectorPods, container)
		g.Expect(err).NotTo(HaveOccurred())
		var out []receivedLine
		for _, l := range lines {
			if l.Transport == "nats" && l.TenantID == tenant && l.ClusterID == clusterID {
				out = append(out, l)
			}
		}
		return out
	}

	It("forms a JetStream cluster", func() {
		Eventually(expectMetaCluster, timeout, interval).Should(Succeed())
	})

	It("logs the development warning", func() {
		Eventually(func(g Gomega) {
			out, err := utils.Kubectl("-n", collectorNS, "logs", "-l", collectorPods, "-c", container, "--tail=-1")
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(out).To(ContainSubstring("token signatures are not verified"))
		}, timeout, interval).Should(Succeed())
	})

	It("receives messages over NATS", func() {
		clusterID, err := kubeSystemUID()
		Expect(err).NotTo(HaveOccurred())
		Expect(clusterID).NotTo(BeEmpty())

		Eventually(func(g Gomega) {
			g.Expect(tenantLines(g, clusterID)).To(ContainElement(HaveField("ClusterName", clusterName)))
		}, timeout, interval).Should(Succeed())
	})

	It("survives one pod restart", func() {
		clusterID, err := kubeSystemUID()
		Expect(err).NotTo(HaveOccurred())

		seen := map[string]bool{}
		Eventually(func(g Gomega) {
			lines := tenantLines(g, clusterID)
			g.Expect(lines).NotTo(BeEmpty())
			for _, l := range lines {
				seen[l.ID] = true
			}
		}, timeout, interval).Should(Succeed())

		By("deleting pod " + restartedPod)
		_, err = utils.Kubectl("-n", collectorNS, "delete", "pod", restartedPod, "--wait=true")
		Expect(err).NotTo(HaveOccurred())

		By("waiting for new messages")
		Eventually(func(g Gomega) {
			var fresh []string
			for _, l := range tenantLines(g, clusterID) {
				if !seen[l.ID] {
					fresh = append(fresh, l.ID)
				}
			}
			g.Expect(fresh).NotTo(BeEmpty(), "no new messages after the restart")
		}, timeout, interval).Should(Succeed())

		By("waiting for " + restartedPod + " to be ready")
		Eventually(func(g Gomega) {
			out, err := utils.Kubectl("-n", collectorNS, "get", "pod", restartedPod,
				"-o", `jsonpath={.status.conditions[?(@.type=="Ready")].status}`)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(strings.TrimSpace(out)).To(Equal("True"))
		}, timeout, interval).Should(Succeed())

		By("checking the meta cluster again")
		Eventually(expectMetaCluster, timeout, interval).Should(Succeed())
	})
})
