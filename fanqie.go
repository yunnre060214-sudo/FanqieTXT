package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"golang.org/x/net/html"
)

const site = "https://fanqienovel.com"

var (
	inputURL    = regexp.MustCompile(`https?://[^\s<>"。，“”《》]+`)
	itemPath    = regexp.MustCompile(`^/(page|reader)/([0-9]{5,22})/?$`)
	bareID      = regexp.MustCompile(`^[0-9]{5,22}$`)
	fontURL     = regexp.MustCompile(`/awesome-font/[^/]+/([0-9a-f]+)\.(?:woff2?|otf)\b`)
	fontRule    = regexp.MustCompile(`(?i)@font-face\s*\{[^}]+\}`)
	waitingRoom = errors.New("网站要求验证或限制了访问，请稍后再试")
	paidChapter = errors.New("官网标记为需购买的章节")
	notPublic   = errors.New("网页仅提供试读或提示去 App 阅读")
	//go:embed font-map.json
	fontJSON []byte
	fontMaps = loadFontMaps()
)

type Chapter struct {
	ID     string `json:"id"`
	Title  string `json:"title"`
	Locked bool   `json:"locked"`
	Paid   bool   `json:"paid,omitempty"`
	Words  int    `json:"-"`
}

type Book struct {
	Title        string    `json:"title"`
	Author       string    `json:"author"`
	URL          string    `json:"url"`
	Chapters     []Chapter `json:"chapters"`
	Selected     int       `json:"selected"`
	Preview      string    `json:"preview,omitempty"`
	PreviewError string    `json:"previewError,omitempty"`
}

type chapterData struct {
	ID        string          `json:"itemId"`
	Title     string          `json:"title"`
	BookID    string          `json:"bookId"`
	BookName  string          `json:"bookName"`
	Author    string          `json:"author"`
	WordCount string          `json:"chapterWordNumber"`
	Locked    bool            `json:"isChapterLock"`
	NeedPay   json.RawMessage `json:"needPay"`
}

type initialState struct {
	Page struct {
		BookID   string          `json:"bookId"`
		Title    string          `json:"bookName"`
		Author   string          `json:"author"`
		Count    json.RawMessage `json:"chapterTotal"`
		Volumes  [][]chapterData `json:"chapterListWithVolume"`
		Chapters []chapterData   `json:"chapterList"`
	} `json:"page"`
	Reader struct {
		Chapter chapterData `json:"chapterData"`
	} `json:"reader"`
}

type document struct {
	tree  *html.Node
	state initialState
}

type siteClient struct {
	client *http.Client
	base   string
}

func newSiteClient() *siteClient {
	return &siteClient{base: site, client: httpsClient(18*time.Second, func(req *http.Request, via []*http.Request) error {
		if len(via) >= 5 || !official(req.URL) {
			return errors.New("跳转目的地不是番茄小说公开网页")
		}
		return nil
	})}
}

func official(u *url.URL) bool {
	if u.Scheme != "https" || u.User != nil || u.Port() != "" {
		return false
	}
	switch strings.ToLower(u.Hostname()) {
	case "fanqienovel.com", "www.fanqienovel.com":
		return true
	}
	return false
}

func parseInput(input string) (string, string, error) {
	input = strings.TrimSpace(input)
	if bareID.MatchString(input) {
		return "page", input, nil
	}
	if strings.HasPrefix(input, "fanqienovel.com/") || strings.HasPrefix(input, "www.fanqienovel.com/") {
		input = "https://" + input
	}
	address := strings.TrimRight(inputURL.FindString(input), ".,，。；;)]）】>！")
	u, err := url.Parse(address)
	if err == nil && u.Scheme == "http" {
		u.Scheme = "https"
	}
	if err != nil || !official(u) {
		return "", "", errors.New("请粘贴 fanqienovel.com 的作品页或章节页链接")
	}
	match := itemPath.FindStringSubmatch(u.Path)
	if match == nil {
		return "", "", errors.New("请使用 /page/作品编号 或 /reader/章节编号链接")
	}
	return match[1], match[2], nil
}

type requestError struct {
	message string
	retry   bool
}

func (e *requestError) Error() string { return e.message }

