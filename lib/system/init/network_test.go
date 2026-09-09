package main

import (
	"strings"
	"testing"

	"github.com/kernel/hypeman/lib/vmconfig"
)

func joinSteps(steps [][]string) string {
	out := make([]string, 0, len(steps))
	for _, s := range steps {
		out = append(out, strings.Join(s, " "))
	}
	return strings.Join(out, "\n")
}

func mustContain(t *testing.T, steps [][]string, want string) {
	t.Helper()
	if got := joinSteps(steps); !strings.Contains(got, want) {
		t.Fatalf("steps missing %q:\n%s", want, got)
	}
}

func mustNotContain(t *testing.T, steps [][]string, banned string) {
	t.Helper()
	if got := joinSteps(steps); strings.Contains(got, banned) {
		t.Fatalf("steps must not contain %q:\n%s", banned, got)
	}
}

// TestPlanNetworkLegacyIPv4Only：无 v6 字段时输出与 legacy configureNetwork
// 行为逐条一致，resolv.conf 只含 v4 nameserver。
func TestPlanNetworkLegacyIPv4Only(t *testing.T) {
	cfg := &vmconfig.Config{
		GuestIP:   "10.100.0.5",
		GuestCIDR: 16,
		GuestGW:   "10.100.0.1",
		GuestDNS:  "10.100.0.2",
	}
	steps, resolv, addrs, err := planNetwork(cfg)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, steps, "ip addr add 10.100.0.5/16 dev eth0")
	mustContain(t, steps, "ip route add default via 10.100.0.1")
	mustNotContain(t, steps, "-6")
	if resolv != "nameserver 10.100.0.2\n" {
		t.Fatalf("resolv = %q", resolv)
	}
	if len(addrs) != 1 || addrs[0] != "10.100.0.5/16" {
		t.Fatalf("addrs = %v", addrs)
	}
}

// TestPlanNetworkDualStack：ULA + link-local 网关 → onlink 默认路由 + 双 nameserver。
func TestPlanNetworkDualStack(t *testing.T) {
	cfg := &vmconfig.Config{
		GuestIP:    "10.100.0.5",
		GuestCIDR:  16,
		GuestGW:    "10.100.0.1",
		GuestDNS:   "10.100.0.2",
		GuestIP6:   "fd7a:9a55:1:2::5",
		GuestCIDR6: 64,
		GuestGW6:   "fe80::1",
		GuestDNS6:  "fd7a:9a55::53",
	}
	steps, resolv, addrs, err := planNetwork(cfg)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, steps, "ip -6 addr add fd7a:9a55:1:2::5/64 dev eth0")
	mustContain(t, steps, "ip -6 route add default via fe80::1 dev eth0 onlink")
	mustContain(t, steps, "ip link set eth0 mtu 1280")
	// ADR-0040 §16：v6（节点本地 .internal resolver）必须排首位。
	want := "nameserver fd7a:9a55::53\nnameserver 10.100.0.2\n"
	if resolv != want {
		t.Fatalf("resolv = %q, want %q", resolv, want)
	}
	if len(addrs) != 2 || addrs[1] != "fd7a:9a55:1:2::5/64" {
		t.Fatalf("addrs = %v", addrs)
	}
}

// TestPlanNetworkIPv6OnlinkPolicy：全局网关在同一前缀内不加 onlink；不同前缀
// 或 link-local 网关必须加 onlink。
func TestPlanNetworkIPv6OnlinkPolicy(t *testing.T) {
	tests := []struct {
		name       string
		addr       string
		cidr       int
		gw         string
		wantOnlink bool
	}{
		{"same subnet global gw", "fd7a:9a55:1::5", 64, "fd7a:9a55:1::1", false},
		{"link-local gw", "fd7a:9a55:1::5", 64, "fe80::1", true},
		{"gw outside prefix", "fd7a:9a55:1::5", 128, "fd7a:9a55:1::1", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := &vmconfig.Config{
				GuestIP: "10.100.0.5", GuestCIDR: 16, GuestGW: "10.100.0.1",
				GuestIP6: tt.addr, GuestCIDR6: tt.cidr, GuestGW6: tt.gw,
			}
			steps, _, _, err := planNetwork(cfg)
			if err != nil {
				t.Fatal(err)
			}
			got := joinSteps(steps)
			if strings.Contains(got, "onlink") != tt.wantOnlink {
				t.Fatalf("onlink = %v, want %v:\n%s", !tt.wantOnlink, tt.wantOnlink, got)
			}
		})
	}
}

