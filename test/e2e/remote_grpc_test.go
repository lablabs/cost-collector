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

var _ = Describe("remote-grpc mode", Ordered, func() {
	const (
		collectorRelease = "cost-collector"
		collectorNS      = "cost-collector-central"
		collectorSvc     = collectorRelease + "-collector"
		agentRelease     = "cost-agent"
		agentNS          = "cost-agent-e2e"

		host        = "cost.e2e.local"
		tlsSecret   = "cost-e2e-tls"
		caSecret    = "cost-e2e-ca"
		tenant      = "e2e"
		clusterName = "kind-e2e"
		// renovate: datasource=docker depName=fullstorydev/grpcurl
		grpcurlImage  = "fullstorydev/grpcurl:v1.9.3"
		traefikNS     = "traefik"
		traefikSvc    = "traefik"
		collectorPods = "app.kubernetes.io/component=collector"
		agentPods     = "app.kubernetes.io/component=agent"
		// Three collector pods form one embedded NATS cluster for the jobs.
		replicas = 3
	)

	var traefikIP string

	BeforeAll(func() {
		By("creating a self-signed CA and a server certificate for " + host)
		pki, err := newTestPKI(GinkgoT().TempDir(), host)
		Expect(err).NotTo(HaveOccurred())

		By("finding the Traefik Service ClusterIP")
		out, err := utils.Kubectl("-n", traefikNS, "get", "service", traefikSvc, "-o", "jsonpath={.spec.clusterIP}")
		Expect(err).NotTo(HaveOccurred())
		traefikIP = strings.TrimSpace(out)
		Expect(traefikIP).NotTo(BeEmpty())

		By("creating the TLS Secret and the CA Secret")
		for _, ns := range []string{collectorNS, agentNS} {
			Expect(utils.KubectlApply("create", "namespace", ns)).To(Succeed())
		}
		Expect(utils.KubectlApply("-n", collectorNS, "create", "secret", "tls", tlsSecret,
			"--cert", pki.CertFile, "--key", pki.KeyFile)).To(Succeed())
		Expect(utils.KubectlApply("-n", agentNS, "create", "secret", "generic", caSecret,
			"--from-file=ca.crt="+pki.CAFile)).To(Succeed())
		caPEM, err := os.ReadFile(pki.CAFile)
		Expect(err).NotTo(HaveOccurred())
		caSum := fmt.Sprintf("%x", sha256.Sum256(caPEM))

		By("installing the collector with 3 pods, a gRPC Ingress and the public JWK set")
		_, publicJWKS, err := authKeys()
		Expect(err).NotTo(HaveOccurred())
		seed, err := devIssuerSeed()
		Expect(err).NotTo(HaveOccurred())
		Expect(helmInstall(collectorRelease, collectorNS,
			"--set", "mode=remote-grpc",
			"--set", "agent.enabled=false",
			"--set-file", "collector.ingest.auth.jwks.value="+publicJWKS,
			// The agent verifier and both API verifiers share one JWK set. The roles keep the tokens apart.
			"--set", "collector.analyticsApi.enabled=true",
			"--set-file", "collector.analyticsApi.auth.jwks.value="+publicJWKS,
			"--set", "collector.dataApi.enabled=true",
			"--set-file", "collector.dataApi.auth.jwks.value="+publicJWKS,
			"--set", fmt.Sprintf("collector.replicaCount=%d", replicas),
			"--set", "collector.nats.issuerSeed.value="+seed,
			// Traefik 3.7 ignores appProtocol kubernetes.io/h2c on Ingress backends; it needs this annotation.
			"--set", `collector.service.annotations.traefik\.ingress\.kubernetes\.io/service\.serversscheme=h2c`,
			"--set", "collector.grpc.ingress.enabled=true",
			"--set", "collector.grpc.ingress.className=traefik",
			"--set", "collector.grpc.ingress.hosts[0]="+host,
			"--set", "collector.grpc.ingress.tls[0].secretName="+tlsSecret,
			"--set", "collector.grpc.ingress.tls[0].hosts[0]="+host,
		)).To(Succeed())

		By("installing the agent with TLS and a signed token")
		token, err := signToken("--tenant-id", tenant)
		Expect(err).NotTo(HaveOccurred())
		Expect(helmInstall(agentRelease, agentNS,
			"--set", "mode=remote-grpc",
			"--set", "collector.enabled=false",
			"--set", "agent.tenantId="+tenant,
			"--set", "agent.clusterName="+clusterName,
			"--set", "agent.transport.collectorEndpoint=dns:///"+host+":443",
			"--set", "agent.transport.tls=true",
			"--set", "agent.transport.caSecret.name="+caSecret,
			"--set", "agent.report.window="+reportWindow,
			"--set", "agent.token.value="+token,
			"--set", "agent.hostAliases[0].ip="+traefikIP,
			"--set", "agent.hostAliases[0].hostnames[0]="+host,
			// A new CA on each run restarts the agent, so it loads the new CA file.
			"--set", "agent.podAnnotations.e2e/ca-sha256="+caSum,
		)).To(Succeed())
	})

	AfterAll(func() {
		dumpLogs(collectorNS, collectorPods)
		dumpLogs(agentNS, agentPods)
		dumpLogs(traefikNS, "app.kubernetes.io/name=traefik")
		helmUninstall(agentRelease, agentNS)
		helmUninstall(collectorRelease, collectorNS)
	})

	It("starts the job stream", func() {
		Eventually(func(g Gomega) {
			expectJobStreamReady(g, collectorNS, collectorPods, replicas)
		}, timeout, interval).Should(Succeed())
	})

	It("forms a JetStream cluster", func() {
		Eventually(func(g Gomega) {
			logs, err := collectorLogs(collectorNS, collectorPods)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(logs).To(ContainElement(ContainSubstring("JetStream cluster new metadata leader")))
		}, timeout, interval).Should(Succeed())
	})

	It("receives reports through the ingress", func() {
		clusterID, err := kubeSystemUID()
		Expect(err).NotTo(HaveOccurred())
		Expect(clusterID).NotTo(BeEmpty())

		Eventually(func(g Gomega) {
			lines, err := collectorReceived(collectorNS, collectorPods)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(lines).To(ContainElement(And(
				HaveField("Transport", "grpc"),
				HaveField("TenantID", tenant),
				HaveField("ClusterID", clusterID),
				HaveField("ClusterName", clusterName),
			)))
		}, timeout, interval).Should(Succeed())
	})

	// grpcurlReport runs one Report call with token in a grpcurl pod named pod and returns the grpcurl output.
	grpcurlReport := func(pod, token string) string {
		manifest := fmt.Sprintf(`apiVersion: v1
kind: Pod
metadata:
  name: %[1]s
  namespace: %[2]s
spec:
  restartPolicy: Never
  hostAliases:
    - ip: %[3]q
      hostnames: [%[4]q]
  containers:
    - name: grpcurl
      image: %[5]s
      args:
        - -cacert=/ca/ca.crt
        - -H
        - "authorization: Bearer %[7]s"
        - -d
        - "{}"
        - %[4]s:443
        - cost.v1.IngestService/Report
      volumeMounts:
        - name: ca
          mountPath: /ca
          readOnly: true
  volumes:
    - name: ca
      secret:
        secretName: %[6]s
`, pod, agentNS, traefikIP, host, grpcurlImage, caSecret, token)
		By("deleting the grpcurl pod " + pod + " from an earlier run")
		_, err := utils.Kubectl("-n", agentNS, "delete", "pod", pod, "--ignore-not-found", "--wait=true")
		Expect(err).NotTo(HaveOccurred())
		_, err = utils.KubectlInput(manifest, "apply", "-f", "-")
		Expect(err).NotTo(HaveOccurred())
		DeferCleanup(func() {
			_, _ = utils.Kubectl("-n", agentNS, "delete", "pod", pod, "--wait=false")
		})

		Eventually(func(g Gomega) {
			phase, err := utils.Kubectl("-n", agentNS, "get", "pod", pod, "-o", "jsonpath={.status.phase}")
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(phase).To(BeElementOf("Succeeded", "Failed"))
		}, timeout, interval).Should(Succeed())

		out, err := utils.Kubectl("-n", agentNS, "logs", pod)
		Expect(err).NotTo(HaveOccurred())
		_, _ = fmt.Fprintf(GinkgoWriter, "grpcurl output of %s:\n%s\n", pod, out)
		return out
	}

	It("rejects a call without a valid token", func() {
		Expect(grpcurlReport("grpcurl-unauthenticated", "not-a-jwt")).To(ContainSubstring("Unauthenticated"))
	})

	It("rejects a token signed by another key", func() {
		private, _, err := newKeySet(GinkgoT().TempDir())
		Expect(err).NotTo(HaveOccurred())
		token, err := signTokenWith(private, "--tenant-id", tenant)
		Expect(err).NotTo(HaveOccurred())
		Expect(grpcurlReport("grpcurl-other-key", token)).To(ContainSubstring("Unauthenticated"))
	})

	It("rejects a token with the wrong role", func() {
		token, err := signToken("--tenant-id", tenant, "--role", "admin")
		Expect(err).NotTo(HaveOccurred())
		Expect(grpcurlReport("grpcurl-wrong-role", token)).To(ContainSubstring("Unauthenticated"))
	})

	// apiGet calls GET path of the HTTP APIs from a curl pod and returns the status code and the body.
	apiGet := func(path, token string) (int, string) {
		args := []string{"-w", "\nHTTP_STATUS:%{http_code}", "http://" + collectorSvc + "." + collectorNS + ":8080" + path}
		if token != "" {
			args = append([]string{"-H", "Authorization: Bearer " + token}, args...)
		}
		out, err := curlInCluster(collectorNS, args...)
		Expect(err).NotTo(HaveOccurred(), out)
		i := strings.LastIndex(out, "\nHTTP_STATUS:")
		Expect(i).To(BeNumerically(">=", 0), out)
		var code int
		_, err = fmt.Sscanf(out[i:], "\nHTTP_STATUS:%d", &code)
		Expect(err).NotTo(HaveOccurred(), out)
		return code, out[:i]
	}

	It("returns the tenants of a reader token from the analytics API", func() {
		token, err := signToken("--tenant-id", "e2e", "--tenant-id", "other", "--role", "cost-reader")
		Expect(err).NotTo(HaveOccurred())
		code, body := apiGet("/api/v1/analytics/whoami", token)
		Expect(code).To(Equal(200), body)
		var who struct {
			Tenants []string `json:"tenants"`
		}
		Expect(json.Unmarshal([]byte(body), &who)).To(Succeed(), body)
		Expect(who.Tenants).To(Equal([]string{"e2e", "other"}))
	})

	It("accepts a user token only on the data API", func() {
		token, err := signToken("--tenant-id", "e2e", "--role", "cost-user")
		Expect(err).NotTo(HaveOccurred())
		code, body := apiGet("/api/v1/data/whoami", token)
		Expect(code).To(Equal(200), body)
		code, body = apiGet("/api/v1/analytics/whoami", token)
		Expect(code).To(Equal(401), body)
	})

	It("rejects a reader token on the data API", func() {
		token, err := signToken("--tenant-id", "e2e", "--role", "cost-reader")
		Expect(err).NotTo(HaveOccurred())
		code, body := apiGet("/api/v1/data/whoami", token)
		Expect(code).To(Equal(401), body)
	})

	It("rejects an API call without a token", func() {
		code, body := apiGet("/api/v1/analytics/whoami", "")
		Expect(code).To(Equal(401), body)
	})

	It("rejects an agent token on both APIs", func() {
		token, err := signToken("--tenant-id", tenant, "--role", "cost-agent")
		Expect(err).NotTo(HaveOccurred())
		for _, path := range []string{"/api/v1/analytics/whoami", "/api/v1/data/whoami"} {
			code, body := apiGet(path, token)
			Expect(code).To(Equal(401), path+": "+body)
		}
	})

	It("serves the Swagger document without a token", func() {
		raw := fmt.Sprintf("/api/v1/namespaces/%s/services/http:%s:http/proxy/api/docs/swagger.json", collectorNS, collectorSvc)
		out, err := utils.Kubectl("get", "--raw", raw)
		Expect(err).NotTo(HaveOccurred())
		var doc struct {
			BasePath string `json:"basePath"`
		}
		Expect(json.Unmarshal([]byte(out), &doc)).To(Succeed(), out)
		Expect(doc.BasePath).To(Equal("/api/v1"))
	})
})
