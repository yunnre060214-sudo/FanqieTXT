package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"strings"
	"sync"
	"time"
)

type app struct {
	ctx      context.Context
	site     *siteClient
	full     *fullSource
	keyless  *keylessSource
	browser  browserManager
	cache    chapterCache
	mu       sync.Mutex
	book     Book
	revision int
	job      *job
}

type skippedChapter struct {
	Number int    `json:"number"`
	Title  string `json:"title"`
	Reason string `json:"reason"`
}

type status struct {
	WholeBook bool             `json:"wholeBook"`
	State     string           `json:"state"`
	Message   string           `json:"message"`
	Title     string           `json:"title"`
	Current   string           `json:"current"`
	Start     int              `json:"start"`
	End       int              `json:"end"`
	Done      int              `json:"done"`
	Saved     int              `json:"saved"`
	Cached    int              `json:"cached"`
	Locked    int              `json:"locked"`
	Failed    int              `json:"failed"`
	Issues    []skippedChapter `json:"issues"`
}

type savedChapter struct {
	Chapter Chapter
	Path    string
}

type job struct {
	done   chan struct{}
	mu     sync.Mutex
	cancel context.CancelFunc
	book   Book
	status status
	saved  []savedChapter
}

func (j *job) running() bool {
	select {
	case <-j.done:
		return false
	default:
		return true
	}
}

func (j *job) snapshot() status {
	j.mu.Lock()
	defer j.mu.Unlock()
	s := j.status
	if len(s.Issues) > 80 {
		s.Issues = s.Issues[:80]
	}
	s.Issues = append([]skippedChapter(nil), s.Issues...)
	return s
}

func (a *app) lookup(w http.ResponseWriter, r *http.Request) {
	var input struct{ URL string }
	if !readJSON(w, r, &input) {
		return
	}
	book, err := a.site.lookup(r.Context(), input.URL)
	if err != nil {
		invalid(w, http.StatusBadRequest, err.Error())
		return
	}
	a.mu.Lock()
	a.book = book
	a.revision++
	revision := a.revision
	a.mu.Unlock()
	response(w, http.StatusOK, struct {
		Book
		Revision int `json:"revision"`
	}{book, revision})
}

