package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const fullSourceURL = "https://daoyouapi.com/api/fqxs/index"
const fullSourceInterval = 3100 * time.Millisecond

type fullSource struct {
	client   *http.Client
	endpoint string
}

func newFullSource() *fullSource {
	return &fullSource{
		endpoint: fullSourceURL,
		client:   httpsClient(30*time.Second, nil),
	}
}

type sourcePaused struct{ message string }

func (e *sourcePaused) Error() string { return e.message }

type sourceResponse struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
	Msg     string `json:"msg"`
	Data    struct {
		ID        json.RawMessage `json:"item_id"`
		Title     string          `json:"title"`
		Content   string          `json:"content"`
		Preview   bool            `json:"is_preview"`
		IsPreview bool            `json:"isPreview"`
	} `json:"data"`
}

func (s *fullSource) chapter(ctx context.Context, key string, chapter Chapter) (string, error) {
	query := url.Values{"action": {"content"}, "item_id": {chapter.ID}, "key": {key}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.endpoint+"?"+query.Encode(), nil)
	if err != nil {
		return "", &sourcePaused{"全文源地址无效"}
	}
	req.Header.Set("Accept", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return "", ctx.Err()
		}
		return "", &sourcePaused{"暂时连不上全文源，可稍后继续"}
	}
	defer res.Body.Close()

	if res.StatusCode != http.StatusOK {
		return "", sourceStatusError(res.StatusCode, "")
	}
	const maxChapterBytes = 4 << 20
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxChapterBytes+1))
	if err != nil || len(raw) > maxChapterBytes || !utf8.Valid(raw) {
		return "", &sourcePaused{"全文源返回的数据不完整或格式异常"}
	}
	var reply sourceResponse
	if err := json.Unmarshal(raw, &reply); err != nil {
		return "", &sourcePaused{"全文源返回了无法识别的响应"}
	}
	if reply.Code != http.StatusOK {
		return "", sourceStatusError(reply.Code, reply.Message+" "+reply.Msg)
	}
	var chapterID string
	if err := json.Unmarshal(reply.Data.ID, &chapterID); err != nil {
		chapterID = string(reply.Data.ID)
	}
	if chapterID != chapter.ID {
		return "", errors.New("全文源返回的章节编号与官网目录不一致")
	}
	if reply.Data.Preview || reply.Data.IsPreview {
		return "", errors.New("全文源只返回了试读")
	}
	return validateFullText(reply.Data.Content, reply.Data.Title, chapter.Words)
}

func sourceStatusError(code int, message string) error {
	switch {
	case code == 429 || strings.Contains(message, "频率") || strings.Contains(message, "限流"):
		return &sourcePaused{"全文源已限流，可稍后继续"}
	case code == 401 || code == 402 || code == 403 || strings.Contains(message, "密钥") ||
		strings.Contains(message, "余额") || strings.Contains(message, "额度"):
		return &sourcePaused{"全文源拒绝了请求，请检查接口密钥与可用额度"}
	case code == 404 || strings.Contains(message, "章节不存在"):
		return errors.New("全文源没有找到这一章")
	case code == 451:
		return errors.New("全文源限制了该章节的访问")
	default:
		return &sourcePaused{fmt.Sprintf("全文源返回状态 %d，后续下载已暂停", code)}
	}
}

func validateFullText(text, title string, expected int) (string, error) {
	text = strings.TrimSpace(strings.TrimPrefix(text, "\ufeff"))
	text = strings.ReplaceAll(text, "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	first, rest, split := strings.Cut(text, "\n")
	if split && title != "" && clean(first) == clean(title) {
		text = strings.TrimSpace(rest)
	}
	lower := strings.ToLower(text)
	if text == "" || strings.HasPrefix(lower, "<!doctype") || strings.HasPrefix(lower, "<html") {
		return "", errors.New("全文源没有返回可识别的正文")
	}
	if strings.ContainsRune(text, unicode.ReplacementChar) || strings.IndexFunc(text, privateChar) >= 0 {
		return "", errors.New("全文源返回的正文包含乱码")
	}
	count := 0
	for _, r := range text {
		if !unicode.IsSpace(r) {
			count++
		}
	}
	if expected >= 200 && count*20 < expected*19 {
		return "", fmt.Errorf("正文只有 %d 字符，官网标注 %d 字，疑似不完整", count, expected)
	}
	switch clean(text) {
	case "请下载番茄小说APP阅读全文", "请下载番茄小说 App 阅读全文", "暂无正文", "内容已下架":
		return "", errors.New("全文源只返回了访问提示")
	}
	return text, nil
}
