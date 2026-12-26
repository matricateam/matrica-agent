//go:build !linux || android

package main

import "context"

func startTray(_ context.Context, _ *agentGUI, _ string, _ context.CancelFunc) func() {
	return func() {}
}
