package main

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestLocalRequestIsolation(t *testing.T) {
	const host, prefix = "127.0.0.1:12224", "/private-session/"
	quits, activity := 0, 0
	handler := localHandler(host, prefix, &app{}, &updateChecker{}, func() { activity++ }, func() { quits++ })
	tests := []struct {
		name, urlHost, path, origin, site, session, body string
		want                                             int
	}{
		{"foreign-host", "other.example", prefix + "api/quit", "", "", "1", "{}", 403},
		{"foreign-origin", host, prefix + "api/quit", "https://other.example", "", "1", "{}", 403},
		{"cross-site-navigation", host, prefix + "api/quit", "", "cross-site", "1", "{}", 403},
		{"missing-token", host, "/api/quit", "", "", "1", "{}", 404},
		{"missing-header", host, prefix + "api/quit", "", "", "", "{}", 403},
		{"invalid-json", host, prefix + "api/quit", "", "", "1", "{}{}", 400},
		{"same-origin", host, prefix + "api/quit", "http://" + host, "same-origin", "1", "{}", 200},
	}
	for _, c := range tests {
		t.Run(c.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodPost, "http://"+c.urlHost+c.path, strings.NewReader(c.body))
			r.Header.Set("Origin", c.origin)
			r.Header.Set("Sec-Fetch-Site", c.site)
			r.Header.Set("X-FanqieTXT", c.session)
			r.Header.Set("Content-Type", "application/json")
			w := httptest.NewRecorder()
			handler.ServeHTTP(w, r)
			if w.Code != c.want {
				t.Fatalf("status = %d, want %d", w.Code, c.want)
			}
			if policy := w.Header().Get("Content-Security-Policy"); strings.Contains(policy, "unsafe-inline") || !strings.Contains(policy, "frame-ancestors 'none'") {
				t.Fatalf("CSP = %q", policy)
			}
		})
	}
	if quits != 1 || activity != 2 {
		t.Fatalf("quits = %d, activity = %d", quits, activity)
	}
}

func TestShutdownCancelsActiveDownload(t *testing.T) {
	entered := make(chan struct{})
	requestCanceled := make(chan struct{})
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		close(entered)
		<-r.Context().Done()
		close(requestCanceled)
	}))
	defer stub.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cache := testCache(t)
	program := &app{ctx: ctx, revision: 1, cache: cache, site: &siteClient{client: stub.Client(), base: stub.URL},
		book: Book{URL: site + "/page/90001", Chapters: []Chapter{{ID: "90011"}}},
	}
	handler := localHandler("localhost", "/token/", program, &updateChecker{}, func() {}, cancel)
	post := func(path, data string) int {
		req := httptest.NewRequest(http.MethodPost, "http://localhost/token/api/"+path, strings.NewReader(data))
		req.Header.Set("X-FanqieTXT", "1")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, req)
		return w.Code
	}
	if code := post("start", `{"start":1,"end":1,"revision":1,"mode":"public"}`); code != http.StatusAccepted {
		t.Fatalf("start returned %d", code)
	}
	waitForDone(t, entered)
	if code := post("quit", "{}"); code != http.StatusOK {
		t.Fatalf("quit returned %d", code)
	}
	waitForDone(t, requestCanceled)
	work := program.current()
	waitForDone(t, work.done)
	if state := work.snapshot().State; state != "stopped" {
		t.Fatalf("state = %q", state)
	}
}

func TestIdleSessionStops(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	started := time.Now().Add(-time.Hour)
	var activity atomic.Int64
	go cancelWhenIdle(ctx, started, &activity, 10*time.Millisecond, cancel)
	waitForDone(t, ctx.Done())
}

func TestPrivateCacheReadsLegacyAndRejectsSymlinks(t *testing.T) {
	cache := testCache(t)
	name := chapterFile("90011", false)
	if err := os.WriteFile(filepath.Join(cache.root.Name(), name), []byte("旧缓存"), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := cache.open(name)
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(file)
	file.Close()
	if err != nil || string(data) != "旧缓存" {
		t.Fatalf("legacy cache read = %q, %v", data, err)
	}
	outside := filepath.Join(t.TempDir(), "private.txt")
	if err := os.WriteFile(outside, []byte("私有内容"), 0600); err != nil {
		t.Fatal(err)
	}
	link := chapterFile("90012", false)
	if err := os.Symlink(outside, filepath.Join(cache.root.Name(), link)); err != nil {
		t.Fatal(err)
	}
	if _, err := cache.open(link); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("opening cache symlink: %v", err)
	}
	if err := cache.save(link, "新缓存"); err != nil {
		t.Fatal(err)
	}
	data, err = os.ReadFile(outside)
	if err != nil || string(data) != "私有内容" {
		t.Fatalf("external file changed: %q, %v", data, err)
	}
}

func waitForDone(t *testing.T, done <-chan struct{}) {
	t.Helper()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("operation did not stop within the deadline")
	}
}

func testCache(t *testing.T) chapterCache {
	t.Helper()
	cache, err := openCache(filepath.Join(t.TempDir(), "FanqieTXT", "v1"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { cache.root.Close() })
	return cache
}
