package store

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ClickHouse/clickhouse-go/v2"
)

func TestOptionsValidate(t *testing.T) {
	tests := []struct {
		name     string
		mod      func(o *Options)
		wantErrs int
		notIn    string
	}{
		{"empty", func(o *Options) {}, 0, ""},
		{"valid", func(o *Options) { o.URL = "clickhouse://h:9000" }, 0, ""},
		{"user info", func(o *Options) { o.URL = "clickhouse://chuser:s3cretpw@h:9000" }, 1, ""},
		{"user info bad scheme", func(o *Options) { o.URL = "ftp://chuser:s3cretpw@h:1" }, 1, ""},
		{"path", func(o *Options) { o.URL = "clickhouse://h:9000/db" }, 1, ""},
		{"query", func(o *Options) { o.URL = "clickhouse://h:9000?x=1" }, 1, ""},
		{"scheme", func(o *Options) { o.URL = "ftp://h:9000" }, 1, ""},
		{"no port", func(o *Options) { o.URL = "clickhouse://h" }, 1, ""},
		{"username twice", func(o *Options) { o.URL = "http://h:1"; o.Username = "a"; o.UsernameFile = "/f" }, 1, ""},
		{"password twice", func(o *Options) { o.URL = "http://h:1"; o.Password = "a"; o.PasswordFile = "/f" }, 1, ""},
		{"username without url", func(o *Options) { o.Username = "a" }, 1, ""},
		{"password file without url", func(o *Options) { o.PasswordFile = "/f" }, 1, ""},
		{"bad database", func(o *Options) { o.URL = "http://h:1"; o.Database = "k8s-cost" }, 1, ""},
		{"two problems", func(o *Options) { o.URL = "ftp://h:1"; o.Database = "a-b" }, 2, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := NewOptions()
			tt.mod(&o)
			errs := o.Validate()
			if len(errs) != tt.wantErrs {
				t.Fatalf("errors = %v, want %d", errs, tt.wantErrs)
			}
			for _, e := range errs {
				if strings.Contains(e.Error(), "s3cretpw") || strings.Contains(e.Error(), "chuser") {
					t.Errorf("error leaks a credential: %v", e)
				}
			}
		})
	}
}

func TestOptionsConfig(t *testing.T) {
	tests := []struct {
		url    string
		proto  clickhouse.Protocol
		secure bool
		addr   string
	}{
		{"clickhouse://h:9000", clickhouse.Native, false, "h:9000"},
		{"clickhouses://h:9440", clickhouse.Native, true, "h:9440"},
		{"http://h:8123", clickhouse.HTTP, false, "h:8123"},
		{"https://h:8443", clickhouse.HTTP, true, "h:8443"},
	}
	for _, tt := range tests {
		o := NewOptions()
		o.URL = tt.url
		o.Username = "u"
		o.Password = "pw"
		c, err := o.Config()
		if err != nil {
			t.Fatal(err)
		}
		if c.Protocol != tt.proto || c.Secure != tt.secure || c.Addr != tt.addr || c.Host() != tt.addr ||
			c.Database != "k8s_cost" || c.Username != "u" || c.Password != "pw" {
			t.Errorf("%s: config = %+v", tt.url, c)
		}
	}
}

func TestClickHouseOptions_TrimsLineEnd(t *testing.T) {
	for in, want := range map[string]string{"cost\n": "cost", "s3cr3t\r\n": "s3cr3t", "a b \n": "a b "} {
		f := filepath.Join(t.TempDir(), "v")
		if err := os.WriteFile(f, []byte(in), 0o600); err != nil {
			t.Fatal(err)
		}
		o := NewOptions()
		o.URL = "http://h:1"
		o.UsernameFile = f
		o.PasswordFile = f
		c, err := o.Config()
		if err != nil {
			t.Fatal(err)
		}
		if c.Username != want || c.Password != want {
			t.Errorf("%q: got %q/%q, want %q", in, c.Username, c.Password, want)
		}
	}
}

func TestOptionsConfig_FileErrors(t *testing.T) {
	empty := filepath.Join(t.TempDir(), "empty")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for name, mod := range map[string]func(o *Options){
		"missing username file": func(o *Options) { o.UsernameFile = "/nonexistent/u" },
		"missing password file": func(o *Options) { o.PasswordFile = "/nonexistent/p" },
		"empty username file":   func(o *Options) { o.UsernameFile = empty },
		"empty password file":   func(o *Options) { o.PasswordFile = empty },
	} {
		o := NewOptions()
		o.URL = "http://h:1"
		mod(&o)
		_, err := o.Config()
		if err == nil || !strings.Contains(err.Error(), "--clickhouse-") {
			t.Errorf("%s: error = %v, want one that names the flag", name, err)
		}
	}
}

func TestOptionsEnabled(t *testing.T) {
	o := NewOptions()
	if o.Enabled() {
		t.Error("enabled without URL")
	}
	o.URL = "http://h:1"
	if !o.Enabled() {
		t.Error("disabled with URL")
	}
}
