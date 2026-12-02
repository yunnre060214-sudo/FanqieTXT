package main

import (
	"context"
	_ "embed"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
)

//go:embed VERSION
var versionFile string

var version = strings.TrimSpace(versionFile)

func main() {
	noBrowser := flag.Bool("no-browser", false, "print the local URL without launching a browser or starting the idle timer")
	showVersion := flag.Bool("version", false, "print the application version")
	flag.Parse()
	if *showVersion {
		fmt.Println(version)
		return
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM, syscall.SIGHUP)
	defer stop()
	base, err := os.UserCacheDir()
	if err == nil {
		cache := filepath.Join(base, "FanqieTXT", "v1")
		if *noBrowser {
			err = serve(ctx, cache, nil)
		} else {
			err = runDesktop(ctx, func(ctx context.Context, ready desktopReady) error {
				return serve(ctx, cache, ready)
			})
		}
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "FanqieTXT:", err)
		os.Exit(1)
	}
}

func openBrowser(address string) error {
	var command *exec.Cmd
	switch runtime.GOOS {
	case "windows":
		command = exec.Command("rundll32", "url.dll,FileProtocolHandler", address)
	case "darwin":
		command = exec.Command("/usr/bin/open", address)
	default:
		command = exec.Command("xdg-open", address)
	}
	if err := command.Start(); err != nil {
		return err
	}
	go func() { _ = command.Wait() }()
	return nil
}
