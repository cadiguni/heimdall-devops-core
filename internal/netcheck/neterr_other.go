//go:build !windows

package netcheck

// Fora do Windows os syscall.ECONN* checados em describeErr já cobrem os
// casos; não há código adicional a reconhecer.
func isPlatformRefused(error) bool     { return false }
func isPlatformUnreachable(error) bool { return false }
func isPlatformClosed(error) bool      { return false }
