//go:build !darwin

package main

import "errors"

// spawnDaemonService 只在 macOS 上有意义，其它系统直接用脱离会话的子进程。
func spawnDaemonService(exe, addr, repoDir, logPath string) error {
	return errors.ErrUnsupported
}

// daemonServiceRunning 只在 macOS 上有实现。
func daemonServiceRunning(addr string) bool { return false }

// stopDaemonService 只在 macOS 上有实现。
func stopDaemonService(addr string) error {
	return errors.ErrUnsupported
}
