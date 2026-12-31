//go:build !darwin

package main

import "time"

const bundleSwapDelay = 0

// holdBundleSwap 只在 macOS 上需要，其它系统更新时直接换掉程序文件。
func holdBundleSwap(time.Duration) error { return nil }
