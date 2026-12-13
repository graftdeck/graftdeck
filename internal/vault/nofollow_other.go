//go:build !unix

package vault

// noFollow: Windows has no O_NOFOLLOW; openRegular's Lstat and SameFile checks refuse a link there.
const noFollow = 0
