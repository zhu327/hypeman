package instances

import "github.com/kernel/hypeman/lib/vmconfig"

// cloneSecretDelivery copies a delivery-gate policy. The policy carries only
// paths and timing; secret values never enter instance metadata.
func cloneSecretDelivery(policy *vmconfig.SecretDelivery) *vmconfig.SecretDelivery {
	if policy == nil {
		return nil
	}
	cloned := *policy
	return &cloned
}