func (s *siteClient) fetch(ctx context.Context, kind, id string) (document, error) {
	var doc document
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, s.base+"/"+kind+"/"+id, nil)
	if err != nil {
		return doc, err
	}
	req.Header.Set("User-Agent", "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36")
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	req.Header.Set("Accept-Language", "zh-CN,zh;q=0.9")
	res, err := s.client.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return doc, ctx.Err()
		}
		return doc, &requestError{"连接番茄小说失败，请检查网络后重试", true}
	}
	defer res.Body.Close()
	switch {
	case res.StatusCode == 403 || res.StatusCode == 429:
		return doc, waitingRoom
	case res.StatusCode == 404:
		return doc, errors.New("该页面不存在或已经下架")
	case res.StatusCode != 200:
		return doc, &requestError{fmt.Sprintf("官网返回 HTTP %d", res.StatusCode), res.StatusCode >= 500}
	}

	const maxBytes = 16 << 20
	body, err := io.ReadAll(io.LimitReader(res.Body, maxBytes+1))
	if err != nil {
		return doc, &requestError{"网页下载中断", true}
	}
	if len(body) > maxBytes {
		return doc, errors.New("网页太大，无法读取")
	}
	doc.tree, err = html.Parse(strings.NewReader(string(body)))
	if err != nil {
		return doc, errors.New("无法解析网页")
	}
	match := itemPath.FindStringSubmatch(res.Request.URL.Path)
	if match == nil || match[1] != kind || match[2] != id {
		return doc, waitingRoom
	}
	if find(doc.tree, func(n *html.Node) bool {
		return attr(n, "id") == "captcha_container" || hasClass(n, "verify-wrap")
	}) != nil {
		return doc, waitingRoom
	}
	return readerDocument(doc.tree), nil
}

func readerDocument(tree *html.Node) document {
	doc := document{tree: tree}
	script := find(doc.tree, func(n *html.Node) bool {
		return element(n, "script") && strings.Contains(textContent(n), "window.__INITIAL_STATE__")
	})
	if script != nil {
		_, state, _ := strings.Cut(textContent(script), "window.__INITIAL_STATE__")
		state = strings.TrimLeft(strings.TrimSpace(state), "= \n\t")
		_ = json.NewDecoder(strings.NewReader(state)).Decode(&doc.state)
	}
	return doc
}

func (s *siteClient) lookup(ctx context.Context, input string) (Book, error) {
	kind, id, err := parseInput(input)
	if err != nil {
		return Book{}, err
	}
	if kind == "page" {
		return s.book(ctx, id)
	}

	doc, err := s.fetch(ctx, "reader", id)
	if err != nil {
		return Book{}, err
	}
	meta := doc.state.Reader.Chapter
	if meta.ID != "" && meta.ID != id {
		return Book{}, errors.New("官网返回了其他章节")
	}
	if !bareID.MatchString(meta.BookID) {
		for _, a := range all(doc.tree, func(n *html.Node) bool { return element(n, "a") }) {
			if k, bookID := officialLink(attr(a, "href")); k == "page" {
				meta.BookID = bookID
				break
			}
		}
	}
	if meta.Title == "" {
		meta.Title = clean(textContent(find(doc.tree, func(n *html.Node) bool { return hasClass(n, "muye-reader-title") })))
	}
	if meta.Title == "" {
		return Book{}, errors.New("未在网页找到章节标题，页面可能已下架或改版")
	}
	book := Book{Title: meta.BookName, Author: meta.Author, URL: site + "/reader/" + id,
		Chapters: []Chapter{{ID: id, Title: meta.Title, Locked: meta.Locked, Paid: requiresPayment(meta.NeedPay), Words: decimal(meta.WordCount)}}, Selected: 1}
	if book.Title == "" {
		book.Title = meta.Title
	}
	if bareID.MatchString(meta.BookID) {
		if full, bookErr := s.book(ctx, meta.BookID); bookErr == nil {
			for i, c := range full.Chapters {
				if c.ID == id {
					full.Selected = i + 1
					full.Chapters[i].Locked = c.Locked || meta.Locked
					full.Chapters[i].Paid = c.Paid || requiresPayment(meta.NeedPay)
					full.Chapters[i].Words = decimal(meta.WordCount)
					book = full
					break
				}
			}
		} else if ctx.Err() != nil {
			return Book{}, ctx.Err()
		}
	}
	if body, bodyErr := readBody(doc); bodyErr == nil {
		book.Preview = excerpt(body, 250)
	} else {
		book.PreviewError = bodyErr.Error()
		if errors.Is(bodyErr, notPublic) {
			book.Chapters[book.Selected-1].Locked = true
		}
	}
	return book, nil
}

