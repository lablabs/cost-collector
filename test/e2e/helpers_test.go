//go:build e2e

package e2e

import (
	"bytes"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/lablabs/cost-collector/test/utils"
)

const (
	chartPath = "charts/cost-collector"

	timeout  = 2 * time.Minute
	interval = 2 * time.Second

	// reportWindow keeps the agent reports frequent, so the suite stays fast.
	reportWindow = "10s"

	// renovate: datasource=docker depName=curlimages/curl
	curlImage = "curlimages/curl:8.23.0"
)

// receivedLine is one `msg="received"` JSON log line of the cost-collector.
type receivedLine struct {
	Transport   string `json:"transport"`
	TenantID    string `json:"tenantID"`
	ClusterID   string `json:"clusterID"`
	ClusterName string `json:"clusterName"`
	ID          string `json:"id"`
	Pods        int    `json:"pods"`
	Nodes       int    `json:"nodes"`
	Chunk       string `json:"chunk"`
}

// collectorReceived returns the `received` lines from the cost-collector container logs in the pods that match selector.
func collectorReceived(ns, selector string) ([]receivedLine, error) {
	out, err := utils.Kubectl("-n", ns, "logs", "-l", selector, "-c", "cost-collector", "--tail=-1")
	if err != nil {
		return nil, err
	}
	var lines []receivedLine
	for _, line := range strings.Split(out, "\n") {
		var l struct {
			Msg string `json:"msg"`
			receivedLine
		}
		if json.Unmarshal([]byte(line), &l) == nil && l.Msg == "received" {
			lines = append(lines, l.receivedLine)
		}
	}
	return lines, nil
}

// collectorLogs returns the full cost-collector container log of each pod that matches selector, by pod name.
func collectorLogs(ns, selector string) (map[string]string, error) {
	out, err := utils.Kubectl("-n", ns, "get", "pods", "-l", selector, "-o", "name")
	if err != nil {
		return nil, err
	}
	logs := map[string]string{}
	for _, pod := range strings.Fields(out) {
		log, err := utils.Kubectl("-n", ns, "logs", pod, "-c", "cost-collector", "--tail=-1")
		if err != nil {
			return nil, err
		}
		logs[strings.TrimPrefix(pod, "pod/")] = log
	}
	return logs, nil
}

// expectJobStreamReady checks that exactly `pods` collector pods match the selector and that each one logs "job stream ready".
func expectJobStreamReady(g Gomega, ns, selector string, pods int) {
	logs, err := collectorLogs(ns, selector)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(logs).To(HaveLen(pods))
	for pod, log := range logs {
		g.Expect(log).To(ContainSubstring("job stream ready"), "pod %s", pod)
	}
}

// kubeSystemUID returns the UID of the kube-system namespace, which the agent uses as the cluster ID.
func kubeSystemUID() (string, error) {
	out, err := utils.Kubectl("get", "namespace", "kube-system", "-o", "jsonpath={.metadata.uid}")
	return strings.TrimSpace(out), err
}

// suiteKeys holds the JWK set files that authKeys creates once for the suite.
var suiteKeys struct {
	once                 sync.Once
	dir, private, public string
	err                  error
}

// authKeys returns the private and public JWK set files of the suite. The first call runs `cost-collector jwks generate`.
func authKeys() (privatePath, publicPath string, err error) {
	suiteKeys.once.Do(func() {
		if suiteKeys.dir, suiteKeys.err = os.MkdirTemp("", "cost-e2e-jwks-"); suiteKeys.err != nil {
			return
		}
		suiteKeys.private, suiteKeys.public, suiteKeys.err = newKeySet(suiteKeys.dir)
	})
	return suiteKeys.private, suiteKeys.public, suiteKeys.err
}

// removeAuthKeys deletes the JWK set files of the suite.
func removeAuthKeys() {
	if suiteKeys.dir != "" {
		_ = os.RemoveAll(suiteKeys.dir)
	}
}

