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
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"

	"github.com/lablabs/cost-collector/test/utils"
)

const (
	chartPath = "charts/cost-collector"

	timeout  = 2 * time.Minute
	interval = 2 * time.Second

	// sendInterval keeps the agent sends frequent, so the suite stays fast.
	sendInterval = "5s"
)

// receivedLine is one `msg="received"` JSON log line of the cost-collector.
type receivedLine struct {
	Transport   string `json:"transport"`
	TenantID    string `json:"tenantID"`
	ClusterID   string `json:"clusterID"`
	ClusterName string `json:"clusterName"`
	ID          string `json:"id"`
	Text        string `json:"text"`
}

// collectorReceived returns the `received` lines from the logs of the container in the pods that match selector.
func collectorReceived(ns, selector, container string) ([]receivedLine, error) {
	out, err := utils.Kubectl("-n", ns, "logs", "-l", selector, "-c", container, "--tail=-1")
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

// kubeSystemUID returns the UID of the kube-system namespace, which the agent uses as the cluster ID.
func kubeSystemUID() (string, error) {
	out, err := utils.Kubectl("get", "namespace", "kube-system", "-o", "jsonpath={.metadata.uid}")
	return strings.TrimSpace(out), err
}

// devToken returns an unsigned development JWT for tenant from `cost-collector dev-token`.
func devToken(tenant string) (string, error) {
	return collectorOutput("dev-token", "--tenant-id", tenant)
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

// helmInstall installs or upgrades the chart as release in ns with the e2e image and waits for it.
func helmInstall(release, ns string, args ...string) error {
	base := []string{"upgrade", "--install", release, chartPath,
		"--namespace", ns, "--create-namespace",
		"--set", "image.fullNameOverride=" + utils.Env("IMG", "ghcr.io/lablabs/cost-collector:dev"),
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

// newTestPKI writes a self-signed CA and a server certificate for host into dir.
func newTestPKI(dir, host string) (testPKI, error) {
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
		Subject:      pkix.Name{CommonName: host},
		DNSNames:     []string{host},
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
