//go:build !linux && !windows

package main

import "os"

// disableEcho is unavailable on the remaining platforms.
func disableEcho(*os.File) (func(), error) { return nil, nil }