// newKeySet runs `cost-collector jwks generate` into dir and returns the private and public JWK set files.
func newKeySet(dir string) (privatePath, publicPath string, err error) {
	privatePath = filepath.Join(dir, "private.jwks.json")
	publicPath = filepath.Join(dir, "public.jwks.json")
	_, err = collectorOutput("jwks", "generate", "--private-out", privatePath, "--public-out", publicPath)
	return privatePath, publicPath, err
}

// signToken returns a token signed with the suite key set. args go to `cost-collector token sign`, for example --tenant-id.
func signToken(args ...string) (string, error) {
	private, _, err := authKeys()
	if err != nil {
		return "", err
	}
	return signTokenWith(private, args...)
}

// signTokenWith returns a token signed with the private JWK set file privatePath.
func signTokenWith(privatePath string, args ...string) (string, error) {
	return collectorOutput(append([]string{"token", "sign", "--jwks", privatePath}, args...)...)
}

// devIssuerSeed returns a new NATS account NKey seed from `cost-collector dev-issuer-seed`.
func devIssuerSeed() (string, error) {
	return collectorOutput("dev-issuer-seed")
}

// collectorOutput runs `go run ./cmd/cost-collector` with args and returns its trimmed stdout.
func collectorOutput(args ...string) (string, error) {
	cmd := exec.Command("go", append([]string{"run", "./cmd/cost-collector"}, args...)...)
	cmd.Dir = utils.ProjectDir()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("%s: %w: %s", args[0], err, stderr.String())
	}
	return strings.TrimSpace(string(out)), nil
}

// agentImage returns the cost-agent image that the e2e run loads into kind.
func agentImage() string {
	return utils.Env("IMG_AGENT", "ghcr.io/lablabs/cost-agent:dev")
}

// collectorImage returns the cost-collector image that the e2e run loads into kind.
func collectorImage() string {
	return utils.Env("IMG_COLLECTOR", "ghcr.io/lablabs/cost-collector:dev")
}

// helmInstall installs or upgrades the chart as release in ns with the e2e images and waits for it.
func helmInstall(release, ns string, args ...string) error {
	base := []string{"upgrade", "--install", release, chartPath,
		"--namespace", ns, "--create-namespace",
		"--set", "agent.image.fullNameOverride=" + agentImage(),
		"--set", "collector.image.fullNameOverride=" + collectorImage(),
		"--set", "image.pullPolicy=Never",
		"--wait", "--timeout", "3m",
	}
	_, err := utils.Helm(append(base, args...)...)
	return err
}

// helmUninstall removes release and its namespace unless SKIP_CLEANUP=true.
func helmUninstall(release, ns string) {
	if skipCleanup() {
		return
	}
	_, _ = utils.Helm("uninstall", release, "--namespace", ns)
	_, _ = utils.Kubectl("delete", "namespace", ns, "--wait=false")
}

// skipCleanup reports whether SKIP_CLEANUP=true asks to keep the installed objects.
func skipCleanup() bool {
	return utils.Env("SKIP_CLEANUP", "false") == "true"
}

// dumpLogs writes the last log lines of the matching pods to the Ginkgo output when the spec failed.
func dumpLogs(ns, selector string) {
	if !CurrentSpecReport().Failed() {
		return
	}
	out, _ := utils.Kubectl("-n", ns, "logs", "-l", selector, "--all-containers", "--prefix", "--tail=50")
	_, _ = fmt.Fprintf(GinkgoWriter, "logs of %s in %s:\n%s\n", selector, ns, out)
}

// testPKI holds the PEM files of a self-signed CA and a server certificate signed by it.
type testPKI struct {
	CAFile   string
	CertFile string
	KeyFile  string
}

