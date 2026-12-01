package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const keylessSourceURL = "https://oiapi.net/api/FqRead"
const keylessBatchSize = 15
const keylessInterval = 1500 * time.Millisecond

type keylessSource struct {
	client   *http.Client
	endpoint string
}

func newKeylessSource() *keylessSource {
	return &keylessSource{
		endpoint: keylessSourceURL,
		client: httpsClient(60*time.Second, func(req *http.Request, via []*http.Request) error {
			if len(via) >= 3 || req.URL.Scheme != "https" || req.URL.Port() != "" || req.URL.User != nil {
				return http.ErrUseLastResponse
			}
			host := req.URL.Hostname()
			if host != "oiapi.net" {
				return http.ErrUseLastResponse
			}
			return nil
		}),
	}
}

type keylessChapter struct {
	BookID    json.RawMessage `json:"id"`
	ChapterID json.RawMessage `json:"chapter_id"`
	Number    int             `json:"chapter"`
	Title     string          `json:"chapter_title"`
	Words     int             `json:"word_number"`
	Content   string          `json:"content"`
}

type keylessGatewayError struct{ code int }

func (e *keylessGatewayError) Error() string {
	return fmt.Sprintf("OIAPI 返回 HTTP %d，可稍后继续", e.code)
}

type keylessReply struct {
	Code int `json:"code"`
	Data struct {
		BookID json.RawMessage  `json:"bookId"`
		Items  []keylessChapter `json:"items"`
	} `json:"data"`
}

func (s *keylessSource) chapters(ctx context.Context, bookID string, numbers []int) (map[int]keylessChapter, error) {
	serials := make([]string, 0, len(numbers))
	for _, n := range numbers {
		serials = append(serials, strconv.Itoa(n))
	}
	q := url.Values{"method": {"chapter"}, "id": {bookID}, "chapter": {strings.Join(serials, ",")}, "type": {"json"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.endpoint+"?"+q.Encode(), nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", "application/json")
	res, err := s.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errors.New("无法连接 OIAPI，可稍后继续")
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusOK:
	case http.StatusUnauthorized, http.StatusForbidden:
		return nil, errors.New("OIAPI 当前拒绝匿名访问")
	case http.StatusTooManyRequests:
		return nil, errors.New("OIAPI 当前限流，可稍后继续")
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return nil, &keylessGatewayError{code: res.StatusCode}
	default:
		return nil, fmt.Errorf("OIAPI 返回 HTTP %d，可稍后继续", res.StatusCode)
	}
	const maxBatchBytes = 16 << 20
	raw, err := io.ReadAll(io.LimitReader(res.Body, maxBatchBytes+1))
	if err != nil || len(raw) > maxBatchBytes || !utf8.Valid(raw) {
		return nil, errors.New("OIAPI 批次响应不完整，当前下载已暂停")
	}
	var reply keylessReply
	if err := json.Unmarshal(raw, &reply); err != nil {
		return nil, errors.New("无法识别 OIAPI 的数据格式")
	}
	if reply.Code != 1 {
		return nil, fmt.Errorf("OIAPI 返回状态 %d，当前下载已暂停", reply.Code)
	}
	if numericID(reply.Data.BookID) != bookID {
		return nil, errors.New("OIAPI 返回的书籍编号与番茄目录不一致")
	}
	items := make(map[int]keylessChapter, len(reply.Data.Items))
	for _, item := range reply.Data.Items {
		if _, exists := items[item.Number]; exists {
			return nil, errors.New("OIAPI 返回了重复的章节序号")
		}
		items[item.Number] = item
	}
	return items, nil
}

func numericID(raw json.RawMessage) string {
	return strings.Trim(string(raw), `"`)
}

func (item keylessChapter) text(bookID string, chapter Chapter) (string, error) {
	if numericID(item.BookID) != bookID || numericID(item.ChapterID) != chapter.ID {
		return "", errors.New("OIAPI 返回的章节编号与番茄目录不一致")
	}
	return validateFullText(item.Content, item.Title, max(chapter.Words, item.Words))
}

func (a *app) runKeyless(ctx context.Context, j *job, first, last int) (string, string) {
	_, bookID := officialLink(j.book.URL)
	var nextRequest time.Time
	for offset := first; offset <= last; offset += keylessBatchSize {
		end := min(last, offset+keylessBatchSize-1)
		var numbers []int
		for number := offset; number <= end; number++ {
			chapter := j.book.Chapters[number-1]
			if !chapter.Paid && !a.cache.readable(chapterFile(chapter.ID, false)) {
				numbers = append(numbers, number)
			}
		}
		var batch map[int]keylessChapter
		if len(numbers) > 0 {
			if !waitForRequest(ctx, nextRequest) {
				break
			}
			j.mu.Lock()
			j.status.Current = fmt.Sprintf("正在从 OIAPI 获取第 %d 至 %d 项", numbers[0], numbers[len(numbers)-1])
			j.mu.Unlock()
			var err error
			batch, err = a.keyless.chapters(ctx, bookID, numbers)
			var gatewayErr *keylessGatewayError
			if errors.As(err, &gatewayErr) && waitForRequest(ctx, time.Now().Add(3*time.Second)) {
				batch, err = a.keyless.chapters(ctx, bookID, numbers)
			}
			if err != nil {
				return "blocked", err.Error()
			}
			nextRequest = time.Now().Add(keylessInterval)
		}
		for number := offset; number <= end; number++ {
			if ctx.Err() != nil {
				break
			}
			chapter := j.book.Chapters[number-1]
			target := chapterFile(chapter.ID, false)
			switch {
			case chapter.Paid:
				j.record(number, chapter, "", false, paidChapter)
			case a.cache.readable(target):
				j.record(number, chapter, target, true, nil)
			default:
				item, ok := batch[number]
				if !ok {
					j.record(number, chapter, "", false, errors.New("OIAPI 未返回该章节"))
					continue
				}
				body, err := item.text(bookID, chapter)
				if err == nil {
					err = a.cache.save(target, body)
					if err != nil {
						err = errors.New("本地缓存写入失败，请检查磁盘空间与权限")
					}
				}
				j.record(number, chapter, target, false, err)
			}
		}
	}
	return "finished", ""
}
