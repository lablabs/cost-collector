//go:build e2e

package e2e

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/lablabs/cost-collector/test/utils"
)

var _ = Describe("ClickHouse storage", Ordered, func() {
	const (
		release   = "cost-ch"
		namespace = "cost-ch-e2e"
	)

	// collectorPod returns the name of the one local-grpc pod.
	collectorPod := func() string {
		out, err := utils.Kubectl("-n", namespace, "get", "pods", "-l", localSelector,
			"-o", "jsonpath={.items[0].metadata.name}")
		Expect(err).NotTo(HaveOccurred())
		return strings.TrimSpace(out)
	}

	// queryCount runs a SELECT count() query and returns the number.
	queryCount := func(sql string) (int, error) {
		out, err := clickhouseQuery(sql)
		if err != nil {
			return 0, err
		}
		return strconv.Atoi(out)
	}

	BeforeAll(func() {
		By("deploying ClickHouse")
		manifest, err := os.ReadFile(filepath.Join(utils.ProjectDir(), "test", "k8s", "clickhouse.yaml"))
		Expect(err).NotTo(HaveOccurred())
		rendered := strings.ReplaceAll(string(manifest), "${CLICKHOUSE_IMAGE}", clickhouseImage())
		_, err = utils.KubectlInput(rendered, "apply", "-f", "-")
		Expect(err).NotTo(HaveOccurred())
		_, err = utils.Kubectl("-n", "clickhouse", "rollout", "status", "deployment/clickhouse", "--timeout=3m")
		Expect(err).NotTo(HaveOccurred())

		By("copying the Secret into the release namespace")
		_, err = utils.Kubectl("create", "namespace", namespace)
		Expect(err).To(Or(BeNil(), MatchError(ContainSubstring("AlreadyExists"))))
		Expect(utils.KubectlApply("-n", namespace, "create", "secret", "generic", "ch-creds",
			"--from-literal=username=cost", "--from-literal=password=e2e-p@ss")).To(Succeed())

		By("installing the Helm chart in local-grpc mode with ClickHouse")
		Expect(helmInstall(release, namespace,
			"--set", "mode=local-grpc",
			"--set", "agent.report.window="+reportWindow,
			"--set", "collector.clickhouse.url=clickhouse://clickhouse.clickhouse:9000",
			"--set", "collector.clickhouse.existingSecret=ch-creds",
		)).To(Succeed())
	})

	AfterAll(func() {
		dumpLogs(namespace, localSelector)
		helmUninstall(release, namespace)
		if !skipCleanup() {
			_, _ = utils.Kubectl("delete", "namespace", "clickhouse", "--wait=false")
		}
	})

	It("runs the migration in the init container", func() {
		out, err := utils.Kubectl("-n", namespace, "get", "pod", collectorPod(), "-o",
			`jsonpath={.status.initContainerStatuses[?(@.name=="migrate")].state.terminated.exitCode}`)
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.TrimSpace(out)).To(Equal("0"))

		logs, err := utils.Kubectl("-n", namespace, "logs", collectorPod(), "-c", "migrate")
		Expect(err).NotTo(HaveOccurred())
		Expect(logs).To(ContainSubstring("migration applied"))
		Expect(logs).To(MatchRegexp(`"version":\s*1\b`))
	})

	It("creates the tables", func() {
		out, err := clickhouseQuery("SHOW TABLES FROM k8s_cost")
		Expect(err).NotTo(HaveOccurred())
		Expect(strings.Fields(out)).To(ConsistOf(
			"goose_db_version", "pod_usage", "node_usage", "namespace_info", "report_log",
			"ec2_spot_prices", "ec2_ondemand_prices"))
		Expect(out).NotTo(ContainSubstring("_migration_lock"))
	})

	It("takes the fast path on a restart", func() {
		old := collectorPod()
		_, err := utils.Kubectl("-n", namespace, "delete", "pod", old, "--wait=true")
		Expect(err).NotTo(HaveOccurred())

		var pod string
		Eventually(func(g Gomega) {
			out, err := utils.Kubectl("-n", namespace, "get", "pods", "-l", localSelector,
				"-o", `jsonpath={range .items[*]}{.metadata.name}{"|"}{.status.phase}{"|"}{range .status.conditions[?(@.type=="Ready")]}{.status}{end}{"\n"}{end}`)
			g.Expect(err).NotTo(HaveOccurred())
			fields := strings.Split(strings.TrimSpace(out), "|")
			g.Expect(fields).To(HaveLen(3))
			g.Expect(fields[0]).NotTo(Equal(old))
			g.Expect(fields[2]).To(Equal("True"))
			pod = fields[0]
		}, timeout, interval).Should(Succeed())

		logs, err := utils.Kubectl("-n", namespace, "logs", pod, "-c", "migrate")
		Expect(err).NotTo(HaveOccurred())
		Expect(logs).To(ContainSubstring("schema up to date"))
		Expect(logs).NotTo(ContainSubstring("migration lock taken"))
	})

	It("stores the Pods of the cluster with the tenant", func() {
		clusterID, err := kubeSystemUID()
		Expect(err).NotTo(HaveOccurred())
		Eventually(func(g Gomega) {
			n, err := queryCount("SELECT count() FROM k8s_cost.pod_usage FINAL WHERE tenant_id='local' AND cluster_id='" +
				clusterID + "' AND namespace='kube-system'")
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(n).To(BeNumerically(">", 0))
		}, timeout, interval).Should(Succeed())
	})

	It("stores the Nodes", func() {
		out, err := utils.Kubectl("get", "nodes", "-o", "name")
		Expect(err).NotTo(HaveOccurred())
		nodes := len(strings.Fields(out))
		Expect(nodes).To(BeNumerically(">", 0))

		Eventually(func(g Gomega) {
			n, err := queryCount("SELECT uniqExact(node_uid) FROM k8s_cost.node_usage FINAL WHERE tenant_id='local'")
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(n).To(Equal(nodes))
		}, timeout, interval).Should(Succeed())

		n, err := queryCount("SELECT count() FROM k8s_cost.node_usage FINAL WHERE tenant_id='local' AND instance_id != ''")
		Expect(err).NotTo(HaveOccurred())
		Expect(n).To(BeZero(), "kind has no AWS provider ID, so instance_id is empty")
	})

	It("logs each chunk", func() {
		clusterID, err := kubeSystemUID()
		Expect(err).NotTo(HaveOccurred())
		Eventually(func(g Gomega) {
			n, err := queryCount("SELECT count() FROM k8s_cost.report_log FINAL WHERE tenant_id='local'")
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(n).To(BeNumerically(">", 0))
		}, timeout, interval).Should(Succeed())

		n, err := queryCount("SELECT count() FROM k8s_cost.report_log FINAL WHERE tenant_id='local' AND NOT startsWith(report_id, '" + clusterID + "')")
		Expect(err).NotTo(HaveOccurred())
		Expect(n).To(BeZero(), "every report_id starts with the cluster ID")
	})
})