// newTestPKI writes a self-signed CA and one server certificate for all hosts into dir.
func newTestPKI(dir string, hosts ...string) (testPKI, error) {
	caKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return testPKI{}, err
	}
	now := time.Now()
	caTmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "cost-collector e2e CA"},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign | x509.KeyUsageCRLSign,
	}
	caDER, err := x509.CreateCertificate(rand.Reader, caTmpl, caTmpl, &caKey.PublicKey, caKey)
	if err != nil {
		return testPKI{}, err
	}
	caCert, err := x509.ParseCertificate(caDER)
	if err != nil {
		return testPKI{}, err
	}

	srvKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return testPKI{}, err
	}
	srvTmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2),
		Subject:      pkix.Name{CommonName: hosts[0]},
		DNSNames:     hosts,
		NotBefore:    now.Add(-time.Hour),
		NotAfter:     now.Add(24 * time.Hour),
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	srvDER, err := x509.CreateCertificate(rand.Reader, srvTmpl, caCert, &srvKey.PublicKey, caKey)
	if err != nil {
		return testPKI{}, err
	}
	srvKeyDER, err := x509.MarshalECPrivateKey(srvKey)
	if err != nil {
		return testPKI{}, err
	}

	p := testPKI{
		CAFile:   filepath.Join(dir, "ca.crt"),
		CertFile: filepath.Join(dir, "tls.crt"),
		KeyFile:  filepath.Join(dir, "tls.key"),
	}
	files := map[string]*pem.Block{
		p.CAFile:   {Type: "CERTIFICATE", Bytes: caDER},
		p.CertFile: {Type: "CERTIFICATE", Bytes: srvDER},
		p.KeyFile:  {Type: "EC PRIVATE KEY", Bytes: srvKeyDER},
	}
	for path, block := range files {
		if err := os.WriteFile(path, pem.EncodeToMemory(block), 0o600); err != nil {
			return testPKI{}, err
		}
	}
	return p, nil
}

// clickhouseImage returns the ClickHouse image that the e2e run loads into kind.
func clickhouseImage() string {
	return utils.Env("CLICKHOUSE_E2E_IMAGE", "cost-e2e/clickhouse:25.8.33.6")
}

// clickhouseQuery runs sql in the e2e ClickHouse through the API server service proxy and returns the trimmed result.
func clickhouseQuery(sql string) (string, error) {
	path := "/api/v1/namespaces/clickhouse/services/http:clickhouse:http/proxy/?query=" + url.QueryEscape(sql) +
		"&user=cost&password=" + url.QueryEscape("e2e-p@ss")
	out, err := utils.Kubectl("get", "--raw", path)
	return strings.TrimSpace(out), err
}

// curlInCluster runs curl with args in a short-lived pod in ns and returns its output.
// It reads the pod log after the pod ends. `kubectl run -i` is not used: when curl ends before the attach,
// kubectl prints its banner and the output twice.
func curlInCluster(ns string, args ...string) (string, error) {
	pod := fmt.Sprintf("curl-%d", time.Now().UnixNano()%1_000_000_000)
	defer func() { _, _ = utils.Kubectl("-n", ns, "delete", "pod", pod, "--wait=false", "--ignore-not-found") }()
	cmd := append([]string{"-n", ns, "run", pod, "--restart=Never", "--image=" + curlImage, "--", "curl", "-sS"}, args...)
	if out, err := utils.Kubectl(cmd...); err != nil {
		return out, err
	}
	var phase string
	deadline := time.Now().Add(2 * time.Minute)
	for time.Now().Before(deadline) {
		phase, _ = utils.Kubectl("-n", ns, "get", "pod", pod, "-o", "jsonpath={.status.phase}")
		if phase == "Succeeded" || phase == "Failed" {
			break
		}
		time.Sleep(time.Second)
	}
	out, err := utils.Kubectl("-n", ns, "logs", pod)
	if err != nil {
		return out, err
	}
	if phase != "Succeeded" {
		return out, fmt.Errorf("curl pod %s/%s ended with phase %q", ns, pod, phase)
	}
	return out, nil
}
