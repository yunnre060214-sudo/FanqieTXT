package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/html"
)

var browserAccess = &sourcePaused{"Chrome 中仍未显示完整正文，请确认番茄账号可阅读本章后再继续"}
var browserClosed = &sourcePaused{"请打开独立 Chrome 窗口并登录番茄后再继续"}

type browserManager struct {
	mu      sync.Mutex
	session *officialBrowser
}

func (m *browserManager) active() *officialBrowser {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.session == nil || !m.session.ready() {
		return nil
	}
	return m.session
}

func (m *browserManager) open(ctx context.Context) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if runtime.GOOS != "darwin" {
		return errors.New("独立 Chrome 登录窗口仅支持 macOS")
	}
	if m.session != nil {
		if m.session.ready() {
			return nil
		}
		m.session.shutdown()
		m.session = nil
	}
	home, _ := os.UserHomeDir()
	candidates := []string{
		"/Applications/Google Chrome.app/Contents/MacOS/Google Chrome",
		filepath.Join(home, "Applications/Google Chrome.app/Contents/MacOS/Google Chrome"),
	}
	var executable string
	for _, path := range candidates {
		if info, err := os.Stat(path); err == nil && !info.IsDir() {
			executable = path
			break
		}
	}
	if executable == "" {
		return errors.New("未找到 Google Chrome，请将它安装在「应用程序」中")
	}
	config, err := os.UserConfigDir()
	if err != nil {
		return errors.New("无法找到独立浏览器资料目录")
	}
	b, err := launchOfficialBrowser(ctx, executable, filepath.Join(config, "FanqieTXT", "Chrome"), site)
	if err != nil {
		return err
	}
	m.session = b
	return nil
}

func (m *browserManager) close() {
	m.mu.Lock()
	b := m.session
	m.session = nil
	m.mu.Unlock()
	if b != nil {
		b.shutdown()
	}
}

type officialBrowser struct {
	ctx            context.Context
	terminate      func()
	commands       *os.File
	replies        chan browserReply
	received       chan struct{}
	done           chan struct{}
	gate           chan struct{}
	base           string
	id             int
	chapterSession string
	chapterTarget  string
	pendingTargets []string
}

func (b *officialBrowser) ready() bool {
	if b.ctx.Err() != nil {
		return false
	}
	select {
	case <-b.received:
		return false
	default:
		return true
	}
}

func (b *officialBrowser) shutdown() {
	if b.ready() {
		ctx, cancel := context.WithTimeout(context.Background(), 750*time.Millisecond)
		_ = b.call(ctx, "", "Browser.close", nil, nil)
		select {
		case <-b.done:
		case <-ctx.Done():
		}
		cancel()
	}
	b.terminate()
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-b.done:
	case <-timer.C:
	}
}

type browserReply struct {
	ID     int                       `json:"id"`
	Result json.RawMessage           `json:"result"`
	Error  *struct{ Message string } `json:"error"`
}

func launchOfficialBrowser(ctx context.Context, executable, profile, base string, additionalFlags ...string) (*officialBrowser, error) {
	if err := ensurePrivateDirs(profile); err != nil {
		return nil, errors.New("无法安全地打开独立 Chrome 资料目录")
	}
	input, commands, err := os.Pipe()
	if err != nil {
		return nil, err
	}
	defer input.Close()
	output, replies, err := os.Pipe()
	if err != nil {
		commands.Close()
		return nil, err
	}
	defer replies.Close()

	options := []string{"--remote-debugging-pipe", "--no-first-run", "--no-default-browser-check",
		"--disable-background-mode", "--disable-breakpad", "--user-data-dir=" + profile}
	options = append(options, additionalFlags...)
	cmd := exec.Command(executable, append(options, base+"/")...)
	cmd.ExtraFiles = []*os.File{input, replies}
	configureBrowserProcess(cmd)
	if err := ctx.Err(); err != nil {
		commands.Close()
		output.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		commands.Close()
		output.Close()
		return nil, errors.New("无法启动独立 Chrome 窗口")
	}
	// Closing the child ends here lets the parent detect pipe closure promptly.
	input.Close()
	replies.Close()

	browserCtx, cancel := context.WithCancel(context.Background())
	b := &officialBrowser{
		ctx: browserCtx, commands: commands, replies: make(chan browserReply, 4),
		received: make(chan struct{}), done: make(chan struct{}), gate: make(chan struct{}, 1), base: base,
	}
	b.terminate = sync.OnceFunc(func() {
		cancel()
		commands.Close()
		output.Close()
		killBrowserProcess(cmd)
	})
	go b.receive(output)
	go func() {
		_ = cmd.Wait()
		b.terminate()
		<-b.received
		close(b.done)
	}()
	probe, finish := context.WithTimeout(ctx, 12*time.Second)
	defer finish()
	if err := b.call(probe, "", "Browser.getVersion", nil, nil); err != nil {
		b.terminate()
		b.shutdown()
		return nil, errors.New("独立 Chrome 窗口无法连接，可重新打开")
	}
	return b, nil
}

