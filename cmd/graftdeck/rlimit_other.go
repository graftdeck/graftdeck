//go:build !linux

package main

// raiseFileLimit leaves the limit alone off Linux: the engines Graftdeck starts builds on run on Linux.
func raiseFileLimit() (before, after uint64, err error) { return 0, 0, nil }
