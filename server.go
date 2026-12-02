package main

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"os"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

//go:embed ui.html
var ui []byte

//go:embed ui.css
var styles []byte

//go:embed ui.js
var scripts []byte

const sessionIdle = 5 * time.Minute

type desktopReady func(showDashboard func())

func serve(parent context.Context, cachePath string, ready desktopReady) error {
	if err := parent.Err(); err != nil {
		return err
	}
	cache, err := openCache(cachePath)
	if err != nil {
		return fmt.Errorf("无法打开本地章节缓存目录: %w", err)
	}
	defer cache.root.Close()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		return err
	}
	defer listener.Close()
	var key [32]byte
	if _, err := rand.Read(key[:]); err != nil {
		return err
	}
	host := listener.Addr().String()
	prefix := "/" + hex.EncodeToString(key[:]) + "/"
	address := "http://" + host + prefix
	ctx, cancel := context.WithCancel(parent)
	defer cancel()
	program := &app{ctx: ctx, site: newSiteClient(), full: newFullSource(), keyless: newKeylessSource(), cache: cache}
	updates := newUpdateChecker()
	var lastActivity atomic.Int64
	started := time.Now()
	touch := func() { lastActivity.Store(int64(time.Since(started))) }
	server := &http.Server{
		Handler:           localHandler(host, prefix, program, updates, touch, cancel),
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 3 * time.Second,
		ReadTimeout:       10 * time.Second,
		IdleTimeout:       30 * time.Second,
		MaxHeaderBytes:    16 << 10,
	}
	result := make(chan error, 1)
	go func() { result <- server.Serve(listener) }()
	if ready == nil {
		fmt.Println(address)
	} else {
		go cancelWhenIdle(ctx, started, &lastActivity, sessionIdle, cancel)
		var openMu sync.Mutex
		var lastOpen time.Time
		ready(func() {
			openMu.Lock()
			if ctx.Err() != nil || time.Since(lastOpen) < 750*time.Millisecond {
				openMu.Unlock()
				return
			}
			lastOpen = time.Now()
			touch()
			openMu.Unlock()
			if err := openBrowser(address); err != nil {
				fmt.Fprintln(os.Stderr, "FanqieTXT: 无法打开默认浏览器", err)
			}
		})
	}

	var serveErr error
	select {
	case serveErr = <-result:
	case <-ctx.Done():
	}
	cancel()
	shutdownCtx, finish := context.WithTimeout(context.Background(), 4*time.Second)
	defer finish()
	if err := server.Shutdown(shutdownCtx); err != nil {
		_ = server.Close()
	}
	program.browser.close()
	if j := program.current(); j != nil {
		select {
		case <-j.done:
		case <-shutdownCtx.Done():
		}
	}
	program.site.client.CloseIdleConnections()
	program.full.client.CloseIdleConnections()
	program.keyless.client.CloseIdleConnections()
	updates.client.CloseIdleConnections()
	if errors.Is(serveErr, http.ErrServerClosed) {
		return nil
	}
	return serveErr
}

func cancelWhenIdle(ctx context.Context, started time.Time, last *atomic.Int64, idle time.Duration, cancel context.CancelFunc) {
	check := time.NewTimer(idle)
	defer check.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-check.C:
			remaining := idle - (time.Since(started) - time.Duration(last.Load()))
			if remaining <= 0 {
				cancel()
				return
			}
			check.Reset(remaining)
		}
	}
}

func localHandler(host, prefix string, program *app, updates *updateChecker, touch, quit func()) http.Handler {
	mux := http.NewServeMux()
	asset := func(contentType string, data []byte) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", contentType)
			_, _ = w.Write(data)
		}
	}
	rendered := bytes.Replace(ui, []byte("{{version}}"), []byte(version), 1)
	mux.HandleFunc("GET "+prefix+"{$}", asset("text/html; charset=utf-8", rendered))
	mux.HandleFunc("GET "+prefix+"ui.css", asset("text/css; charset=utf-8", styles))
	mux.HandleFunc("GET "+prefix+"ui.js", asset("text/javascript; charset=utf-8", scripts))
	mux.HandleFunc("POST "+prefix+"api/book", program.lookup)
	mux.HandleFunc("POST "+prefix+"api/start", program.start)
	mux.HandleFunc("GET "+prefix+"api/status", program.progress)
	mux.HandleFunc("POST "+prefix+"api/stop", program.stop)
	mux.HandleFunc("POST "+prefix+"api/browser", program.openOfficialBrowser)
	mux.HandleFunc("GET "+prefix+"api/update", updates.check)
	mux.HandleFunc("GET "+prefix+"download", program.download)
	mux.HandleFunc("POST "+prefix+"api/quit", func(w http.ResponseWriter, r *http.Request) {
		var input struct{}
		if !readJSON(w, r, &input) {
			return
		}
		defer quit()
		controller := http.NewResponseController(w)
		_ = controller.SetWriteDeadline(time.Now().Add(time.Second))
		response(w, http.StatusOK, map[string]bool{"ok": true})
		_ = controller.Flush()
	})
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self'; connect-src 'self'; base-uri 'none'; frame-ancestors 'none'; form-action 'none'")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		fetchSite := r.Header.Get("Sec-Fetch-Site")
		if r.Host != host || (r.Header.Get("Origin") != "" && r.Header.Get("Origin") != "http://"+host) ||
			(fetchSite != "" && fetchSite != "same-origin" && fetchSite != "none") {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		if !strings.HasPrefix(r.URL.Path, prefix) || r.URL.RawPath != "" {
			http.NotFound(w, r)
			return
		}
		if strings.HasPrefix(r.URL.Path, prefix+"api/") && r.Header.Get("X-FanqieTXT") != "1" {
			http.Error(w, "Forbidden", http.StatusForbidden)
			return
		}
		touch()
		mux.ServeHTTP(w, r)
	})
}

func response(w http.ResponseWriter, code int, value any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(value)
}

func invalid(w http.ResponseWriter, code int, message string) {
	response(w, code, map[string]string{"error": message})
}

func readJSON(w http.ResponseWriter, r *http.Request, value any) bool {
	mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if mediaType != "application/json" {
		invalid(w, http.StatusUnsupportedMediaType, "请求格式无效")
		return false
	}
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, 8192))
	decoder.DisallowUnknownFields()
	if decoder.Decode(value) != nil || decoder.Decode(new(any)) != io.EOF {
		invalid(w, http.StatusBadRequest, "请求格式无效")
		return false
	}
	return true
}
