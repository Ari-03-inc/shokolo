//go:build !aix && !darwin && !dragonfly && !freebsd && !hurd && !illumos && !ios && !linux && !netbsd && !openbsd && !solaris

package state

import "sync"

var initMu sync.Mutex

func lockInit(string) (func(), error) {
	initMu.Lock()
	return initMu.Unlock, nil
}