func (a *app) start(w http.ResponseWriter, r *http.Request) {
	var input struct {
		Start, End, Revision int
		Mode                 string
		Key                  string
	}
	if !readJSON(w, r, &input) {
		return
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.job != nil && a.job.running() {
		invalid(w, http.StatusConflict, "已有下载任务在运行")
		return
	}
	if input.Revision != a.revision || input.Start < 1 || input.End < input.Start || input.End > len(a.book.Chapters) {
		invalid(w, http.StatusBadRequest, "请重新加载目录或修正章节范围")
		return
	}
	if input.Mode != "full" && input.Mode != "public" && input.Mode != "browser" && input.Mode != "oi" {
		invalid(w, http.StatusBadRequest, "请选择正文来源")
		return
	}
	if input.Mode == "oi" {
		kind, _ := officialLink(a.book.URL)
		if kind != "page" {
			invalid(w, http.StatusBadRequest, "请使用作品页加载完整目录，再使用免密钥全文")
			return
		}
	}
	input.Key = strings.TrimSpace(input.Key)
	if len(input.Key) > 512 {
		invalid(w, http.StatusBadRequest, "接口密钥格式无效")
		return
	}
	if input.Mode == "browser" && a.browser.active() == nil {
		for _, c := range a.book.Chapters[input.Start-1 : input.End] {
			if (c.Locked || c.Paid) && !a.cache.readable(chapterFile(c.ID, true)) &&
				!a.cache.readable(chapterFile(c.ID, false)) {
				invalid(w, http.StatusBadRequest, "请先打开 Chrome 登录窗口，并确认账号能阅读全文")
				return
			}
		}
	}
	if input.Mode == "full" && input.Key == "" {
		for _, c := range a.book.Chapters[input.Start-1 : input.End] {
			if c.Locked && !c.Paid && !a.cache.readable(chapterFile(c.ID, false)) {
				invalid(w, http.StatusBadRequest, "所选范围含网页受限章节，请在下方填写道友 API 密钥")
				return
			}
		}
	}
	ctx, cancel := context.WithCancel(a.ctx)
	j := &job{done: make(chan struct{}), cancel: cancel, book: a.book, status: status{
		State: "running", Start: input.Start, End: input.End, Title: a.book.Title,
		WholeBook: input.Start == 1 && input.End == len(a.book.Chapters) && strings.Contains(a.book.URL, "/page/"),
	}}
	a.job = j
	initial := j.snapshot()
	go func() {
		defer close(j.done)
		a.run(ctx, j, input.Mode, input.Key)
	}()
	response(w, http.StatusAccepted, initial)
}

func (a *app) openOfficialBrowser(w http.ResponseWriter, r *http.Request) {
	var input struct{}
	if !readJSON(w, r, &input) {
		return
	}
	if err := a.browser.open(r.Context()); err != nil {
		invalid(w, http.StatusBadRequest, err.Error())
		return
	}
	response(w, http.StatusOK, map[string]bool{"ok": true})
}

func (a *app) current() *job {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.job
}

func (a *app) progress(w http.ResponseWriter, r *http.Request) {
	if j := a.current(); j != nil {
		response(w, http.StatusOK, j.snapshot())
		return
	}
	response(w, http.StatusOK, status{State: "idle"})
}

func (a *app) stop(w http.ResponseWriter, r *http.Request) {
	var input struct{}
	if !readJSON(w, r, &input) {
		return
	}
	j := a.current()
	if j == nil {
		response(w, http.StatusOK, status{State: "idle"})
		return
	}
	j.cancel()
	response(w, http.StatusOK, j.snapshot())
}

func (a *app) run(ctx context.Context, j *job, mode, key string) {
	defer j.cancel()
	first, last := j.status.Start, j.status.End
	if mode == "oi" {
		state, message := a.runKeyless(ctx, j, first, last)
		j.finish(ctx, state, message)
		return
	}
	var nextWebsiteRequest, nextFullRequest, nextBrowserRequest time.Time
	finalState, message := "finished", ""
	for i := first; i <= last; i++ {
		if ctx.Err() != nil {
			break
		}
		c := j.book.Chapters[i-1]
		j.mu.Lock()
		j.status.Current = c.Title
		j.mu.Unlock()
		if c.Paid && mode != "browser" {
			j.record(i, c, "", false, paidChapter)
			continue
		}
		if c.Locked && mode == "public" {
			j.record(i, c, "", false, notPublic)
			continue
		}
		cacheName := chapterFile(c.ID, false)
		if a.cache.readable(cacheName) {
			j.record(i, c, cacheName, true, nil)
			continue
		}
		if mode == "browser" && a.cache.readable(chapterFile(c.ID, true)) {
			j.record(i, c, chapterFile(c.ID, true), true, nil)
			continue
		}
		var body string
		err := notPublic
		if !c.Locked && !c.Paid {
			if !waitForRequest(ctx, nextWebsiteRequest) {
				break
			}
			body, err = a.site.chapter(ctx, c.ID)
			nextWebsiteRequest = time.Now().Add(650 * time.Millisecond)
		}
		if mode == "browser" && (errors.Is(err, notPublic) || errors.Is(err, waitingRoom) || errors.Is(err, paidChapter)) {
			if b := a.browser.active(); b != nil {
				if !waitForRequest(ctx, nextBrowserRequest) {
					break
				}
				cacheName = chapterFile(c.ID, true)
				body, err = b.chapter(ctx, c)
				nextBrowserRequest = time.Now().Add(time.Second)
			} else {
				err = browserClosed
			}
		}
		if mode == "full" && errors.Is(err, notPublic) {
			if key == "" {
				finalState, message = "blocked", "该章节需要全文源，请填写密钥后继续"
				break
			}
			if !waitForRequest(ctx, nextFullRequest) {
				break
			}
			body, err = a.full.chapter(ctx, key, c)
			nextFullRequest = time.Now().Add(fullSourceInterval)
		}
		if ctx.Err() != nil {
			break
		}
		if err == nil {
			err = a.cache.save(cacheName, body)
			if err != nil {
				err = errors.New("本地缓存写入失败，请检查磁盘空间与权限")
			}
		}
		j.record(i, c, cacheName, false, err)
		var paused *sourcePaused
		switch {
		case errors.As(err, &paused):
			finalState, message = "blocked", paused.Error()
		case errors.Is(err, waitingRoom):
			finalState, message = "blocked", "官网限制了访问，后续章节已暂停"
		}
		if finalState == "blocked" {
			break
		}
	}
	j.finish(ctx, finalState, message)
}

func (j *job) finish(ctx context.Context, state, message string) {
	j.mu.Lock()
	defer j.mu.Unlock()
	if ctx.Err() != nil {
		state, message = "stopped", "下载已停止"
	}
	j.status.State, j.status.Message, j.status.Current = state, message, ""
}

func waitForRequest(ctx context.Context, next time.Time) bool {
	delay := time.Until(next)
	if delay <= 0 {
		return ctx.Err() == nil
	}
	timer := time.NewTimer(delay)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-timer.C:
		return ctx.Err() == nil
	}
}

