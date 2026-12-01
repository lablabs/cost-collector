package identity

import (
	"context"
	"strings"
	"testing"
)

func TestValidSubjectToken(t *testing.T) {
	for _, s := range []string{"acme", "a-b_c", "4f1c-uid"} {
		if err := ValidSubjectToken("tenant_id", s); err != nil {
			t.Errorf("%q: %v", s, err)
		}
	}
	for _, s := range []string{"", "a.b", "a*", ">", "a b", "a\tb", "a b", "a\x00b", "a\x1bb", "\x7f"} {
		err := ValidSubjectToken("tenant_id", s)
		if err == nil || !strings.Contains(err.Error(), "tenant_id") {
			t.Errorf("%q: want error naming tenant_id, got %v", s, err)
		}
	}
}

func TestContextIdentity(t *testing.T) {
	if _, ok := FromContext(context.Background()); ok {
		t.Fatal("empty context must have no identity")
	}
	want := Identity{TenantID: "acme", ClusterID: "c1", ClusterName: "prod"}
	got, ok := FromContext(WithIdentity(context.Background(), want))
	if !ok || got != want {
		t.Fatalf("got %+v, %v", got, ok)
	}
}
