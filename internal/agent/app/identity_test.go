package app

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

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
	id, token, err := loadIdentity(context.Background(), readerWithClusterID("uid-1"), o)
	if err != nil {
		t.Fatal(err)
	}
	want := identity.Identity{TenantID: "local", ClusterID: "uid-1", ClusterName: "prod"}
	if id != want || token != "" {
		t.Fatalf("got %+v, token %q; want %+v and no token", id, token, want)
	}
}

func TestLoadIdentityWithToken(t *testing.T) {
	tok, err := identity.NewDevToken("acme", time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte(tok+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	o := NewOptions()
	o.CollectorTokenFile = path
	id, token, err := loadIdentity(context.Background(), readerWithClusterID("uid-1"), o)
	if err != nil {
		t.Fatal(err)
	}
	if id.TenantID != "acme" || id.ClusterID != "uid-1" || token != tok {
		t.Fatalf("got %+v, token %q", id, token)
	}
}

func TestLoadIdentityErrors(t *testing.T) {
	dir := t.TempDir()
	bad := filepath.Join(dir, "bad")
	if err := os.WriteFile(bad, []byte("not-a-jwt"), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		reader  client.Reader
		file    string
		wantErr string
	}{
		{"missing token file", readerWithClusterID("uid-1"), filepath.Join(dir, "missing"), "collector token file"},
		{"bad token", readerWithClusterID("uid-1"), bad, "collector token file"},
		{"no kube-system", fake.NewClientBuilder().WithScheme(scheme).Build(), "", "cluster ID"},
		{"cluster ID with dot", readerWithClusterID("a.b"), "", "cluster_id"},
		{"cluster ID with space", readerWithClusterID("a b"), "", "cluster_id"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := NewOptions()
			o.CollectorTokenFile = tt.file
			_, _, err := loadIdentity(context.Background(), tt.reader, o)
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("loadIdentity() error = %v, want an error that contains %q", err, tt.wantErr)
			}
		})
	}
}
