package storage

import (
	"context"
	"errors"
	"io/fs"
	"testing"
	"time"
)

func newTestNewsDB(t *testing.T) *NewsDB {
	t.Helper()
	dir := t.TempDir()
	db, err := InitNews(dir, false)
	if err != nil {
		t.Fatalf("InitNews: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestNewsDBStoresUniverseSectorsArticlesAndRankings(t *testing.T) {
	db := newTestNewsDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 16, 0, 0, 0, time.FixedZone("CST", 8*60*60))

	stocks := []NewsStock{
		{Code: "sh600000", Name: "浦发银行", Exchange: "sh", Active: true, UpdatedAt: now},
		{Code: "sz000001", Name: "平安银行", Exchange: "sz", Active: true, UpdatedAt: now},
		{Code: "sz000002", Name: "万科A", Exchange: "sz", Active: true, UpdatedAt: now},
	}
	if err := db.SaveStockSnapshot(ctx, stocks); err != nil {
		t.Fatalf("SaveStockSnapshot: %v", err)
	}
	loaded, err := db.LoadStocks(ctx)
	if err != nil || len(loaded) != 3 {
		t.Fatalf("LoadStocks = %+v, %v", loaded, err)
	}

	sectors := []NewsSector{
		{Code: "BK0001", Name: "银行", Kind: "industry", Source: "test", Active: true, UpdatedAt: now},
		{Code: "BK0002", Name: "金融科技", Kind: "concept", Source: "test", Active: true, UpdatedAt: now},
	}
	links := []NewsStockSector{
		{StockCode: "sh600000", SectorCode: "BK0001", Primary: true, UpdatedAt: now},
		{StockCode: "sz000001", SectorCode: "BK0001", UpdatedAt: now},
		{StockCode: "sz000002", SectorCode: "BK0001", UpdatedAt: now},
		{StockCode: "sz000001", SectorCode: "BK0002", UpdatedAt: now},
	}
	if err := db.SaveSectorSnapshot(ctx, sectors, links, []string{"BK0001", "BK0002"}); err != nil {
		t.Fatalf("SaveSectorSnapshot full: %v", err)
	}

	// Only BK0001 is refreshed. BK0002 membership must survive the partial save.
	partial := []NewsStockSector{
		{StockCode: "sh600000", SectorCode: "BK0001", Primary: true, UpdatedAt: now},
		{StockCode: "sz000002", SectorCode: "BK0001", Primary: true, UpdatedAt: now},
	}
	if err := db.SaveSectorSnapshot(ctx, sectors, partial, []string{"BK0001"}); err != nil {
		t.Fatalf("SaveSectorSnapshot partial: %v", err)
	}

	articles := []NewsArticle{
		{Source: "test", SourceID: "a1", Title: "浦发银行中标5亿元订单", Summary: "公司公告中标", URL: "https://example.test/a1", Publisher: "测试", PublishedAt: now.Add(-time.Hour), FetchedAt: now, ContentHash: "h1"},
		{Source: "test", SourceID: "a1dup", Title: "浦发银行中标5亿元订单", Summary: "公司公告中标", URL: "https://example.test/a1", Publisher: "测试", PublishedAt: now.Add(-90 * time.Minute), FetchedAt: now, ContentHash: "h1"},
		{Source: "test", SourceID: "a2", Title: "浦发银行收到监管问询函", Summary: "涉嫌违规", URL: "https://example.test/a2", Publisher: "测试", PublishedAt: now.Add(-2 * time.Hour), FetchedAt: now, ContentHash: "h2"},
		{Source: "test", SourceID: "a3", Title: "万科A业绩预增", Summary: "净利润增长", URL: "https://example.test/a3", Publisher: "测试", PublishedAt: now.Add(-3 * time.Hour), FetchedAt: now, ContentHash: "h3"},
	}
	linkRows := []NewsArticleStock{
		{Source: "test", SourceID: "a1", StockCode: "sh600000", LinkMethod: "test", LinkConfidence: 1},
		{Source: "test", SourceID: "a1dup", StockCode: "sh600000", LinkMethod: "test", LinkConfidence: 1},
		{Source: "test", SourceID: "a2", StockCode: "sh600000", LinkMethod: "test", LinkConfidence: 1},
		{Source: "test", SourceID: "a3", StockCode: "sz000002", LinkMethod: "test", LinkConfidence: 1},
	}
	ids, err := db.SaveArticles(ctx, articles, linkRows)
	if err != nil {
		t.Fatalf("SaveArticles: %v", err)
	}
	idsAgain, err := db.SaveArticles(ctx, articles, linkRows)
	if err != nil || idsAgain[newsArticleKey("test", "a1")] != ids[newsArticleKey("test", "a1")] {
		t.Fatalf("SaveArticles not idempotent: %+v %v", idsAgain, err)
	}

	signals := []NewsSignal{
		{ArticleID: ids[newsArticleKey("test", "a1")], StockCode: "sh600000", Polarity: "positive", EventType: "order", Materiality: 80, Confidence: 0.9, Score: 0.72, Summary: "中标", Evidence: "中标5亿元订单", Model: "rules", CreatedAt: now},
		{ArticleID: ids[newsArticleKey("test", "a1dup")], StockCode: "sh600000", Polarity: "positive", EventType: "order", Materiality: 70, Confidence: 0.8, Score: 0.6, Summary: "中标", Evidence: "中标5亿元订单", Model: "rules", CreatedAt: now},
		{ArticleID: ids[newsArticleKey("test", "a2")], StockCode: "sh600000", Polarity: "negative", EventType: "regulatory", Materiality: 75, Confidence: 0.85, Score: 0.63, Summary: "问询", Evidence: "监管问询函", Model: "rules", CreatedAt: now},
		{ArticleID: ids[newsArticleKey("test", "a3")], StockCode: "sz000002", Polarity: "positive", EventType: "earnings", Materiality: 90, Confidence: 0.92, Score: 0.82, Summary: "预增", Evidence: "业绩预增", Model: "rules", CreatedAt: now},
	}
	if err := db.SaveArticleSignals(ctx, signals); err != nil {
		t.Fatalf("SaveArticleSignals: %v", err)
	}

	asOf := now.Format("2006-01-02")
	for _, stock := range []struct {
		code               string
		pos, neg, net      float64
		posCount, negCount int
	}{
		{"sh600000", 0.72, 0.63, 0.09, 1, 1},
		{"sz000002", 0.82, 0, 0.82, 1, 0},
		{"sz000001", 0, 0, 0, 0, 0},
	} {
		item := NewsStockSignal{AsOf: asOf, StockCode: stock.code, PositiveScore: stock.pos, NegativeScore: stock.neg,
			NetScore: stock.net, PositiveCount: stock.posCount, NegativeCount: stock.negCount,
			PreviewPositiveTitle: "预览利好", PreviewNegativeTitle: "预览利空", LLMStatus: "rules", UpdatedAt: now}
		if err := db.SaveStockSignal(ctx, item); err != nil {
			t.Fatalf("SaveStockSignal: %v", err)
		}
	}

	sectorsOut, err := db.LoadSectorSummaries(ctx, "industry")
	if err != nil || len(sectorsOut) != 1 || sectorsOut[0].Code != "BK0001" || sectorsOut[0].StockCount != 2 {
		t.Fatalf("LoadSectorSummaries = %+v, %v", sectorsOut, err)
	}

	page, err := db.LoadBoardPage(ctx, "BK0001", "industry", "net", "", 0, 10)
	if err != nil {
		t.Fatalf("LoadBoardPage: %v", err)
	}
	if page.AsOf != asOf || page.Total != 2 || len(page.Stocks) != 2 {
		t.Fatalf("board page = %+v", page)
	}
	if page.Stocks[0].Code != "sz000002" || page.Stocks[1].Code != "sh600000" {
		t.Fatalf("unexpected net ordering: %+v", page.Stocks)
	}
	negative, err := db.LoadBoardPage(ctx, "BK0001", "industry", "negative", "", 0, 10)
	if err != nil || negative.Stocks[0].Code != "sh600000" {
		t.Fatalf("negative ordering = %+v, %v", negative.Stocks, err)
	}
	searched, err := db.LoadBoardPage(ctx, "BK0001", "industry", "net", "浦发", 0, 10)
	if err != nil || searched.Total != 1 || searched.Stocks[0].Code != "sh600000" {
		t.Fatalf("search = %+v, %v", searched, err)
	}
	if _, err := db.LoadBoardPage(ctx, "BK0001", "concept", "net", "", 0, 10); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("kind mismatch error = %v", err)
	}

	concept, err := db.LoadBoardPage(ctx, "BK0002", "concept", "net", "", 0, 10)
	if err != nil || concept.Total != 1 || concept.Stocks[0].Code != "sz000001" {
		t.Fatalf("partial membership lost: %+v, %v", concept, err)
	}

	detail, err := db.LoadStockDetail(ctx, "sh600000", 3, 30)
	if err != nil {
		t.Fatalf("LoadStockDetail: %v", err)
	}
	if detail.AsOf != asOf || detail.Name != "浦发银行" || len(detail.Positive) != 1 || len(detail.Negative) != 1 || detail.PositiveTotal != 1 || detail.NegativeTotal != 1 {
		t.Fatalf("detail = %+v", detail)
	}

	status, err := db.LoadStatus(ctx)
	if err != nil || status.Stocks != 3 || status.Sectors != 2 || status.Articles != 4 || status.Signals != 4 || status.AsOf != asOf {
		t.Fatalf("status = %+v, %v", status, err)
	}
}