func officialLink(href string) (string, string) {
	u, err := url.Parse(href)
	if err != nil {
		return "", ""
	}
	if u.Host != "" && u.Scheme == "" {
		u.Scheme = "https"
	}
	if (u.Host != "" || u.Scheme != "") && !official(u) {
		return "", ""
	}
	match := itemPath.FindStringSubmatch(u.Path)
	if match == nil {
		return "", ""
	}
	return match[1], match[2]
}

func (s *siteClient) book(ctx context.Context, id string) (Book, error) {
	doc, err := s.fetch(ctx, "page", id)
	if err != nil {
		return Book{}, err
	}
	meta := doc.state.Page
	if meta.BookID != "" && meta.BookID != id {
		return Book{}, errors.New("官网返回了其他作品")
	}
	book := Book{Title: clean(meta.Title), Author: clean(meta.Author), URL: site + "/page/" + id}
	if book.Title == "" {
		book.Title = clean(textContent(find(doc.tree, func(n *html.Node) bool { return element(n, "h1") })))
	}
	if book.Author == "" {
		book.Author = clean(textContent(find(doc.tree, func(n *html.Node) bool { return hasClass(n, "author-name-text") })))
	}
	items := all(doc.tree, func(n *html.Node) bool { return hasClass(n, "chapter-item") })
	siteChapters := make(map[string]chapterData, len(items))
	for _, volume := range meta.Volumes {
		for _, chapter := range volume {
			siteChapters[chapter.ID] = chapter
		}
	}
	for _, chapter := range meta.Chapters {
		siteChapters[chapter.ID] = chapter
	}
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		link := find(item, func(n *html.Node) bool {
			return element(n, "a") && hasClass(n, "chapter-item-title")
		})
		kind, chapterID := officialLink(attr(link, "href"))
		if kind != "reader" || seen[chapterID] {
			continue
		}
		seen[chapterID] = true
		title := clean(textContent(link))
		if title == "" {
			title = "第" + strconv.Itoa(len(book.Chapters)+1) + "项"
		}
		metadata := siteChapters[chapterID]
		book.Chapters = append(book.Chapters, Chapter{
			ID: chapterID, Title: title,
			Locked: metadata.Locked || find(item, func(n *html.Node) bool { return hasClass(n, "chapter-item-lock") }) != nil,
			Paid:   requiresPayment(metadata.NeedPay), Words: decimal(metadata.WordCount),
		})
	}
	if len(book.Chapters) == 0 || book.Title == "" {
		return Book{}, errors.New("网页没有可识别的章节目录，作品可能已下架或需要在 App 内打开")
	}
	if expected := stringInt(meta.Count); expected > len(book.Chapters) {
		return Book{}, fmt.Errorf("网页仅返回 %d 项，官网目录显示共 %d 项，请稍后重试", len(book.Chapters), expected)
	}
	return book, nil
}

func stringInt(raw json.RawMessage) int {
	return decimal(strings.Trim(string(raw), `"`))
}

func decimal(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

func requiresPayment(raw json.RawMessage) bool {
	return string(raw) == "true" || stringInt(raw) > 0
}

func (s *siteClient) chapter(ctx context.Context, id string) (string, error) {
	doc, err := s.fetch(ctx, "reader", id)
	var network *requestError
	if errors.As(err, &network) && network.retry {
		timer := time.NewTimer(2 * time.Second)
		defer timer.Stop()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-timer.C:
			doc, err = s.fetch(ctx, "reader", id)
		}
	}
	if err != nil {
		return "", err
	}
	if actual := doc.state.Reader.Chapter.ID; actual != "" && actual != id {
		return "", errors.New("官网返回了其他章节")
	}
	if requiresPayment(doc.state.Reader.Chapter.NeedPay) {
		return "", paidChapter
	}
	return readBody(doc)
}

func readBody(doc document) (string, error) {
	if doc.state.Reader.Chapter.Locked || find(doc.tree, func(n *html.Node) bool {
		return hasClass(n, "muye-to-vip-login-btn") || hasClass(n, "muye-to-fanqie")
	}) != nil {
		return "", notPublic
	}
	return unpackBody(doc)
}

