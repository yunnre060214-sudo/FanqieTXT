package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestKeylessSourceChecksChapterIdentity(t *testing.T) {
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("method") != "chapter" || q.Get("id") != "7276384138653862966" ||
			q.Get("chapter") != "11,13" || q.Has("key") || r.Header.Get("Cookie") != "" {
			t.Error("unexpected parameters in public chapter request")
		}
		fmt.Fprint(w, `{"code":1,"data":{"bookId":"7276384138653862966","items":[
			{"id":"7276384138653862966","chapter":13,"chapter_id":7279983198358995463,"chapter_title":"第三章","word_number":300,"content":"只返回了试读。"},
			{"id":"7276384138653862966","chapter":11,"chapter_id":7279983198358995456,"chapter_title":"第一章","word_number":9,"content":"第一章\n\n这一段为完整正文。"}
		]}}`)
	}))
	defer stub.Close()
	source := &keylessSource{client: stub.Client(), endpoint: stub.URL}
	const bookID = "7276384138653862966"
	items, err := source.chapters(context.Background(), bookID, []int{11, 13})
	if err != nil {
		t.Fatal(err)
	}
	body, err := items[11].text(bookID, Chapter{ID: "7279983198358995456"})
	if err != nil || !strings.Contains(body, "完整正文") || strings.HasPrefix(body, "第一章") {
		t.Fatalf("wrong parsed response: %q, %v", body, err)
	}
	if _, err := items[11].text(bookID, Chapter{ID: "7279983198358995457"}); err == nil {
		t.Error("different chapter ID was accepted")
	}
	if _, err := items[13].text(bookID, Chapter{ID: "7279983198358995463"}); err == nil {
		t.Error("incomplete chapter body was accepted")
	}
}
