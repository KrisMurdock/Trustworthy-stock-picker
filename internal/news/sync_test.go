package news

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/config"
	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/llm"
	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/logging"
	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/market"
	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/storage"
)

type testUniverse struct {
	stocks  []config.Stock
	fetched time.Time
	err     error
}

func (u testUniverse) DiscoverAll(context.Context) (market.Universe, error) {
	if u.err != nil {
		return market.Universe{}, u.err
	}
	return market.Universe{Version: 1, FetchedAt: u.fetched, Stocks: u.stocks}, nil
}

type testSectors struct {
	sectors   []Sector
	members   map[string][]string
	listErr   error
	memberErr error
}

func (s testSectors) List(context.Context) ([]Sector, error) {
	return s.sectors, s.listErr
}

func (s testSectors) Members(_ context.Context, sector Sector) ([]string, error) {
	if s.memberErr != nil {
		return nil, s.memberErr
	}
	return s.members[sector.Code], nil
}

type testSource struct {
	name      string
	mu        sync.Mutex
	documents map[string][]testSourceDocument
	errByCode map[string]error
	since     map[string]time.Time
}

type testSourceDocument struct {
	stockCode string
	document  Document
}

func (s *testSource) Name() string { return s.name }

func (s *testSource) Fetch(ctx context.Context, stock Stock, kind string, limit int) ([]Document, error) {
	return s.fetch(ctx, stock, kind, limit, time.Time{})
}

func (s *testSource) FetchSince(ctx context.Context, stock Stock, kind string, limit int, since time.Time) ([]Document, error) {
	return s.fetch(ctx, stock, kind, limit, since)
}

