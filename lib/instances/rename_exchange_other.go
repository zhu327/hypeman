//go:build !linux

package instances

import (
	"fmt"
	"runtime"
)

func renameExchange(_, _ string) error {
	return fmt.Errorf("atomic directory exchange is unsupported on %s", runtime.GOOS)
}
