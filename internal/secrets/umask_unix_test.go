//go:build unix

package secrets

import "syscall"

func setUmask(m int) int { return syscall.Umask(m) }
