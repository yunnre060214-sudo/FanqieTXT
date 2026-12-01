package main

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const releasesPage = "https://github.com/yunnre060214-sudo/FanqieTXT/releases"
const latestReleaseAPI = "https://api.github.com/repos/yunnre060214-sudo/FanqieTXT/releases/latest"

type updateStatus struct {
	Available bool   `json:"available"`
	Current   string `json:"current"`
	Latest    string `json:"latest,omitempty"`
	Page      string `json:"page"`
	URL       string `json:"url,omitempty"`
}

type updateChecker struct {
	client    *http.Client
	endpoint  string
	mu        sync.Mutex
	until     time.Time
	cached    updateStatus
	cachedErr error
	inFlight  chan struct{}
}

func newUpdateChecker() *updateChecker {
	return &updateChecker{client: httpsClient(8*time.Second, nil), endpoint: latestReleaseAPI}
}

func (u *updateChecker) check(w http.ResponseWriter, r *http.Request) {
	result, err := u.latest(r.Context())
	if err != nil {
		invalid(w, http.StatusBadGateway, "暂时无法查询 GitHub 发布版本，请稍后再试")
		return
	}
	response(w, http.StatusOK, result)
}

func (u *updateChecker) latest(ctx context.Context) (updateStatus, error) {
	for {
		u.mu.Lock()
		if time.Now().Before(u.until) {
			result, err := u.cached, u.cachedErr
			u.mu.Unlock()
			return result, err
		}
		if pending := u.inFlight; pending != nil {
			u.mu.Unlock()
			select {
			case <-ctx.Done():
				return updateStatus{}, ctx.Err()
			case <-pending:
			}
			continue
		}
		u.inFlight = make(chan struct{})
		u.mu.Unlock()

		result, err := u.fetch(ctx)
		u.mu.Lock()
		switch {
		case err == nil:
			u.cached, u.cachedErr, u.until = result, nil, time.Now().Add(10*time.Minute)
		case ctx.Err() == nil:
			u.cached, u.cachedErr, u.until = result, err, time.Now().Add(20*time.Second)
		}
		close(u.inFlight)
		u.inFlight = nil
		u.mu.Unlock()
		return result, err
	}
}

func (u *updateChecker) fetch(ctx context.Context) (updateStatus, error) {
	result := updateStatus{Current: version, Page: releasesPage}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.endpoint, nil)
	if err != nil {
		return result, err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "FanqieTXT/"+version)
	res, err := u.client.Do(req)
	if err != nil {
		return result, err
	}
	defer res.Body.Close()
	if res.StatusCode == http.StatusNotFound {
		return result, nil
	}
	if res.StatusCode != http.StatusOK {
		return result, errors.New("无法访问发布接口")
	}
	const maxRelease = 1 << 20
	data, err := io.ReadAll(io.LimitReader(res.Body, maxRelease+1))
	if err != nil || len(data) > maxRelease {
		return result, errors.New("发布接口响应不完整")
	}
	var release struct {
		Tag        string `json:"tag_name"`
		Draft      bool
		Prerelease bool
		Assets     []struct{ Name, State string }
	}
	if err := json.Unmarshal(data, &release); err != nil {
		return result, err
	}
	if release.Draft || release.Prerelease {
		return result, nil
	}
	tag, ok := strings.CutPrefix(release.Tag, "v")
	remote, parsed := versionParts(tag)
	if !ok || !parsed {
		return result, errors.New("发布版本号无效")
	}
	result.Latest = tag
	current, _ := versionParts(version)
	if !newerVersion(remote, current) {
		return result, nil
	}
	result.Available = true
	result.Page = releasesPage + "/tag/" + release.Tag
	packageName := "FanqieTXT-macOS-Apple-Silicon-v" + tag + ".zip"
	for _, asset := range release.Assets {
		if asset.Name == packageName && asset.State == "uploaded" {
			result.URL = releasesPage + "/download/" + release.Tag + "/" + packageName
			break
		}
	}
	return result, nil
}

func versionParts(text string) ([3]uint64, bool) {
	var version [3]uint64
	fields := strings.Split(text, ".")
	if len(fields) != len(version) {
		return version, false
	}
	for i, field := range fields {
		n, err := strconv.ParseUint(field, 10, 32)
		if err != nil || strconv.FormatUint(n, 10) != field {
			return version, false
		}
		version[i] = n
	}
	return version, true
}

func newerVersion(candidate, current [3]uint64) bool {
	for i, field := range candidate {
		if field != current[i] {
			return field > current[i]
		}
	}
	return false
}
