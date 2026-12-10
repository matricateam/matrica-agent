//go:build !linux

package main

import "os"

// disableEcho is implemented for Linux only, the platform of this Agent.
func disableEcho(*os.File) (func(), bool) { return nil, false }
