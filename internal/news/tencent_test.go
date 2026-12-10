package news

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"
)

func TestTencentSourceDecodesAndDeduplicates(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("symbol") != "sh600000" || r.URL.Query().Get("type") != "2" {
			t.Fatalf("unexpected query: %s", r.URL.RawQuery)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"code":0,"data":{"data":[
			{"id":"n1","symbol":"sh600000","title":"浦发银行中标大单","time":"2026-12-10 15:00:00","url":"https://example.test/1","src":"测试来源"},
			{"id":"n1","symbol":"sh600000","title":"重复","time":"2026-12-10 15:00:00"},
			{"id":"n2","symbol":"sz000001","title":"错误股票","time":"2026-12-10 15:00:00"},
			{"id":"n3","symbol":"sh600000","title":"","time":"2026-12-10 15:00:00"}
		]}}`))
	}))
	defer server.Close()
	source := NewTencentSource(server.URL, time.Second, 0)
	docs, err := source.Fetch(context.Background(), Stock{Code: "sh600000", Name: "浦发银行"}, KindNews, 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 1 || docs[0].SourceID != "news:n1" || docs[0].Title != "浦发银行中标大单" {
		t.Fatalf("docs = %+v", docs)
	}
	if docs[0].PublishedAt.Location().String() != "Asia/Shanghai" {
		t.Fatalf("timezone = %s", docs[0].PublishedAt.Location())
	}
}

func TestTencentSourceFetchesNextPageUntilTotalPage(t *testing.T) {
	pages := []int{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		page, _ := strconv.Atoi(r.URL.Query().Get("page"))
		pages = append(pages, page)
		w.Header().Set("Content-Type", "application/json")
		rows := []map[string]any{}
		if page == 1 {
			for i := 0; i < 50; i++ {
				rows = append(rows, map[string]any{
					"id": "p1-" + strconv.Itoa(i), "symbol": "sh600000", "title": "浦发银行中标订单",
					"time": "2026-12-10 15:00:00", "url": "https://example.test/p1", "src": "测试来源",
				})
			}
		} else {
			rows = append(rows, map[string]any{
				"id": "p2-0", "symbol": "sh600000", "title": "浦发银行业绩预增",
				"time": "2026-12-10 14:00:00", "url": "https://example.test/p2", "src": "测试来源",
			})
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"code": 0,
			"data": map[string]any{"total_num": 51, "total_page": 2, "data": rows},
		})
	}))
	defer server.Close()

	source := NewTencentSource(server.URL, time.Second, 0)
	docs, err := source.Fetch(context.Background(), Stock{Code: "sh600000", Name: "浦发银行"}, KindNews, 60)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 51 {
		t.Fatalf("docs = %d, want 51", len(docs))
	}
	if len(pages) != 2 || pages[0] != 1 || pages[1] != 2 {
		t.Fatalf("requested pages = %v, want [1 2]", pages)
	}
	if docs[len(docs)-1].SourceID != "news:p2-0" {
		t.Fatalf("last document = %+v", docs[len(docs)-1])
	}
}
