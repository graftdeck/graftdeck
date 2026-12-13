//go:build unix

package vault

import "syscall"

// noFollow makes opening a symbolic link fail (ELOOP) instead of opening what it points to.
const noFollow = syscall.O_NOFOLLOW
