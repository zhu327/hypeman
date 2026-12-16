package main

import (
	"fmt"
	"net/netip"
	"os"
	"os/exec"
	"strings"

	"github.com/kernel/hypeman/lib/vmconfig"
)

// configureNetwork sets up networking in the guest VM.
// This is done from the initrd before the root switch so it works for both exec and systemd modes.
func configureNetwork(log *Logger, cfg *vmconfig.Config) error {
	steps, resolvConf, addrs, err := planNetwork(cfg)
	if err != nil {
		return fmt.Errorf("plan network: %w", err)
	}
	for _, args := range steps {
		if err := runIP(args[1:]...); err != nil {
			return fmt.Errorf("%s: %w", strings.Join(args, " "), err)
		}
	}

	// Configure DNS in the new root. Skipped entirely when the caller provided
	// no nameservers (legacy behavior wrote a lone "nameserver" line, which no
	// resolver can use).
	if resolvConf != "" {
		resolvPath := "/overlay/newroot/etc/resolv.conf"
		// Ensure /etc exists
		if err := os.MkdirAll("/overlay/newroot/etc", 0755); err != nil {
			return fmt.Errorf("mkdir /etc: %w", err)
		}
		if err := os.WriteFile(resolvPath, []byte(resolvConf), 0644); err != nil {
			return fmt.Errorf("write resolv.conf: %w", err)
		}
	}

	log.Info("hypeman-init:network", fmt.Sprintf("configured eth0 with %s", strings.Join(addrs, ", ")))
	return nil
}

// planNetwork 把 vmconfig 网络字段翻译为确定性的 ip 命令序列与 resolv.conf
// 内容（纯函数，不执行内核操作，供 init 执行与单测断言）。无 v6 字段时输出
// 与 legacy 行为逐条一致（backward compatible）。
//
// IPv6 语义（firepaas ADR-0040 §25）：
//   - GuestIP6 非空时添加 v6 地址：自带 "/prefix" 时原样使用，否则用
//     GuestCIDR6（0 → /128 主机路由）；
//   - GuestGW6 非空时添加默认 v6 路由；网关为 link-local（fe80::/10）或
//     不在本机地址前缀内时加 onlink（点对点/TAP 拓扑的标准做法）；
//   - GuestDNS6 追加 resolv.conf 的第二条 nameserver（仅 AAAA-only 的
//     .internal split-horizon 由后续节点本地 DNS 提供，见 ADR-0040 §16）。
func planNetwork(cfg *vmconfig.Config) (steps [][]string, resolvConf string, addrs []string, err error) {
	// Bring up loopback interface
	steps = append(steps, []string{"ip", "link", "set", "lo", "up"})

	// Add IPv4 address to eth0
	addr := fmt.Sprintf("%s/%d", cfg.GuestIP, cfg.GuestCIDR)
	steps = append(steps, []string{"ip", "addr", "add", addr, "dev", "eth0"})
	addrs = append(addrs, addr)

	// Bring up eth0
	steps = append(steps, []string{"ip", "link", "set", "eth0", "up"})

	// Add default IPv4 route
	steps = append(steps, []string{"ip", "route", "add", "default", "via", cfg.GuestGW})

	// IPv6 address
	if cfg.GuestIP6 != "" {
		addr6, err := guestAddr6(cfg.GuestIP6, cfg.GuestCIDR6)
		if err != nil {
			return nil, "", nil, err
		}
		steps = append(steps, []string{"ip", "-6", "addr", "add", addr6, "dev", "eth0"})
		addrs = append(addrs, addr6)
		// Dual-stack MTU 1280（IPv6 最小 MTU；主机侧 TAP 由调用方对齐为
		// 同值，见 firepaas slot.ensureSlotV6Locked；TCP MSS 由 MTU 自动
		// 派生，无需显式 clamp）。纯 v4 时不碰 MTU（1500 默认，零回归）。
		steps = append(steps, []string{"ip", "link", "set", "eth0", "mtu", "1280"})
	}

	// IPv6 default route（网关为 link-local 或不在本机前缀内时 onlink）。
	// 必须显式指定 dev eth0：initrd 的 /sbin/ip 是 BusyBox iproute2，
	// “via fe80::1 onlink” 无出接口时返回 RTNETLINK answers: No such device。
	if cfg.GuestGW6 != "" {
		args := []string{"ip", "-6", "route", "add", "default", "via", cfg.GuestGW6, "dev", "eth0"}
		if onlinkV6(cfg.GuestIP6, cfg.GuestCIDR6, cfg.GuestGW6) {
			args = append(args, "onlink")
		}
		steps = append(steps, args)
	}

	// Configure DNS in the new root. Order matters (firepaas ADR-0040 §16
	// split-horizon): when a v6 nameserver is provided it is the node-local
	// .internal resolver and must be FIRST — resolvers (glibc/musl) treat the
	// first server's NXDOMAIN as final, so a public-first ordering would break
	// .internal resolution; the node-local server REFUSES non-.internal names
	// so public queries fall through to the second server immediately.
	var nameservers []string
	if cfg.GuestDNS6 != "" {
		// v6 nameserver 写入 resolv.conf 前校验：非法值 fail closed
		//（create 侧 validateIPv6Override 已拦，init 侧纵深校验手造
		// configdisk；v4 GuestDNS 保持 legacy 不校验，零回归）。
		dns6, err := netip.ParseAddr(cfg.GuestDNS6)
		if err != nil || !dns6.Is6() || dns6.Is4In6() {
			return nil, "", nil, fmt.Errorf("guest_dns6 %q: not an IPv6 address", cfg.GuestDNS6)
		}
		nameservers = append(nameservers, fmt.Sprintf("nameserver %s", cfg.GuestDNS6))
	}
	if cfg.GuestDNS != "" {
		nameservers = append(nameservers, fmt.Sprintf("nameserver %s", cfg.GuestDNS))
	}
	if len(nameservers) > 0 {
		resolvConf = strings.Join(nameservers, "\n") + "\n"
	}
	return steps, resolvConf, addrs, nil
}