func (b *officialBrowser) receive(output *os.File) {
	defer close(b.received)
	r := bufio.NewReaderSize(output, 32<<10)
	var packet bytes.Buffer
	for {
		chunk, err := r.ReadSlice(0)
		if packet.Len()+len(chunk) > 16<<20 {
			return
		}
		packet.Write(chunk)
		if errors.Is(err, bufio.ErrBufferFull) {
			continue
		}
		if err != nil {
			return
		}
		var reply browserReply
		valid := json.Unmarshal(packet.Bytes()[:packet.Len()-1], &reply) == nil && reply.ID != 0
		// Keep normal reply allocations small after reading a large chapter.
		if packet.Cap() > 256<<10 {
			packet = bytes.Buffer{}
		} else {
			packet.Reset()
		}
		if valid {
			select {
			case b.replies <- reply:
			case <-b.ctx.Done():
				return
			}
		}
	}
}

func (b *officialBrowser) call(ctx context.Context, session, method string, params, result any) error {
	select {
	case b.gate <- struct{}{}:
		defer func() { <-b.gate }()
	case <-ctx.Done():
		return ctx.Err()
	case <-b.ctx.Done():
		return browserClosed
	}
	if !b.ready() {
		return browserClosed
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	b.id++
	request, err := json.Marshal(struct {
		ID      int    `json:"id"`
		Session string `json:"sessionId,omitempty"`
		Method  string `json:"method"`
		Params  any    `json:"params,omitempty"`
	}{b.id, session, method, params})
	if err != nil {
		return err
	}
	deadline, _ := ctx.Deadline()
	if err := b.commands.SetWriteDeadline(deadline); err != nil {
		return browserClosed
	}
	canceled := make(chan struct{})
	stopDeadline := context.AfterFunc(ctx, func() {
		_ = b.commands.SetWriteDeadline(time.Now())
		close(canceled)
	})
	_, err = b.commands.Write(append(request, 0))
	if !stopDeadline() {
		<-canceled
	}
	if err != nil {
		// A partial write leaves the Chrome pipe out of sync.
		b.terminate()
		return browserClosed
	}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-b.ctx.Done():
			return browserClosed
		case <-b.received:
			return browserClosed
		case reply := <-b.replies:
			if reply.ID != b.id {
				continue
			}
			if reply.Error != nil {
				return errors.New("Chrome 无法读取当前页面")
			}
			if result != nil {
				return json.Unmarshal(reply.Result, result)
			}
			return nil
		}
	}
}

func (b *officialBrowser) setChapterTab(ctx context.Context) error {
	for len(b.pendingTargets) > 0 {
		target := b.pendingTargets[0]
		if ctx.Err() != nil {
			return ctx.Err()
		}
		_ = b.call(ctx, "", "Target.closeTarget", map[string]string{"targetId": target}, nil)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		b.pendingTargets = b.pendingTargets[1:]
	}
	var tab struct{ TargetID string }
	err := b.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank", "background": true}, &tab)
	if err != nil {
		return err
	}
	if tab.TargetID == "" {
		return browserClosed
	}
	b.chapterTarget = tab.TargetID
	var session struct{ SessionID string }
	err = b.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": tab.TargetID, "flatten": true}, &session)
	if err != nil || session.SessionID == "" {
		b.discardChapterTab()
		return browserClosed
	}
	b.chapterSession = session.SessionID
	return nil
}

