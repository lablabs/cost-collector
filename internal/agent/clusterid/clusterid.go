// Package clusterid finds the unique ID of the cluster that the agent runs in.
package clusterid

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// Get returns the UID of the kube-system namespace as the cluster ID.
func Get(ctx context.Context, c client.Reader) (string, error) {
	var ns corev1.Namespace
	if err := c.Get(ctx, client.ObjectKey{Name: "kube-system"}, &ns); err != nil {
		return "", fmt.Errorf("read namespace kube-system for the cluster ID (the agent needs get on this namespace): %w", err)
	}
	return string(ns.UID), nil
}