func (s *testSource) fetch(ctx context.Context, stock Stock, kind string, limit int, since time.Time) ([]Document, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.since == nil {
		s.since = map[string]time.Time{}
	}
	s.since[kind] = since
	if err := s.errByCode[stock.Code]; err != nil {
		return nil, err
	}
	out := []Document{}
	for _, item := range s.documents[kind] {
		if item.stockCode != "" && item.stockCode != stock.Code {
			continue
		}
		document := item.document
		if !since.IsZero() && document.PublishedAt.Before(since) {
			continue
		}
		out = append(out, document)
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	return out, nil
}

func (s *testSource) sinceFor(kind string) time.Time {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.since[kind]
}

func newSyncTest(t *testing.T, stocks []config.Stock, source *testSource) (*Syncer, *storage.NewsDB, time.Time) {
	t.Helper()
	dir := t.TempDir()
	db, err := storage.InitNews(dir, false)
	if err != nil {
		t.Fatalf("InitNews: %v", err)
	}
	t.Cleanup(func() { _ = db.Close() })
	c := config.Defaults()
	c.DataDir = dir
	c.RequireCIFS = false
	c.News.Workers = 1
	c.News.HistoryDays = 30
	c.News.RetentionDays = 180
	c.News.LLMEnabled = false
	c.News.LLMMaxCallsPerRun = 0
	c.News.LLMMinScore = 0
	now := time.Date(2026, 12, 10, 16, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	syncer := &Syncer{
		Config:   c,
		DB:       db,
		Universe: testUniverse{stocks: stocks, fetched: now},
		Sources:  []Source{source},
		Log:      logging.Nop(),
		Now:      func() time.Time { return now },
	}
	return syncer, db, now
}

func positiveDocument(stock Stock, published time.Time) Document {
	return Document{
		Source: "test", SourceID: stock.Code + "-positive", Kind: KindNews,
		Title: stock.Name + "中标5亿元订单，业绩预增", Summary: "公司公告中标并预计净利润增长",
		URL: "https://example.test/positive", Publisher: "测试来源", PublishedAt: published,
	}
}

func TestSyncerRunSavesRankingAndSectors(t *testing.T) {
	stocks := []config.Stock{{Code: "sh600000", Name: "浦发银行"}, {Code: "sz000001", Name: "平安银行"}}
	source := &testSource{name: "test", documents: map[string][]testSourceDocument{}, errByCode: map[string]error{}}
	now := time.Date(2026, 12, 10, 16, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	syncer, db, _ := newSyncTest(t, stocks, source)
	syncer.Sectors = testSectors{
		sectors: []Sector{{Code: "BK0001", Name: "银行", Kind: "industry", Source: "test"}},
		members: map[string][]string{"BK0001": {"sh600000", "sz000001"}},
	}
	source.documents[KindNews] = []testSourceDocument{{stockCode: "sh600000", document: positiveDocument(Stock{Code: "sh600000", Name: "浦发银行"}, now.Add(-time.Hour))}}

	result, err := syncer.Run(context.Background(), SyncOptions{Codes: []string{"sh600000", "sz000001"}, Workers: 1, RefreshMeta: true})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	if result.Status != "complete" || result.Stocks != 2 || result.Sectors != 1 || result.Fetched != 1 || result.Signals != 1 || result.Failed != 0 {
		t.Fatalf("result = %+v", result)
	}
	sectors, err := db.LoadSectorSummaries(context.Background(), "industry")
	if err != nil || len(sectors) != 1 || sectors[0].StockCount != 2 || sectors[0].PositiveCount != 1 {
		t.Fatalf("sectors = %+v, %v", sectors, err)
	}
	detail, err := db.LoadStockDetail(context.Background(), "sh600000", 5, 30)
	if err != nil || len(detail.Positive) != 1 || detail.Signal.PositiveCount != 1 {
		t.Fatalf("detail = %+v, %v", detail, err)
	}
}

func TestSyncerUsesIncrementalCursorAndRefreshesSignalWithoutNewArticles(t *testing.T) {
	stock := config.Stock{Code: "sh600000", Name: "浦发银行"}
	source := &testSource{name: "test", documents: map[string][]testSourceDocument{}, errByCode: map[string]error{}}
	syncer, db, now := newSyncTest(t, []config.Stock{stock}, source)
	document := positiveDocument(Stock{Code: stock.Code, Name: stock.Name}, now.Add(-time.Hour))
	source.documents[KindNews] = []testSourceDocument{{stockCode: stock.Code, document: document}}
	options := SyncOptions{Codes: []string{stock.Code}, Workers: 1}

	if _, err := syncer.Run(context.Background(), options); err != nil {
		t.Fatalf("first Run: %v", err)
	}
	windowStart := now.AddDate(0, 0, -syncer.Config.News.HistoryDays)
	if got := source.sinceFor(KindNews); !got.Equal(windowStart) {
		t.Fatalf("first since = %s, want %s", got, windowStart)
	}

	source.documents[KindNews] = nil
	if _, err := syncer.Run(context.Background(), options); err != nil {
		t.Fatalf("second Run: %v", err)
	}
	if got := source.sinceFor(KindNews); !got.Equal(document.PublishedAt) {
		t.Fatalf("incremental since = %s, want cursor %s", got, document.PublishedAt)
	}
	detail, err := db.LoadStockDetail(context.Background(), stock.Code, 5, 30)
	if err != nil || len(detail.Positive) != 1 || detail.Signal.PositiveCount != 1 {
		t.Fatalf("aggregate not refreshed without new articles: %+v, %v", detail, err)
	}

	source.documents[KindNews] = []testSourceDocument{{stockCode: stock.Code, document: document}}
	options.Full = true
	if _, err := syncer.Run(context.Background(), options); err != nil {
		t.Fatalf("full Run: %v", err)
	}
	if got := source.sinceFor(KindNews); !got.Equal(windowStart) {
		t.Fatalf("full since = %s, want window start %s", got, windowStart)
	}
}

func TestSyncerMarksPartialAndFailedRuns(t *testing.T) {
	stocks := []config.Stock{{Code: "sh600000", Name: "浦发银行"}, {Code: "sz000001", Name: "平安银行"}}
	source := &testSource{name: "test", documents: map[string][]testSourceDocument{}, errByCode: map[string]error{"sz000001": errors.New("upstream timeout")}}
	syncer, _, now := newSyncTest(t, stocks, source)
	source.documents[KindNews] = []testSourceDocument{{stockCode: "sh600000", document: positiveDocument(Stock{Code: "sh600000", Name: "浦发银行"}, now.Add(-time.Hour))}}

	result, err := syncer.Run(context.Background(), SyncOptions{Codes: []string{"sh600000", "sz000001"}, Workers: 1})
	if err != nil {
		t.Fatalf("partial Run: %v", err)
	}
	if result.Status != "partial" || result.Failed != 1 || len(result.Errors) != 2 {
		t.Fatalf("partial result = %+v", result)
	}

	source.errByCode["sh600000"] = errors.New("upstream timeout")
	result, err = syncer.Run(context.Background(), SyncOptions{Codes: []string{"sh600000"}, Workers: 1})
	if err != nil {
		t.Fatalf("failed Run: %v", err)
	}
	if result.Status != "failed" || result.Failed != 1 || result.Fetched != 0 {
		t.Fatalf("failed result = %+v", result)
	}
}

func TestSyncerFallsBackToRulesWhenLLMBudgetIsExhausted(t *testing.T) {
	stock := config.Stock{Code: "sh600000", Name: "浦发银行"}
	source := &testSource{name: "test", documents: map[string][]testSourceDocument{}, errByCode: map[string]error{}}
	syncer, db, now := newSyncTest(t, []config.Stock{stock}, source)
	source.documents[KindNews] = []testSourceDocument{{stockCode: stock.Code, document: positiveDocument(Stock{Code: stock.Code, Name: stock.Name}, now.Add(-time.Hour))}}

	llmCalls := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		llmCalls++
		http.Error(w, "unexpected LLM call", http.StatusInternalServerError)
	}))
	defer server.Close()
	client, err := llm.New(llm.Config{BaseURL: server.URL, APIKey: "test-key", Model: "test-model"}, nil)
	if err != nil {
		t.Fatalf("llm.New: %v", err)
	}
	syncer.Summarizer = NewSummarizer(client, "test-model", db, 12)
	syncer.Config.News.LLMMaxCallsPerRun = 0

	if _, err := syncer.Run(context.Background(), SyncOptions{Codes: []string{stock.Code}, Workers: 1}); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if llmCalls != 0 {
		t.Fatalf("LLM calls = %d, want 0 after exhausted budget", llmCalls)
	}
	detail, err := db.LoadStockDetail(context.Background(), stock.Code, 5, 30)
	if err != nil || detail.Signal.LLMStatus != "rules_budget" {
		t.Fatalf("llm status = %q, err = %v", detail.Signal.LLMStatus, err)
	}
}

func TestSyncerStopsOnCanceledContext(t *testing.T) {
	stock := config.Stock{Code: "sh600000", Name: "浦发银行"}
	source := &testSource{name: "test", documents: map[string][]testSourceDocument{}, errByCode: map[string]error{}}
	syncer, _, _ := newSyncTest(t, []config.Stock{stock}, source)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := syncer.Run(ctx, SyncOptions{Codes: []string{stock.Code}, Workers: 1}); !errors.Is(err, context.Canceled) {
		t.Fatalf("Run error = %v, want context.Canceled", err)
	}
}
