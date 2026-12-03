package controller

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/lablabs/cost-collector/internal/agent/ledger"
)

// SeedLedger returns a function that reads all Pods, Nodes and Namespaces from c into a ledger.
func SeedLedger(c client.Reader) func(ctx context.Context, l *ledger.Ledger) error {
	return func(ctx context.Context, l *ledger.Ledger) error {
		var pods corev1.PodList
		if err := c.List(ctx, &pods); err != nil {
			return fmt.Errorf("list pods: %w", err)
		}
		for i := range pods.Items {
			l.UpsertPod(ledger.NewPodEntry(&pods.Items[i]))
		}
		var nodes corev1.NodeList
		if err := c.List(ctx, &nodes); err != nil {
			return fmt.Errorf("list nodes: %w", err)
		}
		for i := range nodes.Items {
			l.UpsertNode(ledger.NewNodeEntry(&nodes.Items[i]))
		}
		var nss corev1.NamespaceList
		if err := c.List(ctx, &nss); err != nil {
			return fmt.Errorf("list namespaces: %w", err)
		}
		for i := range nss.Items {
			l.UpsertNamespace(ledger.NewNamespaceEntry(&nss.Items[i]))
		}
		return nil
	}
}
