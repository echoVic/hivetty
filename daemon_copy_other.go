//go:build !darwin

package main

// 程序文件被换掉不影响正在运行的进程，只有 macOS 需要从副本运行。
func runFromOwnCopy(string) error { return nil }

func runsFromOwnCopy() bool { return false }

func removeOldDaemonCopies(string, string) {}
