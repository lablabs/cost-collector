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
		collectorNS      = authorizerNS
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
		// unavailableReason is in each agent log line of a send without a decision.
		unavailableReason = `reason":"collector_unavailable"`

		// remote-nats has no gRPC listener in the chart. extraArgs adds one; the agent reaches it on the pod DNS name.
		grpcPort      = 9090
		collectorSvc  = collectorRelease + "-collector"
		collectorPod  = collectorSvc + "-0"
		headlessSvc   = collectorSvc + "-headless"
		natsService   = collectorSvc + "-nats"
		collectorPods = "app.kubernetes.io/component=collector"
		agentPods     = "app.kubernetes.io/component=agent"
		// fastThreshold is the threshold of the deny agent and the NATS agent. It keeps the deny case fast.
		fastThreshold = "2"
		// grpcThreshold is the threshold of the gRPC agent in the outage cases. With the retries after 1, 2, 4
		// and 8 s, five failed sends in a row take 15 s, so a short outage cannot make the check fail.
		grpcThreshold = "5"
	)

	grpcEndpoint := fmt.Sprintf("dns:///%s.%s.%s.svc:%d", collectorPod, headlessSvc, collectorNS, grpcPort)

	// agentArgs returns the helm arguments of an agent with transport arguments and token.
	agentArgs := func(token, threshold string, transport ...string) []string {
		args := []string{
			"--set", "collector.enabled=false",
			"--set", "agent.tenantId=" + tenant,
			"--set", "agent.clusterName=" + clusterName,
			"--set", "agent.report.window=" + reportWindow,
			"--set", "agent.readyFailureThreshold=" + threshold,
			"--set", "agent.token.value=" + token,
		}
		return append(args, transport...)
	}

	grpcAgent := func(token, threshold string) []string {
		return agentArgs(token, threshold, "--set", "mode=remote-grpc", "--set", "agent.transport.collectorEndpoint="+grpcEndpoint)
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
		Expect(helmInstall(grpcAgentRelease, grpcAgentNS, grpcAgent(grpcToken, grpcThreshold)...)).To(Succeed())
		Expect(helmInstall(natsAgentRelease, natsAgentNS, agentArgs(natsToken, fastThreshold,
			"--set", "mode=remote-nats",
			"--set", "agent.transport.natsUrl=nats://"+natsService+"."+collectorNS+":4222",
		)...)).To(Succeed())
	})

	AfterAll(func() {
		dumpLogs(collectorNS, collectorPods)
		dumpLogs(collectorNS, "app.kubernetes.io/name="+authorizerName)
		dumpLogs(grpcAgentNS, agentPods)
		dumpLogs(natsAgentNS, agentPods)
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
		// Register the cleanup before the install, so a failed install is still removed.
		// Dump the logs before the uninstall, then remove the agent, so it stops its retries.
		DeferCleanup(func() {
			dumpLogs(denyAgentNS, agentPods)
			helmUninstall(denyAgentRelease, denyAgentNS)
		})
		Expect(helmInstallNoWait(denyAgentRelease, denyAgentNS, grpcAgent(unknownToken, fastThreshold)...)).To(Succeed())

		Eventually(func(g Gomega) {
			ready, err := agentReady(denyAgentNS)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(ready).To(BeFalse())
			log := agentLogs(g, denyAgentNS)
			g.Expect(log).To(ContainSubstring(`reason":"token_rejected"`))
			g.Expect(log).To(MatchRegexp(`"msg":"agent not ready".*"reason":"token_rejected"`))
		}, 90*time.Second, interval).Should(Succeed())
	})

	It("short authorizer outage keeps the agent ready", func() {
		seen := reportIDs(Default, "grpc")
		failedBefore := strings.Count(agentLogs(Default, grpcAgentNS), unavailableReason)

		By("watching the Ready condition of the gRPC agent every second until the spec ends")
		w := watchReady(grpcAgentNS)
		DeferCleanup(func() { _, _ = w.stop() })

		By("stopping the authorizer until the agent logs a failed send, and for at least 5 s")
		Expect(scaleAuthorizer(0)).To(Succeed())
		stopped := time.Now()
		Eventually(func(g Gomega) {
			g.Expect(strings.Count(agentLogs(g, grpcAgentNS), unavailableReason)).To(BeNumerically(">", failedBefore))
		}, 30*time.Second, time.Second).Should(Succeed(), "the outage did not hit a send")
		time.Sleep(time.Until(stopped.Add(5 * time.Second)))
		Expect(scaleAuthorizer(1)).To(Succeed())

		By("waiting for a new accepted report and 10 s more")
		expectNewReport(seen, timeout)
		time.Sleep(10 * time.Second)
		samples, notReady := w.stop()
		Expect(samples).To(BeNumerically(">", 10))
		Expect(notReady).To(BeEmpty(), "the agent was not ready during or after the outage")
	})

	It("long authorizer outage makes the agent not ready, then ready again", func() {
		By("stopping the authorizer")
		Expect(scaleAuthorizer(0)).To(Succeed())
		Eventually(func(g Gomega) {
			ready, err := agentReady(grpcAgentNS)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(ready).To(BeFalse())
			log := agentLogs(g, grpcAgentNS)
			g.Expect(log).To(ContainSubstring(unavailableReason))
			g.Expect(log).To(MatchRegexp(`"msg":"agent not ready".*"reason":"collector_unavailable"`))
		}, 2*time.Minute, interval).Should(Succeed())

		By("starting the authorizer again")
		Expect(scaleAuthorizer(1)).To(Succeed())
		Eventually(func(g Gomega) {
			ready, err := agentReady(grpcAgentNS)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(ready).To(BeTrue())
		}, 3*time.Minute, interval).Should(Succeed())
		Expect(agentLogs(Default, grpcAgentNS)).To(ContainSubstring(`"msg":"agent ready again"`))
	})
})
