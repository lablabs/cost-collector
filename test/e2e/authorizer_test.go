//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/lablabs/cost-collector/test/utils"
)

var _ = Describe("custom auth mode", Ordered, func() {
	const (
		// The agent ClusterRole has the release name, so each agent release name is unique in the suite.
		collectorRelease = "cost-collector-custom"
		collectorNS      = "cost-collector-custom"
		grpcAgentRelease = "cost-agent-custom-grpc"
		grpcAgentNS      = "cost-agent-custom-grpc"
		natsAgentRelease = "cost-agent-custom-nats"
		natsAgentNS      = "cost-agent-custom-nats"
		denyAgentRelease = "cost-agent-custom-deny"
		denyAgentNS      = "cost-agent-custom-deny"

		tenant      = "t-custom"
		clusterName = "kind-e2e-custom"
		// The fake authorizer knows these opaque tokens. Any other token gets DENY.
		grpcToken    = "e2e-grpc-agent-token"
		natsToken    = "e2e-nats-agent-token"
		readerToken  = "e2e-reader-token"
		unknownToken = "e2e-unknown-token"

		// remote-nats has no gRPC listener in the chart. extraArgs adds one; the agent reaches it on the pod DNS name.
		grpcPort      = 9090
		collectorSvc  = collectorRelease + "-collector"
		collectorPod  = collectorSvc + "-0"
		headlessSvc   = collectorSvc + "-headless"
		natsService   = collectorSvc + "-nats"
		collectorPods = "app.kubernetes.io/component=collector"
		agentPods     = "app.kubernetes.io/component=agent"
		// readyFailureThreshold keeps the not-ready cases fast.
		readyFailureThreshold = "2"
	)

	grpcEndpoint := fmt.Sprintf("dns:///%s.%s.%s.svc:%d", collectorPod, headlessSvc, collectorNS, grpcPort)

	// agentArgs returns the helm arguments of an agent with transport arguments and token.
	agentArgs := func(token string, transport ...string) []string {
		args := []string{
			"--set", "collector.enabled=false",
			"--set", "agent.tenantId=" + tenant,
			"--set", "agent.clusterName=" + clusterName,
			"--set", "agent.report.window=" + reportWindow,
			"--set", "agent.readyFailureThreshold=" + readyFailureThreshold,
			"--set", "agent.token.value=" + token,
		}
		return append(args, transport...)
	}

	grpcAgent := func(token string) []string {
		return agentArgs(token, "--set", "mode=remote-grpc", "--set", "agent.transport.collectorEndpoint="+grpcEndpoint)
	}

	BeforeAll(func() {
		By("deploying the fake authorizer")
		Expect(deployAuthorizer(collectorNS, map[string]string{
			grpcToken:   tenant,
			natsToken:   tenant,
			readerToken: tenant,
		})).To(Succeed())

		By("installing the collector in remote-nats with a gRPC listener, ingest and analytics API in mode custom")
		seed, err := devIssuerSeed()
		Expect(err).NotTo(HaveOccurred())
		Expect(helmInstall(collectorRelease, collectorNS,
			"--set", "mode=remote-nats",
			"--set", "agent.enabled=false",
			"--set", "collector.nats.issuerSeed.value="+seed,
			"--set", "collector.ingest.auth.mode=custom",
			"--set", "collector.analyticsApi.enabled=true",
			"--set", "collector.analyticsApi.auth.mode=custom",
			"--set", "collector.authorizer.address=dns:///"+authorizerName+"."+collectorNS+".svc:50051",
			"--set", "collector.authorizer.tokenSecret.name="+authorizerSecret,
			"--set", "collector.authorizer.insecure=true",
			"--set", "collector.authorizer.timeout=1s",
			"--set", fmt.Sprintf("collector.extraArgs[0]=--ingest-grpc-listen=tcp://:%d", grpcPort),
		)).To(Succeed())

		By("installing a gRPC agent and a NATS agent with known tokens")
		Expect(helmInstall(grpcAgentRelease, grpcAgentNS, grpcAgent(grpcToken)...)).To(Succeed())
		Expect(helmInstall(natsAgentRelease, natsAgentNS, agentArgs(natsToken,
			"--set", "mode=remote-nats",
			"--set", "agent.transport.natsUrl=nats://"+natsService+"."+collectorNS+":4222",
		)...)).To(Succeed())
	})

	AfterAll(func() {
		dumpLogs(collectorNS, collectorPods)
		dumpLogs(collectorNS, "app.kubernetes.io/name="+authorizerName)
		dumpLogs(grpcAgentNS, agentPods)
		dumpLogs(natsAgentNS, agentPods)
		dumpLogs(denyAgentNS, agentPods)
		helmUninstall(denyAgentRelease, denyAgentNS)
		helmUninstall(natsAgentRelease, natsAgentNS)
		helmUninstall(grpcAgentRelease, grpcAgentNS)
		helmUninstall(collectorRelease, collectorNS)
	})

	// reportIDs returns the IDs of the `received` lines of the tenant with transport.
	reportIDs := func(g Gomega, transport string) []string {
		lines, err := collectorReceived(collectorNS, collectorPods)
		g.Expect(err).NotTo(HaveOccurred())
		var ids []string
		for _, l := range lines {
			if l.TenantID == tenant && l.Transport == transport && l.ClusterName == clusterName {
				ids = append(ids, l.ID)
			}
		}
		return ids
	}

	// expectNewReport waits for a gRPC report whose ID is not in seen.
	expectNewReport := func(seen []string, within time.Duration) {
		Eventually(func(g Gomega) {
			g.Expect(reportIDs(g, "grpc")).To(ContainElement(Not(BeElementOf(seen))))
		}, within, interval).Should(Succeed())
	}

	// agentLogs returns the log of the agent pods in ns.
	agentLogs := func(g Gomega, ns string) string {
		out, err := utils.Kubectl("-n", ns, "logs", "-l", agentPods, "--tail=-1")
		g.Expect(err).NotTo(HaveOccurred())
		return out
	}

	It("gRPC agent with a known token reports", func() {
		Eventually(func(g Gomega) {
			g.Expect(reportIDs(g, "grpc")).NotTo(BeEmpty())
		}, timeout, interval).Should(Succeed())
	})

	It("NATS agent with a known token reports", func() {
		Eventually(func(g Gomega) {
			g.Expect(reportIDs(g, "nats")).NotTo(BeEmpty())
		}, timeout, interval).Should(Succeed())
	})

	// apiGet calls GET path of the HTTP APIs from a curl pod and returns the status code and the body.
	apiGet := func(path, token string) (int, string) {
		args := []string{"-H", "Authorization: Bearer " + token,
			"-w", "\nHTTP_STATUS:%{http_code}", "http://" + collectorSvc + "." + collectorNS + ":8080" + path}
		out, err := curlInCluster(collectorNS, args...)
		Expect(err).NotTo(HaveOccurred(), out)
		i := strings.LastIndex(out, "\nHTTP_STATUS:")
		Expect(i).To(BeNumerically(">=", 0), out)
		var code int
		_, err = fmt.Sscanf(out[i:], "\nHTTP_STATUS:%d", &code)
		Expect(err).NotTo(HaveOccurred(), out)
		return code, out[:i]
	}

	It("analytics API accepts a known token", func() {
		code, body := apiGet("/api/v1/analytics/whoami", readerToken)
		Expect(code).To(Equal(200), body)
		var who struct {
			Tenants []string `json:"tenants"`
		}
		Expect(json.Unmarshal([]byte(body), &who)).To(Succeed(), body)
		Expect(who.Tenants).To(Equal([]string{tenant}))

		code, body = apiGet("/api/v1/analytics/whoami", unknownToken)
		Expect(code).To(Equal(401), body)
	})

	It("denied agent becomes not ready", func() {
		By("installing a gRPC agent with an unknown token, without waiting for it to be ready")
		Expect(helmInstallNoWait(denyAgentRelease, denyAgentNS, grpcAgent(unknownToken)...)).To(Succeed())

		Eventually(func(g Gomega) {
			ready, err := agentReady(denyAgentNS)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(ready).To(BeFalse())
			log := agentLogs(g, denyAgentNS)
			g.Expect(log).To(ContainSubstring(`reason":"token_rejected"`))
			g.Expect(log).To(MatchRegexp(`"msg":"agent not ready".*"reason":"token_rejected"`))
		}, 90*time.Second, interval).Should(Succeed())

		By("removing the denied agent, so it stops its retries")
		helmUninstall(denyAgentRelease, denyAgentNS)
	})

	It("short authorizer outage keeps the agent ready", func() {
		By("waiting for a fresh gRPC report, so the outage starts early in a report window")
		seen := reportIDs(Default, "grpc")
		expectNewReport(seen, timeout)
		seen = reportIDs(Default, "grpc")

		By("stopping the authorizer for 5 s")
		Expect(scaleAuthorizer(collectorNS, 0)).To(Succeed())
		time.Sleep(5 * time.Second)
		Expect(scaleAuthorizer(collectorNS, 1)).To(Succeed())

		Consistently(func(g Gomega) {
			ready, err := agentReady(grpcAgentNS)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(ready).To(BeTrue())
		}, 10*time.Second, interval).Should(Succeed())
		expectNewReport(seen, timeout)
	})

	It("long authorizer outage makes the agent not ready, then ready again", func() {
		By("stopping the authorizer")
		Expect(scaleAuthorizer(collectorNS, 0)).To(Succeed())
		Eventually(func(g Gomega) {
			ready, err := agentReady(grpcAgentNS)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(ready).To(BeFalse())
			log := agentLogs(g, grpcAgentNS)
			g.Expect(log).To(ContainSubstring(`reason":"collector_unavailable"`))
			g.Expect(log).To(MatchRegexp(`"msg":"agent not ready".*"reason":"collector_unavailable"`))
		}, 90*time.Second, interval).Should(Succeed())

		By("starting the authorizer again")
		Expect(scaleAuthorizer(collectorNS, 1)).To(Succeed())
		Eventually(func(g Gomega) {
			ready, err := agentReady(grpcAgentNS)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(ready).To(BeTrue())
		}, 3*time.Minute, interval).Should(Succeed())
		Expect(agentLogs(Default, grpcAgentNS)).To(ContainSubstring(`"msg":"agent ready again"`))
	})
})
