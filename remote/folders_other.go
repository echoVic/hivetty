//go:build !darwin

package remote

func isHidden(string) bool { return false }
