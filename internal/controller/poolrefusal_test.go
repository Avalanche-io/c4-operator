package controller

import (
	"context"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	c4v1 "github.com/Avalanche-io/c4-operator/api/v1alpha1"
)

// A burst Pool names a provider the manager has an actuator for. With
// `karpenter`, which has none, the Pool was accepted and an approved
// CapacityRequest for it was acted on by nothing and never said why
// (measured on main: no ProvisioningRequest, an empty status after three
// ticks of both actuators). The value returns when its actuator does.
func TestABurstPoolNamesABuiltProvider(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		provider string
		refused  bool
	}{{"karpenter", true}, {"provisioning-request", false}, {"kind-sim", false}} {
		pool := &c4v1.Pool{ObjectMeta: metav1.ObjectMeta{Name: "burst-" + unique()}, Spec: c4v1.PoolSpec{SlotsPerNode: 4, NodeSelector: map[string]string{"pool": "burst"},
			Burst: &c4v1.PoolBurst{MaxNodes: 5, ProvisioningSeconds: 300, CostPerSlotHour: "1.00", Provider: c.provider}}}
		err := k8s.Create(ctx, pool)
		if err == nil {
			t.Cleanup(func() { k8s.Delete(context.Background(), pool) })
		}
		if c.refused != (err != nil && strings.Contains(err.Error(), "provider")) || (!c.refused && err != nil) {
			t.Errorf("provider %s: %v, want refused %v", c.provider, err, c.refused)
		}
	}
}
