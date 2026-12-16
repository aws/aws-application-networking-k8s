package k8s

import (
	"context"
	"crypto/sha256"
	"encoding/hex"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
)

// ControllerID returns a stable, anonymous ID for the cluster the controller runs in. It is a
// truncated SHA-256 of the kube-system namespace UID, so the raw UID is never exposed.
func ControllerID(ctx context.Context, client kubernetes.Interface) (string, error) {
	ns, err := client.CoreV1().Namespaces().Get(ctx, metav1.NamespaceSystem, metav1.GetOptions{})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(ns.UID))
	return hex.EncodeToString(sum[:8]), nil
}
