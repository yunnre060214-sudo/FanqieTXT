//go:build !darwin

package main

import "context"

func runDesktop(ctx context.Context, runServer func(context.Context, desktopReady) error) error {
	return runServer(ctx, func(showDashboard func()) { showDashboard() })
}
