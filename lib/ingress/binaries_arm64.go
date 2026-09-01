//go:build arm64 && linux

package ingress

import "embed"

// See binaries_amd64.go: the Caddy release artifact is not committed and is
// populated via `make ensure-caddy-binaries` when ingress is actually used.
//
//go:embed binaries/caddy
var caddyBinaryFS embed.FS

const caddyArch = "aarch64"