// TestPlanNetworkAddrWithEmbeddedPrefix：GuestIP6 携带 "/prefix" 时原样使用，
// 优先于 GuestCIDR6。
func TestPlanNetworkAddrWithEmbeddedPrefix(t *testing.T) {
	cfg := &vmconfig.Config{
		GuestIP: "10.100.0.5", GuestCIDR: 16, GuestGW: "10.100.0.1",
		GuestIP6: "fd7a:9a55:1::5/128", GuestCIDR6: 64, GuestGW6: "fe80::1",
	}
	steps, _, _, err := planNetwork(cfg)
	if err != nil {
		t.Fatal(err)
	}
	mustContain(t, steps, "ip -6 addr add fd7a:9a55:1::5/128 dev eth0")
}

// TestPlanNetworkRejectsInvalidIPv6：非法 v6 字面量必须 fail closed（在 guest
// 启动早期报错，绝不带半配置网络继续）。
func TestPlanNetworkRejectsInvalidIPv6(t *testing.T) {
	for _, bad := range []struct {
		addr string
		cidr int
	}{
		{"not-an-ip", 64},
		{"10.100.0.5", 64},   // v4 字面量进 v6 字段
		{"10.100.0.5/24", 0}, // 嵌入式前缀分支同样必须拒绝 v4 前缀
		{"fd7a::5/129", 0},   // prefix 越界
	} {
		cfg := &vmconfig.Config{
			GuestIP: "10.100.0.5", GuestCIDR: 16, GuestGW: "10.100.0.1",
			GuestIP6: bad.addr, GuestCIDR6: bad.cidr,
		}
		if _, _, _, err := planNetwork(cfg); err == nil {
			t.Fatalf("addr %q cidr %d must fail", bad.addr, bad.cidr)
		}
	}
}

// TestPlanNetworkNoNameservers：无任何 DNS 时 resolv 为空（configureNetwork
// 跳过写入），不再产生无意义的空 nameserver 行。
func TestPlanNetworkNoNameservers(t *testing.T) {
	cfg := &vmconfig.Config{GuestIP: "10.100.0.5", GuestCIDR: 16, GuestGW: "10.100.0.1"}
	_, resolv, _, err := planNetwork(cfg)
	if err != nil {
		t.Fatal(err)
	}
	if resolv != "" {
		t.Fatalf("resolv = %q, want empty", resolv)
	}
}

// TestPlanNetworkRejectsBadDNS6：非法 v6 nameserver fail closed（手造
// configdisk 纵深防御；create 侧 validateIPv6Override 已拦一遍）。
func TestPlanNetworkRejectsBadDNS6(t *testing.T) {
	for _, bad := range []string{"not-an-ip", "10.100.0.2", "::ffff:10.0.0.1"} {
		cfg := &vmconfig.Config{
			GuestIP: "10.100.0.5", GuestCIDR: 16, GuestGW: "10.100.0.1",
			GuestIP6: "fd7a:9a55:1::5", GuestCIDR6: 64, GuestDNS6: bad,
		}
		if _, _, _, err := planNetwork(cfg); err == nil {
			t.Fatalf("GuestDNS6=%q must be rejected", bad)
		}
	}
}

// TestPlanNetworkLegacyKeepsMTUDefault：纯 v4 不碰 MTU（1500 默认，零回归）。
func TestPlanNetworkLegacyKeepsMTUDefault(t *testing.T) {
	cfg := &vmconfig.Config{
		GuestIP: "10.100.0.5", GuestCIDR: 16, GuestGW: "10.100.0.1", GuestDNS: "10.100.0.2",
	}
	steps, _, _, err := planNetwork(cfg)
	if err != nil {
		t.Fatal(err)
	}
	mustNotContain(t, steps, "mtu")
}
