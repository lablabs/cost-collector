//go:build e2e

package e2e

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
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
		// The second agent connects with wss:// through the Traefik Ingress of the WebSocket port.
		wssAgentRelease = "cost-agent-nats-wss"
		wssAgentNS      = "cost-agent-nats-wss"
		wssTenant       = "e2e-nats-wss"
		// The third agent has a token signed by another key. The collector must reject its login.
		badAgentRelease = "cost-agent-nats-bad"
		badAgentNS      = "cost-agent-nats-bad"
		badTenant       = "e2e-nats-bad"
		// The HTTP port and the WebSocket port have their own Ingress and their own host.
		natsHost   = "cost-nats.e2e.local"
		apiHost    = "cost-api.e2e.local"
		tlsSecret  = "cost-nats-e2e-tls"
		caSecret   = "cost-nats-e2e-ca"
		traefikNS  = "traefik"
		traefikSvc = "traefik"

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

	var traefikIP string

	BeforeAll(func() {
		By("creating a self-signed CA and one server certificate for " + natsHost + " and " + apiHost)
		pki, err := newTestPKI(GinkgoT().TempDir(), natsHost, apiHost)
		Expect(err).NotTo(HaveOccurred())

		By("finding the Traefik Service ClusterIP")
		out, err := utils.Kubectl("-n", traefikNS, "get", "service", traefikSvc, "-o", "jsonpath={.spec.clusterIP}")
		Expect(err).NotTo(HaveOccurred())
		traefikIP = strings.TrimSpace(out)
		Expect(traefikIP).NotTo(BeEmpty())

		By("creating the TLS Secret and the CA Secret")
		for _, ns := range []string{collectorNS, wssAgentNS} {
			Expect(utils.KubectlApply("create", "namespace", ns)).To(Succeed())
		}
		Expect(utils.KubectlApply("-n", collectorNS, "create", "secret", "tls", tlsSecret,
			"--cert", pki.CertFile, "--key", pki.KeyFile)).To(Succeed())
		Expect(utils.KubectlApply("-n", wssAgentNS, "create", "secret", "generic", caSecret,
			"--from-file=ca.crt="+pki.CAFile)).To(Succeed())
		caPEM, err := os.ReadFile(pki.CAFile)
		Expect(err).NotTo(HaveOccurred())
		caSum := fmt.Sprintf("%x", sha256.Sum256(caPEM))

		By("installing the collector with 3 NATS nodes, a WebSocket Ingress, an HTTP Ingress and the public JWK set")
		seed, err := devIssuerSeed()
		Expect(err).NotTo(HaveOccurred())
		_, publicJWKS, err := authKeys()
		Expect(err).NotTo(HaveOccurred())
		Expect(helmInstall(collectorRelease, collectorNS,
			"--set", "mode=remote-nats",
			"--set", "agent.enabled=false",
			"--set-file", "collector.ingest.auth.jwks.value="+publicJWKS,
			"--set", "collector.replicaCount=3",
			"--set", "collector.nats.issuerSeed.value="+seed,
			"--set", "collector.nats.websocket.ingress.enabled=true",
			"--set", "collector.nats.websocket.ingress.className=traefik",
			"--set", "collector.nats.websocket.ingress.hosts[0]="+natsHost,
			"--set", "collector.nats.websocket.ingress.tls[0].secretName="+tlsSecret,
			"--set", "collector.nats.websocket.ingress.tls[0].hosts[0]="+natsHost,
			"--set", "collector.http.ingress.enabled=true",
			"--set", "collector.http.ingress.className=traefik",
			"--set", "collector.http.ingress.hosts[0]="+apiHost,
			"--set", "collector.http.ingress.tls[0].secretName="+tlsSecret,
			"--set", "collector.http.ingress.tls[0].hosts[0]="+apiHost,
		)).To(Succeed())

		By("installing the agent with a signed token")
		token, err := signToken("--tenant-id", tenant)
		Expect(err).NotTo(HaveOccurred())
		Expect(helmInstall(agentRelease, agentNS,
			"--set", "mode=remote-nats",
			"--set", "collector.enabled=false",
			"--set", "agent.tenantId="+tenant,
			"--set", "agent.clusterName="+clusterName,
			"--set", "agent.transport.natsUrl=nats://"+natsService+"."+collectorNS+":4222",
			"--set", "agent.report.window="+reportWindow,
			"--set", "agent.token.value="+token,
		)).To(Succeed())

		By("installing a second agent that connects with wss:// through the Ingress")
		wssToken, err := signToken("--tenant-id", wssTenant)
		Expect(err).NotTo(HaveOccurred())
		Expect(helmInstall(wssAgentRelease, wssAgentNS,
			"--set", "mode=remote-nats",
			"--set", "collector.enabled=false",
			"--set", "agent.tenantId="+wssTenant,
			"--set", "agent.clusterName="+clusterName,
			"--set", "agent.transport.natsUrl=wss://"+natsHost+":443",
			"--set", "agent.transport.caSecret.name="+caSecret,
			"--set", "agent.report.window="+reportWindow,
			"--set", "agent.token.value="+wssToken,
			"--set", "agent.hostAliases[0].ip="+traefikIP,
			"--set", "agent.hostAliases[0].hostnames[0]="+natsHost,
			// A new CA on each run restarts the agent, so it loads the new CA file.
			"--set", "agent.podAnnotations.e2e/ca-sha256="+caSum,
		)).To(Succeed())
	})

	AfterAll(func() {
		dumpLogs(collectorNS, collectorPods)
		dumpLogs(agentNS, agentPods)
		dumpLogs(wssAgentNS, agentPods)
		dumpLogs(badAgentNS, agentPods)
		dumpLogs(traefikNS, "app.kubernetes.io/name=traefik")
		helmUninstall(badAgentRelease, badAgentNS)
		helmUninstall(wssAgentRelease, wssAgentNS)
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

	// tenantLinesOf returns the `received` lines of tenant from all collector pods.
	tenantLinesOf := func(g Gomega, tenant, clusterID string) []receivedLine {
		lines, err := collectorReceived(collectorNS, collectorPods)
		g.Expect(err).NotTo(HaveOccurred())
		var out []receivedLine
		for _, l := range lines {
			if l.Transport == "nats" && l.TenantID == tenant && l.ClusterID == clusterID {
				out = append(out, l)
			}
		}
		return out
	}

	// tenantLines returns the `received` lines of the e2e tenant from all collector pods.
	tenantLines := func(g Gomega, clusterID string) []receivedLine {
		return tenantLinesOf(g, tenant, clusterID)
	}

	It("forms a JetStream cluster", func() {
		Eventually(expectMetaCluster, timeout, interval).Should(Succeed())
	})

	It("starts the job stream", func() {
		Eventually(func(g Gomega) {
			expectJobStreamReady(g, collectorNS, collectorPods, replicas)
		}, timeout, interval).Should(Succeed())
	})

	It("rejects a token signed by another key", func() {
		clusterID, err := kubeSystemUID()
		Expect(err).NotTo(HaveOccurred())

		By("installing a third agent with a token from another key set")
		private, _, err := newKeySet(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		badToken, err := signTokenWith(private, "--tenant-id", badTenant)
		Expect(err).NotTo(HaveOccurred())
		Expect(helmInstall(badAgentRelease, badAgentNS,
			"--set", "mode=remote-nats",
			"--set", "collector.enabled=false",
			"--set", "agent.tenantId="+badTenant,
			"--set", "agent.clusterName="+clusterName,
			"--set", "agent.transport.natsUrl=nats://"+natsService+"."+collectorNS+":4222",
			"--set", "agent.report.window="+reportWindow,
			"--set", "agent.token.value="+badToken,
		)).To(Succeed())

		By("waiting for the rejected login in the collector log")
		Eventually(func(g Gomega) {
			out, err := utils.Kubectl("-n", collectorNS, "logs", "-l", collectorPods, "-c", container, "--tail=-1")
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(out).To(ContainSubstring("login rejected"))
		}, timeout, interval).Should(Succeed())

		By("checking that no report of tenant " + badTenant + " arrives in two report windows")
		Consistently(func(g Gomega) {
			g.Expect(tenantLinesOf(g, badTenant, clusterID)).To(BeEmpty())
		}, "25s", interval).Should(Succeed())
	})

	It("receives reports over NATS", func() {
		clusterID, err := kubeSystemUID()
		Expect(err).NotTo(HaveOccurred())
		Expect(clusterID).NotTo(BeEmpty())

		Eventually(func(g Gomega) {
			g.Expect(tenantLines(g, clusterID)).To(ContainElement(HaveField("ClusterName", clusterName)))
		}, timeout, interval).Should(Succeed())
	})

	It("receives reports over wss:// through the Ingress", func() {
		clusterID, err := kubeSystemUID()
		Expect(err).NotTo(HaveOccurred())

		Eventually(func(g Gomega) {
			g.Expect(tenantLinesOf(g, wssTenant, clusterID)).To(ContainElement(HaveField("ClusterName", clusterName)))
		}, timeout, interval).Should(Succeed())
	})

	It("routes the HTTP port and the WebSocket port on two hosts", func() {
		out, err := utils.Kubectl("-n", collectorNS, "get", "ingress", "-o",
			`jsonpath={range .items[*]}{.spec.rules[0].host}={.spec.rules[0].http.paths[0].backend.service.name}:{.spec.rules[0].http.paths[0].backend.service.port.name}{"\n"}{end}`)
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Fields(out)).To(ConsistOf(
			natsHost+"="+natsService+":websocket",
			apiHost+"="+collectorRelease+"-collector:http",
		))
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

		By("waiting for new reports")
		Eventually(func(g Gomega) {
			var fresh []string
			for _, l := range tenantLines(g, clusterID) {
				if !seen[l.ID] {
					fresh = append(fresh, l.ID)
				}
			}
			g.Expect(fresh).NotTo(BeEmpty(), "no new reports after the restart")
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
