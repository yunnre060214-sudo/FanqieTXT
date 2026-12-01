//go:build !darwin && !linux

package main

import "os/exec"

func configureBrowserProcess(*exec.Cmd) {}

func killBrowserProcess(cmd *exec.Cmd) {
	_ = cmd.Process.Kill()
}