func TestNewsDBReadOnlyRejectsWrites(t *testing.T) {
	dir := t.TempDir()
	writer, err := InitNews(dir, false)
	if err != nil {
		t.Fatalf("InitNews: %v", err)
	}
	if err := writer.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	view, err := OpenNewsView(dir, false)
	if err != nil {
		t.Fatalf("OpenNewsView: %v", err)
	}
	defer view.Close()
	if err := view.SaveStockSnapshot(context.Background(), []NewsStock{{Code: "sh600000", Name: "浦发银行", Active: true}}); err == nil {
		t.Fatal("read-only news database accepted a write")
	}
}

func TestNewsDBLoadStockDetailWithoutCurrentSignal(t *testing.T) {
	db := newTestNewsDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 16, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	asOf := now.Format("2006-01-02")
	if err := db.SaveStockSnapshot(ctx, []NewsStock{
		{Code: "sh600000", Name: "有信号股票", Exchange: "sh", Active: true, UpdatedAt: now},
		{Code: "sz000003", Name: "无当日信号股票", Exchange: "sz", Active: true, UpdatedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveSectorSnapshot(ctx, []NewsSector{{Code: "BK0001", Name: "银行", Kind: "industry", Active: true, UpdatedAt: now}}, []NewsStockSector{
		{StockCode: "sh600000", SectorCode: "BK0001", Primary: true, UpdatedAt: now},
		{StockCode: "sz000003", SectorCode: "BK0001", UpdatedAt: now},
	}, []string{"BK0001"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveStockSignal(ctx, NewsStockSignal{AsOf: asOf, StockCode: "sh600000", PositiveScore: 0.5, PositiveCount: 1, LLMStatus: "rules", UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	articles := []NewsArticle{
		{Source: "test", SourceID: "recent", Title: "无当日信号股票的近期公告", PublishedAt: now.Add(-time.Hour), FetchedAt: now, ContentHash: "recent"},
		{Source: "test", SourceID: "expired", Title: "超过窗口的历史公告", PublishedAt: now.AddDate(0, 0, -100), FetchedAt: now, ContentHash: "expired"},
	}
	ids, err := db.SaveArticles(ctx, articles, []NewsArticleStock{
		{Source: "test", SourceID: "recent", StockCode: "sz000003", LinkMethod: "test", LinkConfidence: 1},
		{Source: "test", SourceID: "expired", StockCode: "sz000003", LinkMethod: "test", LinkConfidence: 1},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.SaveArticleSignals(ctx, []NewsSignal{
		{ArticleID: ids[newsArticleKey("test", "recent")], StockCode: "sz000003", Polarity: "positive", Materiality: 70, Confidence: 0.8, Score: 0.5, Model: "rules", CreatedAt: now},
		{ArticleID: ids[newsArticleKey("test", "expired")], StockCode: "sz000003", Polarity: "positive", Materiality: 70, Confidence: 0.8, Score: 0.5, Model: "rules", CreatedAt: now},
	}); err != nil {
		t.Fatal(err)
	}
	detail, err := db.LoadStockDetail(ctx, "sz000003", 5, 30)
	if err != nil {
		t.Fatalf("LoadStockDetail: %v", err)
	}
	if detail.AsOf != asOf || detail.Signal.StockCode != "sz000003" || detail.Signal.AsOf != asOf || detail.Signal.PositiveCount != 0 {
		t.Fatalf("unexpected empty snapshot: %+v", detail)
	}
	if len(detail.Positive) != 1 || detail.PositiveTotal != 1 || detail.Positive[0].Title != "无当日信号股票的近期公告" {
		t.Fatalf("detail articles did not honor history window: %+v", detail.Positive)
	}
}

func TestNewsDBSectorSummariesPutActiveSectorsFirst(t *testing.T) {
	db := newTestNewsDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 16, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	asOf := now.Format("2006-01-02")
	if err := db.SaveStockSnapshot(ctx, []NewsStock{{Code: "sh600000", Name: "浦发银行", Exchange: "sh", Active: true, UpdatedAt: now}}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveSectorSnapshot(ctx, []NewsSector{
		{Code: "BK0001", Name: "活跃板块", Kind: "industry", Active: true, UpdatedAt: now},
		{Code: "BK0002", Name: "空板块", Kind: "industry", Active: true, UpdatedAt: now},
	}, []NewsStockSector{
		{StockCode: "sh600000", SectorCode: "BK0001", Primary: true, UpdatedAt: now},
		{StockCode: "sh600000", SectorCode: "BK0002", UpdatedAt: now},
	}, []string{"BK0001", "BK0002"}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveStockSignal(ctx, NewsStockSignal{AsOf: asOf, StockCode: "sh600000", PositiveScore: 0.8, NetScore: 0.8, PositiveCount: 1, LLMStatus: "rules", UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	sectors, err := db.LoadSectorSummaries(ctx, "industry")
	if err != nil || len(sectors) != 2 || sectors[0].Code != "BK0001" || sectors[1].Code != "BK0002" {
		t.Fatalf("sector order = %+v, %v", sectors, err)
	}
}

func TestNewsDBPurgeRemovesExpiredData(t *testing.T) {
	db := newTestNewsDB(t)
	ctx := context.Background()
	now := time.Date(2026, 12, 10, 16, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	old := now.AddDate(0, 0, -365)
	if err := db.SaveStockSnapshot(ctx, []NewsStock{{Code: "sh600000", Name: "浦发银行", Exchange: "sh", Active: true, UpdatedAt: now}}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveStockSignal(ctx, NewsStockSignal{AsOf: old.Format("2006-01-02"), StockCode: "sh600000", LLMStatus: "rules", UpdatedAt: old}); err != nil {
		t.Fatal(err)
	}
	if err := db.SaveRun(ctx, NewsRun{ID: "old-run", StartedAt: old, FinishedAt: old.Add(time.Minute), Status: "complete"}); err != nil {
		t.Fatal(err)
	}
	if _, err := db.db.ExecContext(ctx, `INSERT INTO llm_cache(cache_key, model, prompt_version, output, created_at) VALUES(?, ?, ?, ?, ?)`, "old-cache", "test", "v1", "{}", newsTime(old)); err != nil {
		t.Fatal(err)
	}
	if _, err := db.SaveArticles(ctx, []NewsArticle{{Source: "test", SourceID: "orphan", Title: "孤立文章", PublishedAt: old, FetchedAt: old, ContentHash: "orphan"}}, nil); err != nil {
		t.Fatal(err)
	}
	purged, err := db.Purge(ctx, 30, now)
	if err != nil {
		t.Fatalf("Purge: %v", err)
	}
	if purged.StockSignals != 1 || purged.SyncRuns != 1 || purged.LLMCache != 1 || purged.OrphanArticles != 1 {
		t.Fatalf("unexpected purge result: %+v", purged)
	}
}
