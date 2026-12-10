package authz

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/go-logr/logr"
)

func TestSecretFileReload(t *testing.T) {
	t.Run("symlink", func(t *testing.T) {
		dir := t.TempDir()
		a, b, link := filepath.Join(dir, "a"), filepath.Join(dir, "b"), filepath.Join(dir, "token")
		if err := os.WriteFile(a, []byte("s1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(b, []byte("s2\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(a, link); err != nil {
			t.Fatal(err)
		}
		f := &fakeAuthz{}
		f.setHandler(answer(allow(0, time.Time{}, "t1")))
		c := startFake(t, f, Config{Timeout: time.Second, TokenFile: link}, logr.Discard())
		if _, err := c.Authorize(context.Background(), "tok", apiIngest, trGRPC); err != nil {
			t.Fatal(err)
		}
		if _, auth := f.last(); auth != "Bearer s1" {
			t.Fatalf("auth %q", auth)
		}
		tmp := filepath.Join(dir, "token.tmp")
		if err := os.Symlink(b, tmp); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, link); err != nil {
			t.Fatal(err)
		}
		// Make sure the mtime differs even on coarse file systems.
		later := time.Now().Add(time.Minute)
		if err := os.Chtimes(b, later, later); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Authorize(context.Background(), "tok", apiIngest, trGRPC); err != nil {
			t.Fatal(err)
		}
		if _, auth := f.last(); auth != "Bearer s2" {
			t.Fatalf("auth %q", auth)
		}
	})
	t.Run("symlink swap with same size and mtime", func(t *testing.T) {
		dir := t.TempDir()
		a, b, link := filepath.Join(dir, "a"), filepath.Join(dir, "b"), filepath.Join(dir, "token")
		if err := os.WriteFile(a, []byte("s1\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(b, []byte("s2\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		same := time.Now().Add(-time.Hour).Truncate(time.Second)
		for _, p := range []string{a, b} {
			if err := os.Chtimes(p, same, same); err != nil {
				t.Fatal(err)
			}
		}
		if err := os.Symlink(a, link); err != nil {
			t.Fatal(err)
		}
		f := &fakeAuthz{}
		f.setHandler(answer(allow(0, time.Time{}, "t1")))
		c := startFake(t, f, Config{Timeout: time.Second, TokenFile: link}, logr.Discard())
		if _, err := c.Authorize(context.Background(), "tok", apiIngest, trGRPC); err != nil {
			t.Fatal(err)
		}
		if _, auth := f.last(); auth != "Bearer s1" {
			t.Fatalf("auth %q", auth)
		}
		tmp := filepath.Join(dir, "token.tmp")
		if err := os.Symlink(b, tmp); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(tmp, link); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Authorize(context.Background(), "tok", apiIngest, trGRPC); err != nil {
			t.Fatal(err)
		}
		if _, auth := f.last(); auth != "Bearer s2" {
			t.Fatalf("auth %q", auth)
		}
	})
	t.Run("plain file", func(t *testing.T) {
		p := writeSecret(t, "s1\n")
		f := &fakeAuthz{}
		f.setHandler(answer(allow(0, time.Time{}, "t1")))
		c := startFake(t, f, Config{Timeout: time.Second, TokenFile: p}, logr.Discard())
		if _, err := c.Authorize(context.Background(), "tok", apiIngest, trGRPC); err != nil {
			t.Fatal(err)
		}
		if _, auth := f.last(); auth != "Bearer s1" {
			t.Fatalf("auth %q", auth)
		}
		if err := os.WriteFile(p, []byte("s9\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		later := time.Now().Add(time.Minute)
		if err := os.Chtimes(p, later, later); err != nil {
			t.Fatal(err)
		}
		if _, err := c.Authorize(context.Background(), "tok", apiIngest, trGRPC); err != nil {
			t.Fatal(err)
		}
		if _, auth := f.last(); auth != "Bearer s9" {
			t.Fatalf("auth %q", auth)
		}
	})
}

func TestSecretFileEmpty(t *testing.T) {
	s := &secretFile{path: writeSecret(t, " \n")}
	if _, err := s.read(); err == nil {
		t.Fatal("want error for empty secret")
	}
}
