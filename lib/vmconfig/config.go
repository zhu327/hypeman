// Package vmconfig defines the configuration schema passed from host to guest VM.
package vmconfig

// Config is the configuration passed to the guest init binary via config.json.
// This struct is serialized by the host (lib/instances/configdisk.go) and
// deserialized by the guest init binary (lib/system/init).
type Config struct {
	// Container execution parameters
	Entrypoint []string `json:"entrypoint"`
	Cmd        []string `json:"cmd"`
	Workdir    string   `json:"workdir"`

	// Environment variables
	Env map[string]string `json:"env"`

	// Network configuration
	NetworkEnabled bool   `json:"network_enabled"`
	GuestIP        string `json:"guest_ip,omitempty"`
	GuestCIDR      int    `json:"guest_cidr,omitempty"`
	GuestGW        string `json:"guest_gw,omitempty"`
	GuestDNS       string `json:"guest_dns,omitempty"`
	// IPv6 workload 地址（firepaas ADR-0040 §25 guest 契约面扩展）。
	// GuestIP6/GuestGW6/GuestDNS6 为空时 guest init 完全保持 legacy IPv4-only
	// 行为；GuestIP6 可携带 "addr/prefix" 形态（优先级高于 GuestCIDR6）。
	// 由调用方（hypeman CLI 或 firepaas agentd）注入；未注入即无 v6。
	GuestIP6   string `json:"guest_ip6,omitempty"`
	GuestCIDR6 int    `json:"guest_cidr6,omitempty"`
	GuestGW6   string `json:"guest_gw6,omitempty"`
	GuestDNS6  string `json:"guest_dns6,omitempty"`

	// Volume mounts
	VolumeMounts []VolumeMount `json:"volume_mounts,omitempty"`

	// Init mode: "exec" (default) or "systemd"
	InitMode string `json:"init_mode"`

	// Boot optimizations
	SkipKernelHeaders bool `json:"skip_kernel_headers,omitempty"`
	SkipGuestAgent    bool `json:"skip_guest_agent,omitempty"`

	// EnableRosetta registers a binfmt_misc handler for x86-64 ELF binaries
	// backed by the Rosetta interpreter mounted from the "rosetta" virtio-fs share.
	EnableRosetta bool `json:"enable_rosetta,omitempty"`

	// Optional egress MITM proxy configuration.
	EgressProxy *EgressProxyConfig `json:"egress_proxy,omitempty"`

	// SecretDelivery configures delivery-gated startup (see SecretDelivery).
	// When set, init mounts a tmpfs at Dir before starting the guest agent,
	// holds the entrypoint until MarkerFile appears inside it, and optionally
	// exports delivered files as entrypoint environment variables. File
	// contents are delivered out-of-band over the vsock guest channel and
	// never appear in instance metadata, Env, or the config disk.
	SecretDelivery *SecretDelivery `json:"secret_delivery,omitempty"`
}

// SecretDelivery is the delivery-gate policy for secrets. It carries only
// paths and timing; secret values travel over the guest channel.
type SecretDelivery struct {
	// Dir is the guest directory (mounted as tmpfs, mode 0700) that receives
	// the secret files. Required.
	Dir string `json:"dir"`
	// MarkerFile is the absolute path whose appearance releases the gate and
	// starts the entrypoint. Must be inside Dir. Required.
	MarkerFile string `json:"marker_file"`
	// ExportAsEnv exports each regular file in Dir (name = env key, content =
	// value) to the entrypoint environment. Files are consumed (unlinked)
	// after reading either way.
	ExportAsEnv bool `json:"export_as_env,omitempty"`
	// TimeoutSeconds bounds the gate wait; 0 means 60. On timeout the VM powers
	// off without starting the entrypoint (fail closed).
	TimeoutSeconds int `json:"timeout_seconds,omitempty"`
}

// VolumeMount represents a volume mount configuration.
type VolumeMount struct {
	Device        string `json:"device"`
	Path          string `json:"path"`
	Mode          string `json:"mode"` // "ro", "rw", or "overlay"
	OverlayDevice string `json:"overlay_device,omitempty"`
}

// EgressProxyConfig configures guest-side trust and proxy endpoint wiring.
type EgressProxyConfig struct {
	Enabled   bool   `json:"enabled"`
	ProxyURL  string `json:"proxy_url"`
	CACertPEM string `json:"ca_cert_pem,omitempty"`
}