// guestAddr6 归一 IPv6 地址形态："addr/prefix" 优先，否则 addr/GuestCIDR6
// （0 → /128）。
func guestAddr6(raw string, cidr int) (string, error) {
	if i := strings.Index(raw, "/"); i >= 0 {
		prefix, err := netip.ParsePrefix(raw)
		if err != nil {
			return "", fmt.Errorf("guest_ip6 %q: %w", raw, err)
		}
		if !prefix.Addr().Is6() || prefix.Addr().Is4In6() {
			return "", fmt.Errorf("guest_ip6 %q: not an IPv6 prefix", raw)
		}
		return raw, nil
	}
	ip, err := netip.ParseAddr(raw)
	if err != nil {
		return "", fmt.Errorf("guest_ip6 %q: %w", raw, err)
	}
	if !ip.Is6() || ip.Is4In6() {
		return "", fmt.Errorf("guest_ip6 %q: not an IPv6 address", raw)
	}
	if cidr == 0 {
		cidr = 128
	}
	if cidr < 0 || cidr > 128 {
		return "", fmt.Errorf("guest_cidr6 %d out of range", cidr)
	}
	return fmt.Sprintf("%s/%d", ip, cidr), nil
}

// onlinkV6 判断 v6 默认路由是否必须 onlink：网关为 link-local，或网关不在
// 本机地址前缀内（无接口直连子网）。
func onlinkV6(addrRaw string, cidr int, gwRaw string) bool {
	gw, err := netip.ParseAddr(gwRaw)
	if err != nil {
		return false // 交给 ip 命令报错
	}
	if !gw.Is6() || gw.Is4In6() || gw.IsLinkLocalUnicast() {
		return true
	}
	addr6, err := guestAddr6(addrRaw, cidr)
	if err != nil {
		return true // 地址非法时路由必然需要 onlink（最终由 ip 报错）
	}
	prefix, err := netip.ParsePrefix(addr6)
	if err != nil {
		return true
	}
	return !prefix.Contains(gw)
}

// runIP executes an 'ip' command with the given arguments.
func runIP(args ...string) error {
	cmd := exec.Command("/sbin/ip", args...)
	if output, err := cmd.CombinedOutput(); err != nil {
		return fmt.Errorf("%s: %s", err, output)
	}
	return nil
}