func unpackBody(doc document) (string, error) {
	container := find(doc.tree, func(n *html.Node) bool { return hasClass(n, "muye-reader-content") })
	if container == nil {
		return "", errors.New("网页没有可识别的正文，可能需要在 App 内阅读")
	}
	var paragraphs []string
	for _, p := range all(container, func(n *html.Node) bool { return element(n, "p") }) {
		if line := strings.TrimSpace(textContent(p)); line != "" {
			paragraphs = append(paragraphs, line)
		}
	}
	if len(paragraphs) == 0 {
		return "", errors.New("网页返回空正文")
	}
	raw := strings.Join(paragraphs, "\n\n")
	reported, _ := strconv.Atoi(doc.state.Reader.Chapter.WordCount)
	if reported > 200 && len([]rune(strings.Join(paragraphs, "")))*4 < reported {
		return "", notPublic
	}
	if strings.IndexFunc(raw, privateChar) < 0 {
		return raw, nil
	}
	font := activeFontID(doc.tree, container)
	table := fontMaps[font]
	if len(table) == 0 {
		return "", errors.New("官网用了暂未识别的正文字体，已跳过这一章")
	}
	missing := false
	restored := strings.Map(func(r rune) rune {
		if replace, ok := table[r]; ok {
			return replace
		}
		if privateChar(r) {
			missing = true
		}
		return r
	}, raw)
	if missing {
		return "", errors.New("正文字体中有无法还原的字，已跳过这一章")
	}
	return restored, nil
}

func activeFontID(root, content *html.Node) string {
	var fontClass string
	for n := content; n != nil && fontClass == ""; n = n.Parent {
		for _, c := range strings.Fields(attr(n, "class")) {
			if strings.HasPrefix(c, "font-") {
				fontClass = strings.TrimPrefix(c, "font-")
				break
			}
		}
	}
	if fontClass == "" {
		return ""
	}
	for _, style := range all(root, func(n *html.Node) bool { return element(n, "style") }) {
		for _, rule := range fontRule.FindAllString(textContent(style), -1) {
			if !strings.Contains(rule, fontClass) {
				continue
			}
			if m := fontURL.FindStringSubmatch(rule); m != nil {
				return m[1]
			}
		}
	}
	return ""
}

func privateChar(r rune) bool { return unicode.Is(unicode.Co, r) }

func loadFontMaps() map[string]map[rune]rune {
	var raw map[string]map[string]string
	if err := json.Unmarshal(fontJSON, &raw); err != nil {
		panic(err)
	}
	maps := make(map[string]map[rune]rune, len(raw))
	for family, mapping := range raw {
		table := make(map[rune]rune, len(mapping))
		for key, value := range mapping {
			table[[]rune(key)[0]] = []rune(value)[0]
		}
		maps[family] = table
	}
	return maps
}

func element(n *html.Node, tag string) bool {
	return n != nil && n.Type == html.ElementNode && n.Data == tag
}

func attr(n *html.Node, key string) string {
	if n == nil {
		return ""
	}
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

func hasClass(n *html.Node, class string) bool {
	for _, c := range strings.Fields(attr(n, "class")) {
		if c == class {
			return true
		}
	}
	return false
}

func find(n *html.Node, match func(*html.Node) bool) *html.Node {
	if n == nil || match(n) {
		return n
	}
	for c := n.FirstChild; c != nil; c = c.NextSibling {
		if found := find(c, match); found != nil {
			return found
		}
	}
	return nil
}

func all(n *html.Node, match func(*html.Node) bool) []*html.Node {
	var result []*html.Node
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		if n == nil {
			return
		}
		if match(n) {
			result = append(result, n)
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return result
}

func textContent(n *html.Node) string {
	if n == nil {
		return ""
	}
	var result strings.Builder
	rootNode := n
	var walk func(*html.Node)
	walk = func(n *html.Node) {
		switch {
		case n.Type == html.TextNode:
			result.WriteString(n.Data)
		case element(n, "br"):
			result.WriteByte('\n')
		case element(n, "script") || element(n, "style"):
			if n != rootNode {
				return
			}
		}
		for c := n.FirstChild; c != nil; c = c.NextSibling {
			walk(c)
		}
	}
	walk(n)
	return result.String()
}

func clean(text string) string { return strings.Join(strings.Fields(text), " ") }

func excerpt(text string, limit int) string {
	r := []rune(text)
	if len(r) <= limit {
		return text
	}
	return string(r[:limit]) + "…"
}
