//go:build aix || darwin || dragonfly || freebsd || hurd || illumos || ios || linux || netbsd || openbsd || solaris

package state

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"syscall"
	"time"
)

var initMu sync.Mutex

func lockInit(dir string) (func(), error) {
	initMu.Lock()
	file, err := os.OpenFile(filepath.Join(dir, "init.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		initMu.Unlock()
		return nil, fmt.Errorf("state: open init lock: %w", err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
		if err == nil {
			return func() {
				_ = syscall.Flock(int(file.Fd()), syscall.LOCK_UN)
				_ = file.Close()
				initMu.Unlock()
			}, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) && !errors.Is(err, syscall.EAGAIN) {
			_ = file.Close()
			initMu.Unlock()
			return nil, fmt.Errorf("state: acquire init lock: %w", err)
		}
		if time.Now().After(deadline) {
			_ = file.Close()
			initMu.Unlock()
			return nil, fmt.Errorf("state: timed out waiting for init lock in %s", dir)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
