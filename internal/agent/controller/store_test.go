package controller

import (
	"testing"

	"k8s.io/apimachinery/pkg/types"
)

func TestStore(t *testing.T) {
	s := newStore[PodRecord]()
	key := types.NamespacedName{Namespace: "ns", Name: "p"}

	if _, ok := s.get(key); ok {
		t.Fatal("empty store: want not found")
	}
	s.set(key, PodRecord{Name: "p"})
	got, ok := s.get(key)
	if !ok || got.Name != "p" {
		t.Fatalf("got %+v, %v", got, ok)
	}
	s.delete(key)
	if _, ok := s.get(key); ok {
		t.Fatal("after delete: want not found")
	}
}