func (j *job) record(number int, c Chapter, path string, cached bool, err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.status.Done++
	switch {
	case errors.Is(err, notPublic), errors.Is(err, paidChapter):
		j.status.Locked++
	case err != nil:
		j.status.Failed++
	default:
		j.status.Saved++
		if cached {
			j.status.Cached++
		}
		j.saved = append(j.saved, savedChapter{Chapter: c, Path: path})
		return
	}
	j.status.Issues = append(j.status.Issues, skippedChapter{number, c.Title, err.Error()})
}

func (a *app) download(w http.ResponseWriter, r *http.Request) {
	j := a.current()
	if j == nil {
		http.NotFound(w, r)
		return
	}
	j.mu.Lock()
	if j.status.State == "running" || len(j.saved) == 0 {
		j.mu.Unlock()
		invalid(w, http.StatusConflict, "当前没有可导出的正文")
		return
	}
	s, chapters := j.status, j.saved
	j.mu.Unlock()
	for _, c := range chapters {
		if !a.cache.readable(c.Path) {
			invalid(w, http.StatusConflict, "部分本地缓存已被清除，请重新下载缺失章节")
			return
		}
	}
	suffix := fmt.Sprintf("（%d-%d）", s.Start, s.End)
	if s.Saved != s.End-s.Start+1 {
		suffix = fmt.Sprintf("（%d-%d，已收录%d章）", s.Start, s.End, s.Saved)
	} else if s.WholeBook {
		suffix = "（全书）"
	}
	filename := filenameSafe(j.book.Title) + suffix + ".txt"
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Content-Disposition", mime.FormatMediaType("attachment", map[string]string{"filename": filename}))
	w.Header().Set("X-Download-Options", "noopen")
	_, _ = io.WriteString(w, "\ufeff")
	fmt.Fprintln(w, j.book.Title)
	if j.book.Author != "" {
		fmt.Fprintln(w, "作者："+j.book.Author)
	}
	fmt.Fprintln(w, "来源："+j.book.URL)
	fmt.Fprintf(w, "目录第 %d 至 %d 项 · 收录 %d 章\n", s.Start, s.End, s.Saved)
	if s.Saved != s.End-s.Start+1 {
		fmt.Fprintf(w, "缺失 %d 项，详见文末。\n", s.End-s.Start+1-s.Saved)
	}
	for _, c := range chapters {
		if r.Context().Err() != nil {
			return
		}
		f, err := a.cache.open(c.Path)
		if err != nil {
			fmt.Fprintf(w, "\n\n%s\n\n[本地缓存不可读]\n", c.Chapter.Title)
			continue
		}
		fmt.Fprintf(w, "\n\n%s\n\n", c.Chapter.Title)
		_, err = io.Copy(w, io.LimitReader(f, maxCachedChapter))
		_ = f.Close()
		if err != nil {
			return
		}
	}
	if s.Saved != s.End-s.Start+1 {
		fmt.Fprintln(w, "\n\n未收录章节")
		for _, item := range s.Issues {
			fmt.Fprintf(w, "%d. %s（%s）\n", item.Number, item.Title, item.Reason)
		}
		if next := s.Start + s.Done; next <= s.End {
			fmt.Fprintf(w, "目录第 %d 至 %d 项尚未处理。\n", next, s.End)
		}
	}
}

func filenameSafe(name string) string {
	name = strings.TrimSpace(strings.Map(func(r rune) rune {
		if r < 32 || strings.ContainsRune(`<>:"/\|?*`, r) {
			return '_'
		}
		return r
	}, name))
	name = strings.TrimRight(name, " .")
	runes := []rune(name)
	if len(runes) > 72 {
		name = string(runes[:72])
	}
	if name == "" {
		return "番茄小说"
	}
	return name
}
