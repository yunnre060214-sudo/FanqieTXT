package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFullBookThroughAPI(t *testing.T) {
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/page/90001":
			fmt.Fprint(w, `<h1>样书</h1>
<div class="chapter-item"><a class="chapter-item-title" href="/reader/90011">第一章</a></div>
<div class="chapter-item"><a class="chapter-item-title" href="/reader/90012">第二章</a><span class="chapter-item-lock"></span></div>
<div class="chapter-item"><a class="chapter-item-title" href="/reader/90013">第三章</a><span class="chapter-item-lock"></span></div>`)
		case "/reader/90011":
			fmt.Fprint(w, `<div class="muye-reader-content"><p>第一章的公开正文。</p></div>`)
		case "/provider":
			q := r.URL.Query()
			if q.Get("action") != "content" || q.Get("key") != "test-key" {
				http.Error(w, "invalid request", http.StatusUnauthorized)
				return
			}
			var title string
			switch q.Get("item_id") {
			case "90012":
				title = "第二章"
			case "90013":
				title = "第三章"
			default:
				http.NotFound(w, r)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"code": 200, "data": map[string]string{
					"item_id": q.Get("item_id"), "title": title, "content": title + "\n" + title + "的完整正文。",
				},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer stub.Close()
	cache, err := openCache(filepath.Join(t.TempDir(), "FanqieTXT", "v1"))
	if err != nil {
		t.Fatal(err)
	}
	defer cache.root.Close()
	a := &app{
		ctx:   context.Background(),
		site:  &siteClient{client: stub.Client(), base: stub.URL},
		full:  &fullSource{client: stub.Client(), endpoint: stub.URL + "/provider"},
		cache: cache,
	}
	read := func(body string) (*httptest.ResponseRecorder, *http.Request) {
		r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		return httptest.NewRecorder(), r
	}
	w, r := read(`{"url":"https://fanqienovel.com/page/90001"}`)
	a.lookup(w, r)
	if w.Code != http.StatusOK || len(a.book.Chapters) != 3 {
		t.Fatalf("catalog status = %d; catalog size = %d", w.Code, len(a.book.Chapters))
	}
	w, r = read(`{"start":1,"end":3,"revision":1,"mode":"full"}`)
	a.start(w, r)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("full mode without the required key returned %d", w.Code)
	}
	w, r = read(`{"start":1,"end":3,"revision":1,"mode":"full","key":"test-key"}`)
	a.start(w, r)
	if w.Code != http.StatusAccepted {
		t.Fatalf("job start status = %d: %s", w.Code, w.Body.String())
	}
	job := a.current()
	deadline := time.After(10 * time.Second)
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for job.snapshot().State == "running" {
		select {
		case <-deadline:
			job.cancel()
			t.Fatal("download did not finish")
		case <-ticker.C:
		}
	}
	if s := job.snapshot(); !s.WholeBook || s.Saved != 3 || s.Failed != 0 {
		t.Fatalf("incomplete download: %+v", s)
	}
	w = httptest.NewRecorder()
	a.download(w, httptest.NewRequest(http.MethodGet, "/", nil))
	out := w.Body.String()
	for _, chapter := range []string{"第一章的公开正文。", "第二章的完整正文。", "第三章的完整正文。"} {
		if !strings.Contains(out, chapter) {
			t.Fatalf("missing chapter %q", chapter)
		}
	}
	if strings.Contains(out, "未收录章节") || strings.Contains(out, "test-key") {
		t.Fatal("unexpected missing chapters or key in export")
	}
}

func TestRejectPreviewAndBadCredentials(t *testing.T) {
	if _, err := validateFullText("短预览", "章名", 1500); err == nil {
		t.Error("short response appeared as complete")
	}
	if _, err := validateFullText("正\ue521文", "章名", 0); err == nil {
		t.Error("unmapped characters appeared as complete")
	}
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"code":403,"msg":"密钥错误 secret-key","data":null}`)
	}))
	defer stub.Close()
	s := &fullSource{client: stub.Client(), endpoint: stub.URL}
	_, err := s.chapter(context.Background(), "secret-key", Chapter{ID: "90012"})
	var paused *sourcePaused
	if !errors.As(err, &paused) || strings.Contains(err.Error(), "secret-key") {
		t.Fatalf("expected a pause with a sanitized error: %v", err)
	}
}
