package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-logr/logr"
	"github.com/go-logr/logr/funcr"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/lablabs/cost-collector/internal/auth/authtest"
	"github.com/lablabs/cost-collector/internal/identity"
)

// readerWithClusterID returns a fake client with a kube-system namespace that has uid.
func readerWithClusterID(uid string) client.Reader {
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system", UID: types.UID(uid)}}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(ns).Build()
}

func TestLoadIdentityWithoutToken(t *testing.T) {
	o := NewOptions()
	o.ClusterName = "prod"
	id, token, err := loadIdentity(context.Background(), readerWithClusterID("uid-1"), o, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	want := identity.Identity{TenantID: "local", ClusterID: "uid-1", ClusterName: "prod"}
	if id != want || token != "" {
		t.Fatalf("got %+v, token %q; want %+v and no token", id, token, want)
	}
}

func TestLoadIdentityWithToken(t *testing.T) {
	tok := authtest.NewIssuer(t, "ES256").AgentToken(t, "acme", time.Now().Add(24*time.Hour))
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := NewOptions()
	o.CollectorTokenFile, o.TenantID, o.ClusterName = path, "acme", "prod"
	id, token, err := loadIdentity(context.Background(), readerWithClusterID("uid-1"), o, logr.Discard())
	if err != nil {
		t.Fatal(err)
	}
	if id.TenantID != "acme" || id.ClusterID != "uid-1" || id.ClusterName != "prod" || token != tok {
		t.Fatalf("got %+v, token %q", id, token)
	}
}

func TestLoadIdentityErrors(t *testing.T) {
	dir := t.TempDir()
	tests := []struct {
		name    string
		reader  client.Reader
		file    string
		wantErr string
	}{
		{"missing token file", readerWithClusterID("uid-1"), filepath.Join(dir, "missing"), "collector token file"},
		{"no kube-system", fake.NewClientBuilder().WithScheme(scheme).Build(), "", "cluster ID"},
		{"cluster ID with dot", readerWithClusterID("a.b"), "", "cluster_id"},
		{"cluster ID with space", readerWithClusterID("a b"), "", "cluster_id"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := NewOptions()
			o.CollectorTokenFile = tt.file
			_, _, err := loadIdentity(context.Background(), tt.reader, o, logr.Discard())
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("loadIdentity() error = %v, want an error that contains %q", err, tt.wantErr)
			}
		})
	}
}

func TestLoadIdentityIgnoredTenantID(t *testing.T) {
	const msg = "--tenant-id is ignored without --collector-token-file; the tenant is local"
	tests := []struct {
		name     string
		tenantID string
		wantLog  bool
	}{
		{"tenant without token file", "acme", true},
		{"no tenant", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var lines []string
			log := funcr.New(func(prefix, args string) { lines = append(lines, args) }, funcr.Options{})
			o := NewOptions()
			o.TenantID = tt.tenantID
			id, _, err := loadIdentity(context.Background(), readerWithClusterID("uid-1"), o, log)
			if err != nil {
				t.Fatal(err)
			}
			if id.TenantID != "local" {
				t.Fatalf("tenant %q, want local", id.TenantID)
			}
			got := strings.Contains(strings.Join(lines, "\n"), msg)
			if got != tt.wantLog {
				t.Fatalf("log lines %q; want message %v", lines, tt.wantLog)
			}
		})
	}
}
