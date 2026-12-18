package k8s

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes/fake"
)

func kubeSystem(uid string) *corev1.Namespace {
	return &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kube-system", UID: types.UID(uid)}}
}

func TestControllerID(t *testing.T) {
	a, err := ControllerID(context.TODO(), fake.NewClientset(kubeSystem("uid-a")))
	assert.NoError(t, err)
	assert.Equal(t, "c1b41cff14418523", a)

	again, _ := ControllerID(context.TODO(), fake.NewClientset(kubeSystem("uid-a")))
	assert.Equal(t, a, again)

	b, _ := ControllerID(context.TODO(), fake.NewClientset(kubeSystem("uid-b")))
	assert.NotEqual(t, a, b)
}

func TestControllerID_NamespaceMissing(t *testing.T) {
	_, err := ControllerID(context.TODO(), fake.NewClientset())
	assert.Error(t, err)
}
