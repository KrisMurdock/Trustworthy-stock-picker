package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/config"
	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/storage"
)

func TestCLINewsInitSyncAndStatus(t *testing.T) {
	var now time.Time
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.URL.Path == "/universe/count":
			fmt.Fprint(w, "1")
		case r.URL.Path == "/universe/list":
			if r.URL.Query().Get("node") == "sh_a" {
				fmt.Fprint(w, `[{"symbol":"sh600000","code":"600000","name":"浦发银行"}]`)
			} else {
				fmt.Fprint(w, `[{"symbol":"sz000001","code":"000001","name":"平安银行"}]`)
			}
		case r.URL.Path == "/boards":
			if r.URL.Query().Get("fs") == "m:90+t:3" {
				fmt.Fprint(w, `{"rc":0,"data":{"total":1,"diff":[{"f12":"BK0002","f14":"金融科技"}]}}`)
				return
			}
			if r.URL.Query().Get("fs") == "m:90+t:2" {
				fmt.Fprint(w, `{"rc":0,"data":{"total":1,"diff":[{"f12":"BK0001","f14":"银行"}]}}`)
				return
			}
			fmt.Fprint(w, `{"rc":0,"data":{"total":2,"diff":[{"f12":"600000","f13":1,"f14":"浦发银行"},{"f12":"000001","f13":0,"f14":"平安银行"}]}}`)
		case r.URL.Path == "/news":
			if r.URL.Query().Get("type") == "2" {
				fmt.Fprintf(w, `{"code":0,"data":{"total_num":1,"total_page":1,"data":[{"id":"n1","symbol":"sh600000","title":"浦发银行中标5亿元订单，业绩预增","time":%q,"url":"https://example.test/n1","src":"测试来源","summary":"公司公告中标"}]}}`, now.Format("2006-01-02 15:04:05"))
				return
			}
			fmt.Fprint(w, `{"code":0,"data":{"total_num":0,"total_page":1,"data":[]}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()

	root := t.TempDir()
	data := filepath.Join(root, "data")
	useBuiltinConfig(t, data, "sh600000")
	t.Setenv("STOCK_WATCHER_NEWS_UNIVERSE_ENDPOINT", server.URL+"/universe/list")
	t.Setenv("STOCK_WATCHER_NEWS_UNIVERSE_COUNT_ENDPOINT", server.URL+"/universe/count")
	t.Setenv("STOCK_WATCHER_NEWS_BOARD_ENDPOINT", server.URL+"/boards")
	t.Setenv("STOCK_WATCHER_NEWS_TENCENT_ENDPOINT", server.URL+"/news")
	t.Setenv("STOCK_WATCHER_NEWS_REQUEST_INTERVAL", "350ms")
	t.Setenv("STOCK_WATCHER_NEWS_LLM_ENABLED", "false")

	now = time.Now().In(time.FixedZone("CST", 8*60*60))
	if err := run([]string{"news-status"}); err == nil {
		t.Fatal("news-status succeeded before init-news")
	}
	if err := run([]string{"init-news"}); err != nil {
		t.Fatalf("init-news: %v", err)
	}
	if _, err := os.Stat(filepath.Join(data, "news.db")); err != nil {
		t.Fatalf("news.db missing: %v", err)
	}
	if _, err := os.Stat(filepath.Join(data, "market.db")); !os.IsNotExist(err) {
		t.Fatalf("news initialization touched market.db: %v", err)
	}
	if err := run([]string{"news-sync", "-codes", "sh600000", "-workers", "1", "-limit", "1", "-refresh-meta"}); err != nil {
		t.Fatalf("news-sync: %v", err)
	}
	if err := run([]string{"news-status"}); err != nil {
		t.Fatalf("news-status: %v", err)
	}

	db, err := storage.OpenNewsView(data, false)
	if err != nil {
		t.Fatalf("OpenNewsView: %v", err)
	}
	defer db.Close()
	status, err := db.LoadStatus(context.Background())
	if err != nil {
		t.Fatalf("LoadStatus: %v", err)
	}
	if status.Stocks != 2 || status.Sectors != 2 || status.Articles < 1 || status.Signals < 1 || status.AsOf == "" || status.LastRun.Status != "complete" {
		t.Fatalf("unexpected news status: %+v", status)
	}
}

func newsCheckConfig(t *testing.T) config.Config {
	t.Helper()
	c := config.Defaults()
	c.DataDir = t.TempDir()
	c.RequireCIFS = false
	c.News.Enabled = true
	return c
}

func assertNewsCheck(t *testing.T, value any, status string, initialized bool) map[string]any {
	t.Helper()
	result, ok := value.(map[string]any)
	if !ok {
		t.Fatalf("news check type = %T", value)
	}
	if result["status"] != status || result["initialized"] != initialized {
		t.Fatalf("news check = %+v", result)
	}
	return result
}

func TestCheckNewsReportsInitializationWithoutBlockingMarketCheck(t *testing.T) {
	c := newsCheckConfig(t)
	result, err := checkNews(context.Background(), c)
	if err != nil {
		t.Fatalf("checkNews uninitialized: %v", err)
	}
	check := assertNewsCheck(t, result, "not_initialized", false)
	if check["hint"] != "run stock-watcher init-news" {
		t.Fatalf("uninitialized hint = %v", check["hint"])
	}

	db, err := storage.InitNews(c.DataDir, false)
	if err != nil {
		t.Fatalf("InitNews: %v", err)
	}
	now := time.Date(2026, 12, 10, 19, 10, 0, 0, time.FixedZone("CST", 8*60*60))
	if err := db.SaveRun(context.Background(), storage.NewsRun{ID: "run", StartedAt: now, FinishedAt: now, Status: "complete"}); err != nil {
		t.Fatalf("SaveRun: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	result, err = checkNews(context.Background(), c)
	if err != nil {
		t.Fatalf("checkNews ready: %v", err)
	}
	check = assertNewsCheck(t, result, "ready", true)
	if check["last_run_status"] != "complete" {
		t.Fatalf("ready result = %+v", check)
	}
}

func TestCheckNewsReportsUnreadableDatabaseWithoutBlockingMarketCheck(t *testing.T) {
	c := newsCheckConfig(t)
	if err := os.Mkdir(filepath.Join(c.DataDir, "news.db"), 0700); err != nil {
		t.Fatal(err)
	}
	result, err := checkNews(context.Background(), c)
	if err != nil {
		t.Fatalf("checkNews unreadable: %v", err)
	}
	check := assertNewsCheck(t, result, "unavailable", false)
	if check["error"] != "news database is unavailable" {
		t.Fatalf("unreadable result = %+v", check)
	}
}
