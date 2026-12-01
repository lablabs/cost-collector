//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/lablabs/cost-collector/test/utils"
)

const (
	releaseName      = "cost-collector"
	releaseNamespace = "cost-collector-e2e"
	workloadNS       = "e2e-workload"
	collectorService = "cost-collector-collector"
	// localSelector selects the local-grpc pod. It holds the collector and the agent.
	localSelector  = "app.kubernetes.io/component=local"
	agentContainer = "cost-agent"
)

// record is one "pod record" or "node record" log line of the cost-agent (zap JSON encoder).
type record struct {
	Msg       string `json:"msg"`
	Change    string `json:"change"`
	UID       string `json:"uid"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
	NodeName  string `json:"node_name"`
	Phase     string `json:"phase"`
	DeletedAt string `json:"deleted_at"`
}

// agentRecords returns the Pod and Node records from the cost-agent logs.
func agentRecords() ([]record, error) {
	out, err := utils.Kubectl("-n", releaseNamespace, "logs", "-l", localSelector, "-c", agentContainer, "--tail=-1")
	if err != nil {
		return nil, err
	}
	var records []record
	for _, line := range strings.Split(out, "\n") {
		var r record
		if json.Unmarshal([]byte(line), &r) == nil && (r.Msg == "pod record" || r.Msg == "node record") {
			records = append(records, r)
		}
	}
	return records, nil
}

var _ = Describe("cost-agent watcher", Ordered, func() {
	BeforeAll(func() {
		By("installing the Helm chart in local-grpc mode")
		Expect(helmInstall(releaseName, releaseNamespace,
			"--set", "mode=local-grpc",
			"--set", "agent.transport.sendInterval="+sendInterval,
		)).To(Succeed())

		_, err := utils.Kubectl("create", "namespace", workloadNS)
		Expect(err).NotTo(HaveOccurred())
	})

	AfterAll(func() {
		dumpLogs(releaseNamespace, localSelector)
		if !skipCleanup() {
			_, _ = utils.Kubectl("delete", "namespace", workloadNS, "--wait=false")
		}
		helmUninstall(releaseName, releaseNamespace)
	})

	It("serves the collector health endpoint", func() {
		raw := fmt.Sprintf("/api/v1/namespaces/%s/services/http:%s:http/proxy/readyz", releaseNamespace, collectorService)
		out, err := utils.Kubectl("get", "--raw", raw)
		Expect(err).NotTo(HaveOccurred())
		Expect(out).To(Equal("ok"))
	})

	It("logs a Node added record", func() {
		Eventually(func(g Gomega) {
			records, err := agentRecords()
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(records).To(ContainElement(And(HaveField("Msg", "node record"), HaveField("Change", "added"))))
		}, timeout, interval).Should(Succeed())
	})

	It("logs the Pod lifecycle", func() {
		By("creating a workload")
		_, err := utils.Kubectl("-n", workloadNS, "create", "deployment", "web", "--image=registry.k8s.io/pause:3.10")
		Expect(err).NotTo(HaveOccurred())

		var uid string
		Eventually(func(g Gomega) {
			records, err := agentRecords()
			g.Expect(err).NotTo(HaveOccurred())
			for _, r := range records {
				if r.Msg == "pod record" && r.Change == "added" && r.Namespace == workloadNS && strings.HasPrefix(r.Name, "web-") {
					uid = r.UID
					break
				}
			}
			g.Expect(uid).NotTo(BeEmpty())
			g.Expect(records).To(ContainElement(And(HaveField("UID", uid), HaveField("NodeName", Not(BeEmpty())), HaveField("Phase", "Running"))))
		}, timeout, interval).Should(Succeed())

		By("deleting the Deployment")
		_, err = utils.Kubectl("-n", workloadNS, "delete", "deployment", "web", "--wait=true")
		Expect(err).NotTo(HaveOccurred())

		var podRecords []record
		Eventually(func(g Gomega) {
			records, err := agentRecords()
			g.Expect(err).NotTo(HaveOccurred())
			podRecords = nil
			for _, r := range records {
				if r.UID == uid {
					podRecords = append(podRecords, r)
				}
			}
			g.Expect(podRecords).To(ContainElement(HaveField("DeletedAt", Not(BeEmpty()))))
			g.Expect(podRecords).To(ContainElement(HaveField("Change", "removed")))
			// Each trigger change happens once: added, node_name set, phase Running,
			// deleted_at set, terminal phase, removed. So 6 is the maximum.
			g.Expect(len(podRecords)).To(BeNumerically("<=", 6))
		}, timeout, interval).Should(Succeed())
		for _, r := range podRecords {
			_, _ = fmt.Fprintf(GinkgoWriter, "pod record: %+v\n", r)
		}
	})
})
