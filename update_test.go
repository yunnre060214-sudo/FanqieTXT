package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

func TestUpdateChecksStableReleaseAndUsesTrustedURL(t *testing.T) {
	var hits atomic.Int32
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, `{"tag_name":"v99.10.0","html_url":"https://invalid.example/",
			"assets":[{"name":"FanqieTXT-macOS-Apple-Silicon-v99.10.0.zip","state":"uploaded",
			"browser_download_url":"https://invalid.example/package.zip"}]}`)
	}))
	defer stub.Close()
	checker := &updateChecker{client: stub.Client(), endpoint: stub.URL}
	want := releasesPage + "/download/v99.10.0/FanqieTXT-macOS-Apple-Silicon-v99.10.0.zip"
	for i := 0; i < 2; i++ {
		got, err := checker.latest(context.Background())
		if err != nil || !got.Available || got.URL != want || got.Current != version {
			t.Fatalf("update = %+v, %v", got, err)
		}
	}
	if hits.Load() != 1 {
		t.Fatalf("made %d network calls", hits.Load())
	}
}

func TestUpdateIgnoresPrereleaseAndOlderTag(t *testing.T) {
	for _, data := range []string{
		`{"tag_name":"v1.0.0"}`,
		`{"tag_name":"v99.10.0-rc.1","prerelease":true}`,
		`{"tag_name":"v99.10.0","draft":true}`,
	} {
		stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			fmt.Fprint(w, data)
		}))
		checker := &updateChecker{client: stub.Client(), endpoint: stub.URL}
		got, err := checker.fetch(context.Background())
		stub.Close()
		if err != nil || got.Available || got.URL != "" || got.Page != releasesPage {
			t.Fatalf("update = %+v, %v for %s", got, err, data)
		}
	}
}
