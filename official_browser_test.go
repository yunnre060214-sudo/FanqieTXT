package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestChromePageAfterLogin(t *testing.T) {
	executable := os.Getenv("FANQIE_CHROME_TEST_EXECUTABLE")
	if executable == "" {
		t.Skip("set FANQIE_CHROME_TEST_EXECUTABLE to run the Chrome integration test")
	}
	content := strings.Repeat("这是通过正常登录流程显示的完整正文。", 60)
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		switch r.URL.Path {
		case "/":
			http.SetCookie(w, &http.Cookie{Name: "my_fixture_session", Value: "reader", Path: "/", HttpOnly: true})
			fmt.Fprint(w, `<title>普通登录页测试</title>`)
		case "/reader/90012", "/reader/90013":
			c, _ := r.Cookie("my_fixture_session")
			body := "这是一小段试读。"
			if c != nil && c.Value == "reader" && r.URL.Path == "/reader/90012" {
				body = content
			}
			id := strings.TrimPrefix(r.URL.Path, "/reader/")
			fmt.Fprintf(w, `<script>window.__INITIAL_STATE__={"reader":{"chapterData":{
				"itemId":"%s","chapterWordNumber":"900","isChapterLock":true
			}}}</script><div class="muye-reader-content"><p>%s</p></div>`, id, body)
			if body == content {
				fmt.Fprint(w, `<div class="muye-to-fanqie" style="display:none">历史提示</div>`)
			} else {
				fmt.Fprint(w, `<div class="muye-to-fanqie">当前只提供试读</div>`)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer stub.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 35*time.Second)
	defer cancel()
	b, err := launchOfficialBrowser(ctx, executable, filepath.Join(t.TempDir(), "FanqieTXT", "Chrome"), stub.URL, "--headless", "--no-sandbox")
	if err != nil {
		t.Fatal(err)
	}
	defer b.shutdown()
	// Chrome needs to finish opening the fixture login page before going to a chapter.
	waitForRequest(ctx, time.Now().Add(600*time.Millisecond))
	body, err := b.chapter(ctx, Chapter{ID: "90012", Locked: true})
	if err != nil || body != content {
		t.Fatalf("chapter was not read from the Chrome profile: %v", err)
	}
	body, err = b.chapter(ctx, Chapter{ID: "90013", Locked: true})
	if body != "" || !errors.Is(err, browserAccess) {
		t.Fatalf("restricted chapter unexpectedly exported: %v", err)
	}

	cache, err := openCache(filepath.Join(t.TempDir(), "FanqieTXT", "v1"))
	if err != nil {
		t.Fatal(err)
	}
	defer cache.root.Close()
	a := &app{browser: browserManager{session: b}, cache: cache}
	j := &job{
		cancel: func() {},
		book:   Book{Chapters: []Chapter{{ID: "90012", Locked: true}}},
		status: status{Start: 1, End: 1, State: "running"},
	}
	a.run(ctx, j, "browser", "")
	s := j.snapshot()
	if s.Saved != 1 || !a.cache.readable(chapterFile("90012", true)) {
		t.Fatalf("download job did not save the authorized chapter: %+v", s)
	}
}
