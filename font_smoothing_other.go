//go:build !darwin

package main

// disableFontSmoothingByDefault 只在 macOS 上有意义。
func disableFontSmoothingByDefault() {}
