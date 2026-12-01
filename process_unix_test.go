//go:build darwin || linux

package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

func TestUnresponsiveBrowserAndChildExit(t *testing.T) {
	dir := t.TempDir()
	fixture := filepath.Join(dir, "fake-chrome")
	script := `#!/bin/bash
set -eu
for arg in "$@"; do
  case "$arg" in
    --user-data-dir=*) profile="${arg#*=}";;
  esac
done
sleep 120 &
printf '%s %s\n' "$$" "$!" > "$profile/pids"
IFS= read -r -d '' request <&3
printf '{"id":1,"result":{}}\0' >&4
wait
`
	if err := os.WriteFile(fixture, []byte(script), 0700); err != nil {
		t.Fatal(err)
	}
	profile := filepath.Join(dir, "FanqieTXT", "Chrome")
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	b, err := launchOfficialBrowser(ctx, fixture, profile, "http://127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}
	defer b.shutdown()
	raw, err := os.ReadFile(filepath.Join(profile, "pids"))
	if err != nil {
		t.Fatal(err)
	}
	pids := strings.Fields(string(raw))
	if len(pids) != 2 {
		t.Fatalf("bad PID record: %q", raw)
	}
	queued := make(chan error, 1)
	go func() {
		queued <- b.call(context.Background(), "", "Browser.getVersion", nil, nil)
	}()
	deadline := time.Now().Add(time.Second)
	for len(b.gate) == 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if len(b.gate) == 0 {
		t.Fatal("browser command never started")
	}
	b.shutdown()
	waitForDone(t, b.done)
	select {
	case err := <-queued:
		if !errors.Is(err, browserClosed) {
			t.Fatalf("pending command returned %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("pending command outlived shutdown")
	}
	for _, text := range pids {
		pid, err := strconv.Atoi(text)
		if err != nil {
			t.Fatal(err)
		}
		limit := time.Now().Add(time.Second)
		for processRunning(pid) && time.Now().Before(limit) {
			time.Sleep(10 * time.Millisecond)
		}
		if processRunning(pid) {
			t.Fatalf("process %d survived shutdown", pid)
		}
	}
}

func processRunning(pid int) bool {
	if syscall.Kill(pid, 0) != nil {
		return false
	}
	// A killed orphan may remain a zombie until the service manager reaps it.
	data, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	_, state, found := strings.Cut(string(data), ") ")
	return err != nil || !found || !strings.HasPrefix(state, "Z ")
}
