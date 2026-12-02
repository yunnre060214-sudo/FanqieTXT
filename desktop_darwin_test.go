package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

const desktopTraceFile = "FanqieTXTDesktopTestTrace"

func TestMain(m *testing.M) {
	exe, err := os.Executable()
	if err != nil {
		panic(err)
	}
	marker := filepath.Join(filepath.Dir(exe), "..", "Resources", desktopTraceFile)
	trace, err := os.ReadFile(marker)
	if errors.Is(err, os.ErrNotExist) {
		os.Exit(m.Run())
	}
	if err != nil {
		panic(err)
	}
	// The fixture must run AppKit on the original thread, outside a test goroutine.
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGTERM)
	defer stop()
	err = runDesktop(ctx, func(ctx context.Context, ready desktopReady) error {
		appendEvent := func(event string) {
			f, err := os.OpenFile(string(trace), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0600)
			if err != nil {
				panic(err)
			}
			defer f.Close()
			fmt.Fprintln(f, event, os.Getpid())
		}
		ready(func() { appendEvent("open") })
		<-ctx.Done()
		appendEvent("stop")
		return nil
	})
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func TestFinderReopenAfterQuit(t *testing.T) {
	if os.Getenv("FANQIE_TEST_APPKIT") != "1" {
		t.Skip("requires a macOS desktop session")
	}
	dir := t.TempDir()
	trace := filepath.Join(dir, "trace")
	bundle := filepath.Join(dir, "FanqieTXT Desktop Test.app")
	contents := filepath.Join(bundle, "Contents")
	for _, name := range []string{"MacOS", "Resources"} {
		if err := os.MkdirAll(filepath.Join(contents, name), 0700); err != nil {
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	plist := fmt.Sprintf(`<?xml version="1.0" encoding="UTF-8"?>
<plist version="1.0"><dict>
<key>CFBundleIdentifier</key><string>com.fanqietxt.desktop.test.%d</string>
<key>CFBundleExecutable</key><string>FanqieTXTDesktopTest</string>
<key>CFBundleName</key><string>FanqieTXT Desktop Test</string>
<key>CFBundlePackageType</key><string>APPL</string>
<key>LSUIElement</key><true/>
</dict></plist>`, os.Getpid())
	for _, f := range []struct {
		name string
		data []byte
		mode os.FileMode
	}{
		{"Info.plist", []byte(plist), 0600},
		{"Resources/" + desktopTraceFile, []byte(trace), 0600},
		{"MacOS/FanqieTXTDesktopTest", binary, 0700},
	} {
		if err := os.WriteFile(filepath.Join(contents, f.name), f.data, f.mode); err != nil {
			t.Fatal(err)
		}
	}
	runTestCommand(t, "/usr/bin/codesign", "--force", "--sign", "-", bundle)
	runTestCommand(t, "/usr/bin/open", "-a", bundle)
	first := awaitDesktopEvent(t, trace, "open", 0)
	t.Cleanup(func() { _ = syscall.Kill(first, syscall.SIGTERM) })

	runTestCommand(t, "/usr/bin/open", "-a", bundle)
	if reopened := awaitDesktopEvent(t, trace, "open", 1); reopened != first {
		t.Fatalf("reopen went to PID %d, wanted %d", reopened, first)
	}
	stopDesktopTest(t, trace, first)

	runTestCommand(t, "/usr/bin/open", "-a", bundle)
	second := awaitDesktopEvent(t, trace, "open", 2)
	t.Cleanup(func() { _ = syscall.Kill(second, syscall.SIGTERM) })
	if second == first {
		t.Fatal("starting after Quit did not create a new process")
	}
	stopDesktopTest(t, trace, second)
}

func stopDesktopTest(t *testing.T, trace string, pid int) {
	t.Helper()
	if err := syscall.Kill(pid, syscall.SIGTERM); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		if errors.Is(syscall.Kill(pid, 0), syscall.ESRCH) {
			data, _ := os.ReadFile(trace)
			if !strings.Contains(string(data), fmt.Sprintf("stop %d\n", pid)) {
				t.Fatalf("process %d exited without running its cleanup", pid)
			}
			return
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("macOS application PID %d did not exit", pid)
}

func awaitDesktopEvent(t *testing.T, path, event string, ordinal int) int {
	t.Helper()
	deadline := time.Now().Add(15 * time.Second)
	var data []byte
	for time.Now().Before(deadline) {
		data, _ = os.ReadFile(path)
		count := 0
		for _, row := range strings.Split(string(data), "\n") {
			kind, pid, ok := strings.Cut(row, " ")
			if !ok || kind != event {
				continue
			}
			if count == ordinal {
				id, err := strconv.Atoi(pid)
				if err != nil || id < 1 {
					t.Fatalf("invalid desktop trace: %q", row)
				}
				return id
			}
			count++
		}
		time.Sleep(40 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s event %d: %q", event, ordinal+1, data)
	return 0
}

func runTestCommand(t *testing.T, name string, args ...string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	if data, err := exec.CommandContext(ctx, name, args...).CombinedOutput(); err != nil {
		t.Fatalf("%s %v: %v\n%s", name, args, err, data)
	}
}
