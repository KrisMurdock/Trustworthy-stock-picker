package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/config"
	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/logging"
	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/storage"
)

func seedNewsDB(t *testing.T, dir string) {
	t.Helper()
	db, err := storage.InitNews(dir, false)
	if err != nil {
		t.Fatalf("InitNews: %v", err)
	}
	now := time.Date(2026, 12, 10, 16, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	ctx := context.Background()
	if err := db.SaveStockSnapshot(ctx, []storage.NewsStock{
		{Code: "sh600000", Name: "浦发银行", Exchange: "sh", Active: true, UpdatedAt: now},
		{Code: "sz000001", Name: "平安银行", Exchange: "sz", Active: true, UpdatedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveSectorSnapshot(ctx, []storage.NewsSector{
		{Code: "BK0001", Name: "银行", Kind: "industry", Source: "test", Active: true, UpdatedAt: now},
		{Code: "BK0002", Name: "金融科技", Kind: "concept", Source: "test", Active: true, UpdatedAt: now},
	}, []storage.NewsStockSector{
		{StockCode: "sh600000", SectorCode: "BK0001", Primary: true, UpdatedAt: now},
		{StockCode: "sz000001", SectorCode: "BK0001", UpdatedAt: now},
		{StockCode: "sz000001", SectorCode: "BK0002", UpdatedAt: now},
	}, []string{"BK0001", "BK0002"}); err != nil {
		t.Fatal(err)
	}
	articles := []storage.NewsArticle{
		{Source: "test", SourceID: "a1", Title: "浦发银行中标5亿元订单", Summary: "公司公告中标", URL: "https://example.test/a1", Publisher: "测试", PublishedAt: now.Add(-time.Hour), FetchedAt: now, ContentHash: "h1"},
		{Source: "test", SourceID: "a2", Title: "浦发银行收到监管问询函", Summary: "涉嫌违规", URL: "https://example.test/a2", Publisher: "测试", PublishedAt: now.Add(-2 * time.Hour), FetchedAt: now, ContentHash: "h2"},
	}
	ids, err := db.SaveArticles(ctx, articles, []storage.NewsArticleStock{
		{Source: "test", SourceID: "a1", StockCode: "sh600000", LinkMethod: "test", LinkConfidence: 1},
		{Source: "test", SourceID: "a2", StockCode: "sh600000", LinkMethod: "test", LinkConfidence: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveArticleSignals(ctx, []storage.NewsSignal{
		{ArticleID: ids["test\x00a1"], StockCode: "sh600000", Polarity: "positive", EventType: "order", Materiality: 80, Confidence: 0.9, Score: 0.72, Summary: "中标", Evidence: "中标5亿元订单", Model: "rules", CreatedAt: now},
		{ArticleID: ids["test\x00a2"], StockCode: "sh600000", Polarity: "negative", EventType: "regulatory", Materiality: 75, Confidence: 0.85, Score: 0.63, Summary: "问询", Evidence: "监管问询函", Model: "rules", CreatedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	asOf := now.Format("2006-01-02")
	for _, item := range []storage.NewsStockSignal{
		{AsOf: asOf, StockCode: "sh600000", PositiveScore: 0.72, NegativeScore: 0.63, NetScore: 0.09, PositiveCount: 1, NegativeCount: 1, PreviewPositiveTitle: "浦发银行中标5亿元订单", PreviewNegativeTitle: "浦发银行收到监管问询函", LLMStatus: "rules", UpdatedAt: now},
		{AsOf: asOf, StockCode: "sz000001", PositiveScore: 0, NegativeScore: 0, NetScore: 0, LLMStatus: "rules", UpdatedAt: now},
	} {
		if err := db.SaveStockSignal(ctx, item); err != nil {
			t.Fatal(err)
		}
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

func TestNewsPagesAndAssetsAreEmbedded(t *testing.T) {
	c := config.Defaults()
	c.News.Enabled = true
	h := newHandler(c, nil, logging.Nop())
	for _, path := range []string{"/news", "/news/stock"} {
		w := request(t, h, http.MethodGet, path)
		if w.Code != http.StatusOK || !strings.Contains(w.Body.String(), `data-page="news-`) {
			t.Fatalf("%s = %d %s", path, w.Code, w.Body.String())
		}
		if w.Header().Get("Content-Type") != "text/html; charset=utf-8" || w.Header().Get("X-Frame-Options") != "DENY" {
			t.Fatalf("%s headers = %q %q", path, w.Header().Get("Content-Type"), w.Header().Get("X-Frame-Options"))
		}
	}
	for _, path := range []string{"/assets/news.js", "/assets/news.css"} {
		w := request(t, h, http.MethodGet, path)
		if w.Code != http.StatusOK || w.Header().Get("Cache-Control") != "no-cache" {
			t.Fatalf("%s = %d cache=%q", path, w.Code, w.Header().Get("Cache-Control"))
		}
	}
	home := request(t, h, http.MethodGet, "/")
	if home.Code != http.StatusOK || !strings.Contains(home.Body.String(), `href="/news"`) {
		t.Fatalf("home navigation missing news entry: %d", home.Code)
	}
}

func TestNewsAPIReadsSectorsBoardDetailAndStatus(t *testing.T) {
	dir := t.TempDir()
	seedNewsDB(t, dir)
	c := config.Defaults()
	c.DataDir = dir
	c.RequireCIFS = false
	c.News.Enabled = true
	h := newHandler(c, nil, logging.Nop())

	w := request(t, h, http.MethodGet, "/api/news/sectors?kind=industry")
	if w.Code != http.StatusOK {
		t.Fatalf("sectors status = %d %s", w.Code, w.Body)
	}
	var sectors newsSectorsResponse
	if err := json.Unmarshal(w.Body.Bytes(), &sectors); err != nil || sectors.AsOf != "2026-12-10" || len(sectors.Sectors) != 1 || sectors.Sectors[0].Code != "BK0001" {
		t.Fatalf("sectors = %+v, %v", sectors, err)
	}

	w = request(t, h, http.MethodGet, "/api/news/board?sector=BK0001&kind=industry&sort=positive&query=%E6%B5%A6%E5%8F%91")
	if w.Code != http.StatusOK {
		t.Fatalf("board status = %d %s", w.Code, w.Body)
	}
	var page storage.NewsBoardPage
	if err := json.Unmarshal(w.Body.Bytes(), &page); err != nil || page.Total != 1 || page.Stocks[0].Code != "sh600000" || page.Stocks[0].NetScore != 0.09 {
		t.Fatalf("board = %+v, %v", page, err)
	}

	w = request(t, h, http.MethodGet, "/api/news/stock?code=sh600000&k=3")
	if w.Code != http.StatusOK {
		t.Fatalf("stock status = %d %s", w.Code, w.Body)
	}
	var detail storage.NewsStockDetail
	if err := json.Unmarshal(w.Body.Bytes(), &detail); err != nil || detail.Code != "sh600000" || len(detail.Positive) != 1 || len(detail.Negative) != 1 || detail.Signal.NetScore != 0.09 {
		t.Fatalf("detail = %+v, %v", detail, err)
	}

	w = request(t, h, http.MethodGet, "/api/news/status")
	if w.Code != http.StatusOK {
		t.Fatalf("status status = %d %s", w.Code, w.Body)
	}
	var status storage.NewsStatus
	if err := json.Unmarshal(w.Body.Bytes(), &status); err != nil || status.Stocks != 2 || status.Sectors != 2 || status.Articles != 2 || status.Signals != 2 {
		t.Fatalf("status = %+v, %v", status, err)
	}

	w = request(t, h, http.MethodHead, "/api/news/board?sector=BK0001&kind=industry")
	if w.Code != http.StatusOK || w.Body.Len() != 0 || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("HEAD board = %d %q %q", w.Code, w.Body.String(), w.Header().Get("Cache-Control"))
	}
}

func TestNewsAPIRejectsInvalidQueriesAndUnavailableData(t *testing.T) {
	dir := t.TempDir()
	seedNewsDB(t, dir)
	c := config.Defaults()
	c.DataDir = dir
	c.RequireCIFS = false
	c.News.Enabled = true
	h := newHandler(c, nil, logging.Nop())

	for _, path := range []string{
		"/api/news/sectors?kind=other",
		"/api/news/sectors?extra=1",
		"/api/news/board?sector=000001",
		"/api/news/board?sector=BK0001&sort=random",
		"/api/news/board?sector=BK0001&kind=industry&limit=0",
		"/api/news/board?sector=BK0001&kind=industry&offset=-1",
		"/api/news/board?sector=BK0001&kind=industry&query=1&query=2",
		"/api/news/stock?code=600000",
		"/api/news/stock?code=sh600000&k=4",
		"/api/news/stock?code=sh600000&extra=1",
		"/api/news/status?x=1",
	} {
		if w := request(t, h, http.MethodGet, path); w.Code != http.StatusBadRequest {
			t.Fatalf("%s status = %d %s", path, w.Code, w.Body)
		}
	}
	if w := request(t, h, http.MethodPost, "/api/news/board?sector=BK0001&kind=industry"); w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status = %d", w.Code)
	}
	if w := request(t, h, http.MethodGet, "/api/news/board?sector=BK0002&kind=industry"); w.Code != http.StatusNotFound {
		t.Fatalf("kind mismatch status = %d %s", w.Code, w.Body)
	}
	if w := request(t, h, http.MethodGet, "/api/news/stock?code=sh600519"); w.Code != http.StatusNotFound {
		t.Fatalf("unknown stock status = %d %s", w.Code, w.Body)
	}

	missing := config.Defaults()
	missing.DataDir = t.TempDir()
	missing.News.Enabled = true
	h = newHandler(missing, nil, logging.Nop())
	if w := request(t, h, http.MethodGet, "/api/news/status"); w.Code != http.StatusNotFound {
		t.Fatalf("missing db status = %d %s", w.Code, w.Body)
	}

	disabled := config.Defaults()
	disabled.DataDir = dir
	disabled.News.Enabled = false
	h = newHandler(disabled, nil, logging.Nop())
	if w := request(t, h, http.MethodGet, "/api/news/sectors"); w.Code != http.StatusNotFound {
		t.Fatalf("disabled news status = %d %s", w.Code, w.Body)
	}
}