func (b *officialBrowser) discardChapterTab() {
	if b.chapterTarget != "" {
		b.pendingTargets = append(b.pendingTargets, b.chapterTarget)
	}
	b.chapterSession, b.chapterTarget = "", ""
}

const chapterSnapshot = `((expected, alternate) => {
	const url = location.origin + location.pathname;
	if (url !== expected && url !== alternate) return {url};
	const visible = node => node.getClientRects().length > 0 && getComputedStyle(node).visibility !== 'hidden';
	const body = document.querySelector('.muye-reader-content');
	const locked = Array.from(document.querySelectorAll('.muye-to-fanqie,.muye-to-vip-login-btn,#captcha_container,.verify-wrap')).some(visible);
	if (!body || locked || document.readyState === 'loading') return {url};
	const state = [...document.scripts].find(node => node.textContent.includes('window.__INITIAL_STATE__'));
	const encoded = /[\uE000-\uF8FF\u{F0000}-\u{FFFFD}\u{100000}-\u{10FFFD}]/u.test(body.textContent);
	const html = encoded ? document.documentElement.outerHTML : (state?.outerHTML ?? '') + body.outerHTML;
	return {url, html: html.length <= 2000000 ? html : ''};
})`

func (b *officialBrowser) chapter(ctx context.Context, c Chapter) (string, error) {
	task, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	if b.chapterSession == "" {
		if err := b.setChapterTab(task); err != nil {
			return "", browserClosed
		}
	}
	address := b.base + "/reader/" + c.ID
	alternate := strings.Replace(address, "://fanqienovel.com", "://www.fanqienovel.com", 1)
	expectedJSON, _ := json.Marshal(address)
	alternateJSON, _ := json.Marshal(alternate)
	expression := chapterSnapshot + "(" + string(expectedJSON) + "," + string(alternateJSON) + ")"
	if err := b.call(task, b.chapterSession, "Page.navigate", map[string]string{"url": address}, nil); err != nil {
		b.discardChapterTab()
		if task.Err() == nil {
			return "", browserClosed
		}
		return "", browserAccess
	}
	for attempt := 0; attempt < 20; attempt++ {
		if attempt > 0 && !waitForRequest(task, time.Now().Add(350*time.Millisecond)) {
			break
		}
		var response struct {
			Result struct {
				Value struct {
					URL  string
					HTML string
				}
			}
		}
		err := b.call(task, b.chapterSession, "Runtime.evaluate", map[string]any{
			"expression": expression, "returnByValue": true,
		}, &response)
		if b.ctx.Err() != nil {
			return "", browserClosed
		}
		if err != nil {
			continue
		}
		page := response.Result.Value
		if page.URL != address && page.URL != alternate {
			continue
		}
		if page.HTML == "" {
			continue
		}
		tree, err := html.Parse(strings.NewReader(page.HTML))
		if err != nil {
			return "", errors.New("无法识别 Chrome 中的阅读页")
		}
		doc := readerDocument(tree)
		if id := doc.state.Reader.Chapter.ID; id != "" && id != c.ID {
			continue
		}
		body, err := unpackBody(doc)
		if errors.Is(err, notPublic) {
			continue
		}
		if err != nil {
			return "", err
		}
		expected := max(c.Words, decimal(doc.state.Reader.Chapter.WordCount))
		if (c.Locked || c.Paid) && expected == 0 {
			return "", errors.New("当前阅读页缺少字数信息，无法核对受限章节")
		}
		body, err = validateFullText(body, c.Title, expected)
		if err != nil {
			continue
		}
		return body, nil
	}
	return "", browserAccess
}
