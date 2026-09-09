package instances

import (
	"context"
	"testing"

	"github.com/kernel/hypeman/lib/images"
	"github.com/stretchr/testify/assert"
)

func TestBuildGuestConfigEnableRosetta(t *testing.T) {
	tests := []struct {
		name    string
		enabled bool
	}{
		{name: "enabled", enabled: true},
		{name: "disabled", enabled: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := &manager{}
			inst := &Instance{}
			inst.EnableRosetta = tt.enabled

			cfg := m.buildGuestConfig(context.Background(), inst, &images.Image{}, nil, nil)

			assert.Equal(t, tt.enabled, cfg.EnableRosetta)
		})
	}
}

func TestBuildGuestConfigIPv6Override(t *testing.T) {
	m := &manager{}
	// 未注入 = IPv4-only 零回归。
	cfg := m.buildGuestConfig(context.Background(), &Instance{}, &images.Image{}, nil, nil)
	assert.Empty(t, cfg.GuestIP6)
	assert.Empty(t, cfg.GuestGW6)
	assert.Empty(t, cfg.GuestDNS6)

	// 注入 = 原样透传进 vmconfig。
	inst := &Instance{}
	inst.IPv6Address = "fd7a:9a55:1::5"
	inst.IPv6Prefix = 64
	inst.IPv6Gateway = "fe80::1"
	inst.IPv6DNS = "fd7a:9a55::53"
	cfg = m.buildGuestConfig(context.Background(), inst, &images.Image{}, nil, nil)
	assert.Equal(t, "fd7a:9a55:1::5", cfg.GuestIP6)
	assert.Equal(t, 64, cfg.GuestCIDR6)
	assert.Equal(t, "fe80::1", cfg.GuestGW6)
	assert.Equal(t, "fd7a:9a55::53", cfg.GuestDNS6)
}

func TestValidateIPv6Override(t *testing.T) {
	assert.NoError(t, validateIPv6Override("", 0, "", ""))
	assert.NoError(t, validateIPv6Override("fd7a:9a55:1::5", 64, "fe80::1", "fd7a:9a55::53"))
	assert.NoError(t, validateIPv6Override("fd7a:9a55:1::5/128", 0, "", ""))
	assert.Error(t, validateIPv6Override("10.0.0.5", 0, "", ""))
	assert.Error(t, validateIPv6Override("fd7a:9a55:1::5", 129, "", ""))
	assert.Error(t, validateIPv6Override("", 0, "fe80::1", ""))
	assert.Error(t, validateIPv6Override("fd7a:9a55:1::5", 0, "not-an-ip", ""))
}
