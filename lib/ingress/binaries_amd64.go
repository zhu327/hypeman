//go:build amd64 && linux

package ingress

import "embed"

// The Caddy binary is a large release artifact and is not committed to the
// repository. The embed pattern matches the placeholder file shipped in the
// repo; consumers that actually run ingress must first populate the binary
// via `make ensure-caddy-binaries`. Library consumers that never start
// ingress can build without downloading it.
//
//go:embed binaries/caddy
var caddyBinaryFS embed.FS

const caddyArch = "x86_64"
