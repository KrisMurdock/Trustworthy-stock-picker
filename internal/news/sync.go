package news

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/config"
	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/llm"
	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/logging"
	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/market"
	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/storage"
)

type UniverseSource interface {
	DiscoverAll(context.Context) (market.Universe, error)
}

type IncrementalSource interface {
	FetchSince(context.Context, Stock, string, int, time.Time) ([]Document, error)
}

type SectorCatalog interface {
	List(context.Context) ([]Sector, error)
	Members(context.Context, Sector) ([]string, error)
}

type Syncer struct {
	Config     config.Config
	DB         *storage.NewsDB
	Universe   UniverseSource
	Sectors    SectorCatalog
	Sources    []Source
	Summarizer *Summarizer
	Log        *logging.Logger
	Now        func() time.Time

	universeCloser func()
	sectorCloser   func()
	llmBudget      int64
}

func NewSyncer(c config.Config, db *storage.NewsDB, log *logging.Logger) *Syncer {
	if log == nil {
		log = logging.Nop()
	}
	timeout := config.Duration(c.News.Timeout)
	interval := config.Duration(c.News.RequestInterval)
	universe := market.NewUniverseClient(timeout, interval, c.News.UniverseEndpoint, c.News.UniverseCountEndpoint)
	sectors := NewSectorSource(c.News.BoardEndpoint, timeout, interval)
	source := NewTencentSource(c.News.TencentEndpoint, timeout, interval)
	s := &Syncer{
		Config:         c,
		DB:             db,
		Universe:       universe,
		Sectors:        sectors,
		Sources:        []Source{source},
		Log:            log,
		Now:            time.Now,
		universeCloser: universe.Close,
		sectorCloser:   sectors.Close,
	}
	if c.News.LLMEnabled && c.LLM.Enabled && c.LLM.Configured() {
		client, err := llm.New(llm.Config{
			BaseURL:         c.LLM.BaseURL,
			APIKey:          c.LLM.APIKey,
			Model:           c.LLM.Model,
			Timeout:         config.LLMTimeout(c.LLM),
			MaxOutputTokens: config.MaxOutputTokens,
		}, nil)
		if err != nil {
			log.Warn("News LLM summarizer disabled", "reason", err.Error())
		} else {
			s.Summarizer = NewSummarizer(client, c.LLM.Model, db, c.News.LLMPerStock)
		}
	}
	return s
}

func (s *Syncer) Close() {
	if s == nil {
		return
	}
	if s.universeCloser != nil {
		s.universeCloser()
	}
	if s.sectorCloser != nil {
		s.sectorCloser()
	}
	for _, source := range s.Sources {
		if closer, ok := source.(interface{ Close() }); ok {
			closer.Close()
		}
	}
}

type stockSyncResult struct {
	stock    string
	fetched  int
	signals  int
	llmCalls int
	errors   []SyncError
	fatal    error
}

func (s *Syncer) Run(ctx context.Context, options SyncOptions) (SyncResult, error) {
	result := SyncResult{Version: Version, StartedAt: s.now(), Errors: []SyncError{}}
	if s == nil || s.DB == nil || len(s.Sources) == 0 {
		return result, errors.New("news syncer is not configured")
	}
	if options.Workers <= 0 {
		options.Workers = s.Config.News.Workers
	}
	if options.Workers < 1 || options.Workers > 16 {
		return result, errors.New("news workers must be between 1 and 16")
	}
	now := s.now()
	result.AsOf = now.In(shanghaiLocation()).Format("2006-01-02")
	runID := fmt.Sprintf("news-%s-%d", result.AsOf, now.UnixNano())
	atomic.StoreInt64(&s.llmBudget, int64(s.Config.News.LLMMaxCallsPerRun))

	stocks, err := s.syncUniverse(ctx, now)
	if err != nil {
		return result, err
	}
	sectors, err := s.syncSectorsIfNeeded(ctx, stocks, now, options.RefreshMeta)
	if err != nil {
		s.Log.Warn("News sector metadata refresh failed", "reason", err.Error())
	} else {
		result.Sectors = sectors
	}
	loaded, err := s.DB.LoadStocks(ctx)
	if err != nil {
		return result, err
	}
	stocks = filterStocks(loaded, options.Codes)
	if len(stocks) == 0 {
		return result, errors.New("news stock universe has no requested stocks")
	}
	if options.Limit > 0 && len(stocks) > options.Limit {
		stocks = stocks[:options.Limit]
	}
	result.Stocks = len(stocks)
	s.Log.Info("News synchronization started", "as_of", result.AsOf, "stocks", len(stocks), "workers", options.Workers)

	type job struct{ stock Stock }
	jobs := make(chan job)
	results := make(chan stockSyncResult, options.Workers)
	var wg sync.WaitGroup
	for i := 0; i < options.Workers; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for item := range jobs {
				if ctx.Err() != nil {
					return
				}
				results <- s.syncStock(ctx, item.stock, now, options.Full)
			}
		}()
	}
	go func() {
		defer close(jobs)
		for _, stock := range stocks {
			select {
			case jobs <- job{stock: stock}:
			case <-ctx.Done():
				return
			}
		}
	}()
	go func() {
		wg.Wait()
		close(results)
	}()

	fatal := error(nil)
	for item := range results {
		result.Fetched += item.fetched
		result.Signals += item.signals
		result.LLMCalls += item.llmCalls
		if len(item.errors) > 0 {
			result.Failed++
			for _, syncErr := range item.errors {
				if len(result.Errors) < 100 {
					result.Errors = append(result.Errors, syncErr)
				}
			}
		}
		if item.fatal != nil && fatal == nil {
			fatal = item.fatal
		}
	}
	if fatal != nil {
		return result, fatal
	}
	result.FinishedAt = s.now()
	switch {
	case ctx.Err() != nil:
		result.Status = "partial"
	case result.Failed == result.Stocks:
		result.Status = "failed"
	case result.Failed > 0:
		result.Status = "partial"
	default:
		result.Status = "complete"
	}
	if err := s.DB.SaveRun(ctx, storage.NewsRun{ID: runID, StartedAt: result.StartedAt, FinishedAt: result.FinishedAt, Status: result.Status,
		Stocks: result.Stocks, Articles: result.Fetched, Signals: result.Signals, LLMCalls: result.LLMCalls, ErrorKind: errorKindFor(result)}); err != nil {
		return result, err
	}
	if purged, err := s.DB.Purge(ctx, s.Config.News.RetentionDays, result.FinishedAt); err != nil {
		s.Log.Warn("News retention cleanup failed", "reason", err.Error())
	} else if purged.StockSignals+purged.SyncRuns+purged.LLMCache+purged.OrphanArticles > 0 {
		s.Log.Info("News retention cleanup finished", "stock_signals", purged.StockSignals, "sync_runs", purged.SyncRuns, "llm_cache", purged.LLMCache, "orphan_articles", purged.OrphanArticles)
	}
	s.Log.Info("News synchronization finished", "status", result.Status, "stocks", result.Stocks, "fetched", result.Fetched, "signals", result.Signals, "failed", result.Failed, "llm_calls", result.LLMCalls)
	return result, nil
}

func (s *Syncer) now() time.Time {
	if s != nil && s.Now != nil {
		return s.Now().In(shanghaiLocation())
	}
	return time.Now().In(shanghaiLocation())
}

func shanghaiLocation() *time.Location {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		return time.FixedZone("CST", 8*60*60)
	}
	return loc
}

func (s *Syncer) syncUniverse(ctx context.Context, now time.Time) ([]Stock, error) {
	if s.Universe == nil {
		return nil, errors.New("news universe source is not configured")
	}
	universe, err := s.Universe.DiscoverAll(ctx)
	if err != nil {
		existing, loadErr := s.DB.LoadStocks(ctx)
		if loadErr == nil && len(existing) > 0 {
			s.Log.Warn("News stock universe refresh failed; using saved metadata", "reason", err.Error())
			return toStocks(existing), nil
		}
		return nil, err
	}
	if len(universe.Stocks) == 0 {
		return nil, errors.New("news stock universe is empty")
	}
	updatedAt := now
	if !universe.FetchedAt.IsZero() {
		updatedAt = universe.FetchedAt
	}
	out := make([]Stock, 0, len(universe.Stocks))
	saved := make([]storage.NewsStock, 0, len(universe.Stocks))
	for _, stock := range universe.Stocks {
		exchange := ""
		if len(stock.Code) >= 2 {
			exchange = stock.Code[:2]
		}
		out = append(out, Stock{Code: stock.Code, Name: stock.Name, Exchange: exchange})
		saved = append(saved, storage.NewsStock{Code: stock.Code, Name: stock.Name, Exchange: exchange, Active: true, UpdatedAt: updatedAt})
	}
	if err := s.DB.SaveStockSnapshot(ctx, saved); err != nil {
		return nil, err
	}
	s.Log.Info("News stock universe refreshed", "stocks", len(out), "excluded_st", universe.ExcludedST, "excluded_delisted", universe.ExcludedDelisted)
	return out, nil
}

func toStocks(items []storage.NewsStock) []Stock {
	out := make([]Stock, 0, len(items))
	for _, item := range items {
		out = append(out, Stock{Code: item.Code, Name: item.Name, Exchange: item.Exchange})
	}
	return out
}

func (s *Syncer) syncSectorsIfNeeded(ctx context.Context, stocks []Stock, now time.Time, force bool) (int, error) {
	if s.Sectors == nil {
		return 0, nil
	}
	last, err := s.DB.LastSectorUpdate(ctx)
	if err != nil {
		return 0, err
	}
	refreshAfter := time.Duration(s.Config.News.SectorRefreshHours) * time.Hour
	if !force && !last.IsZero() && now.Sub(last) < refreshAfter {
		return 0, nil
	}
	sectors, err := s.Sectors.List(ctx)
	if err != nil {
		return 0, err
	}
	stockSet := map[string]bool{}
	for _, stock := range stocks {
		stockSet[stock.Code] = true
	}
	savedSectors := make([]storage.NewsSector, 0, len(sectors))
	savedLinks := make([]storage.NewsStockSector, 0)
	replaced := make([]string, 0, len(sectors))
	successful := 0
	for _, sector := range sectors {
		savedSectors = append(savedSectors, storage.NewsSector{Code: sector.Code, Name: sector.Name, Kind: sector.Kind, Source: sector.Source, Active: true, UpdatedAt: now})
		members, err := s.Sectors.Members(ctx, sector)
		if err != nil {
			if ctx.Err() != nil {
				return 0, ctx.Err()
			}
			s.Log.Warn("News sector membership failed", "sector", sector.Code, "reason", err.Error())
			continue
		}
		successful++
		replaced = append(replaced, sector.Code)
		for _, stockCode := range members {
			if !stockSet[stockCode] {
				continue
			}
			savedLinks = append(savedLinks, storage.NewsStockSector{StockCode: stockCode, SectorCode: sector.Code, Primary: hasKind(sector.Kind, "industry"), UpdatedAt: now})
		}
	}
	if successful == 0 {
		return 0, errors.New("news sector membership refresh returned no usable sectors")
	}
	if err := s.DB.SaveSectorSnapshot(ctx, savedSectors, savedLinks, replaced); err != nil {
		return 0, err
	}
	s.Log.Info("News sector metadata refreshed", "sectors", len(savedSectors), "members", len(savedLinks))
	return successful, nil
}

func filterStocks(stocks []storage.NewsStock, codes []string) []Stock {
	if len(codes) == 0 {
		return toStocks(stocks)
	}
	allowed := map[string]bool{}
	for _, code := range codes {
		code = strings.TrimSpace(code)
		if code != "" {
			allowed[code] = true
		}
	}
	out := make([]Stock, 0, len(allowed))
	for _, stock := range stocks {
		if allowed[stock.Code] {
			out = append(out, Stock{Code: stock.Code, Name: stock.Name, Exchange: stock.Exchange})
		}
	}
	return out
}

func (s *Syncer) syncStock(ctx context.Context, stock Stock, now time.Time, full bool) stockSyncResult {
	result := stockSyncResult{stock: stock.Code}
	since := now.AddDate(0, 0, -s.Config.News.HistoryDays)
	articles := []storage.NewsArticle{}
	links := []storage.NewsArticleStock{}
	documents := []Document{}
	for _, source := range s.Sources {
		for _, kind := range []string{KindNews, KindAnnouncement} {
			if ctx.Err() != nil {
				result.fatal = ctx.Err()
				return result
			}
			stateKey := stock.Code + ":" + kind
			cursor, err := s.DB.LoadCrawlState(ctx, source.Name(), stateKey)
			if err != nil {
				result.fatal = err
				return result
			}
			cursorAt := time.Time{}
			if !full {
				cursorAt = parseCrawlCursor(cursor)
			}
			fetchSince := since
			if cursorAt.After(fetchSince) {
				fetchSince = cursorAt
			}
			docs, err := s.fetchDocuments(ctx, source, stock, kind, s.Config.News.MaxArticlesPerStock, fetchSince)
			if err != nil {
				result.errors = append(result.errors, SyncError{Code: stock.Code, Name: stock.Name, Source: source.Name(), Reason: err.Error()})
				continue
			}
			for _, document := range docs {
				if document.PublishedAt.Before(since) {
					continue
				}
				document.Title = NormalizeText(document.Title)
				document.Summary = NormalizeText(document.Summary)
				if document.Title == "" {
					continue
				}
				documents = append(documents, document)
				articles = append(articles, storage.NewsArticle{
					Source: document.Source, SourceID: document.SourceID, Title: document.Title, Summary: document.Summary,
					URL: document.URL, Publisher: document.Publisher, PublishedAt: document.PublishedAt, FetchedAt: now,
					ContentHash: ContentHash(document.Title, document.Summary), Payload: document.Payload,
				})
				links = append(links, storage.NewsArticleStock{Source: document.Source, SourceID: document.SourceID, StockCode: stock.Code, LinkMethod: "source_symbol", LinkConfidence: 1})
			}
			latest := time.Time{}
			for _, document := range docs {
				if document.PublishedAt.After(latest) {
					latest = document.PublishedAt
				}
			}
			if !latest.IsZero() && (!full || latest.After(cursorAt)) {
				_ = s.DB.SaveCrawlState(ctx, source.Name(), stateKey, latest.UTC().Format(time.RFC3339Nano), "ok")
			}
		}
	}
	result.fetched = len(documents)
	ids := map[string]int64{}
	var err error
	if len(articles) > 0 {
		ids, err = s.DB.SaveArticles(ctx, articles, links)
		if err != nil {
			result.fatal = err
			return result
		}
	}
	signals := make([]storage.NewsSignal, 0, len(documents))
	docByID := map[int64]Document{}
	for _, document := range documents {
		articleID := ids[articleKey(document.Source, document.SourceID)]
		if articleID == 0 {
			continue
		}
		docByID[articleID] = document
		signal := RuleSignal(stock, document, now, s.Config.News.ScoreHalfLifeHours)
		signals = append(signals, storage.NewsSignal{ArticleID: articleID, StockCode: stock.Code, Polarity: signal.Polarity,
			EventType: signal.EventType, Materiality: signal.Materiality, Confidence: signal.Confidence, Score: signal.Score,
			Summary: signal.Summary, Evidence: signal.Evidence, Model: signal.Model, PromptVersion: signal.PromptVersion, CreatedAt: now})
	}
	result.signals = len(signals)
	llmStatus := "rules"
	overall := LLMOverall{}
	if len(signals) > 0 {
		if err := s.DB.SaveArticleSignals(ctx, signals); err != nil {
			result.fatal = err
			return result
		}
	}
	if s.Summarizer != nil && s.Summarizer.Available() && len(documents) > 0 {
		candidates := candidatesForLLM(stock, documents, ids, now, s.Config.News.ScoreHalfLifeHours)
		candidates = llmCandidatesAboveScore(candidates, s.Config.News.LLMMinScore)
		if len(candidates) > 0 {
			if !s.takeLLMBudget() {
				llmStatus = "rules_budget"
				candidates = nil
			}
		}
		if len(candidates) > 0 {
			result.llmCalls = 1
			output, llmErr := s.Summarizer.Summarize(ctx, stock, candidates)
			if llmErr != nil {
				s.Log.Warn("News LLM summary failed", "code", stock.Code, "reason", llmErr.Error())
			} else {
				llmStatus = "llm"
				overall = output.Overall
				llmSignals := make([]storage.NewsSignal, 0, len(output.Articles))
				for _, article := range output.Articles {
					document, ok := docByID[article.ArticleID]
					if !ok {
						continue
					}
					evidence := clipRunes(NormalizeText(article.Evidence), 240)
					score := Score(article.Materiality, article.Confidence, SourceWeight(document), RecencyFactor(document.PublishedAt, now, s.Config.News.ScoreHalfLifeHours))
					llmSignals = append(llmSignals, storage.NewsSignal{ArticleID: article.ArticleID, StockCode: stock.Code, Polarity: article.Polarity,
						EventType: article.EventType, Materiality: article.Materiality, Confidence: article.Confidence, Score: score,
						Summary: clipRunes(NormalizeText(article.Summary), 180), Evidence: evidence, Model: "llm", PromptVersion: s.Summarizer.promptVersion, CreatedAt: now})
				}
				if len(llmSignals) > 0 {
					if err := s.DB.SaveArticleSignals(ctx, llmSignals); err != nil {
						result.fatal = err
						return result
					}
				}
			}
		}
	}
	candidateSignals, err := s.DB.LoadCandidateSignals(ctx, stock.Code, since, s.Config.News.MaxArticlesPerStock)
	if err != nil {
		result.fatal = err
		return result
	}
	candidates := make([]Candidate, 0, len(candidateSignals))
	for _, item := range candidateSignals {
		candidates = append(candidates, Candidate{ArticleID: item.ArticleID, ContentHash: item.ContentHash, Title: item.Title, Summary: item.SignalSummary,
			URL: item.URL, Publisher: item.Publisher, PublishedAt: item.PublishedAt,
			Signal: Signal{Polarity: item.Polarity, EventType: item.EventType, Materiality: item.Materiality, Confidence: item.Confidence,
				Score: item.Score, Summary: item.SignalSummary, Evidence: item.Evidence, Model: item.Model, PromptVersion: item.PromptVersion}})
	}
	aggregate := AggregateCandidates(candidates, 3)
	stockSignal := storage.NewsStockSignal{AsOf: now.Format("2006-01-02"), StockCode: stock.Code,
		PositiveScore: aggregate.PositiveScore, NegativeScore: aggregate.NegativeScore, NetScore: aggregate.NetScore,
		PositiveCount: aggregate.PositiveCount, NegativeCount: aggregate.NegativeCount,
		PositiveSummary: aggregate.PositiveSummary, NegativeSummary: aggregate.NegativeSummary, LLMStatus: llmStatus, UpdatedAt: now}
	if aggregate.PreviewPositive != nil {
		stockSignal.PreviewPositiveID = aggregate.PreviewPositive.ArticleID
		stockSignal.PreviewPositiveTitle = clipRunes(aggregate.PreviewPositive.Title, 160)
		stockSignal.PreviewPositiveURL = aggregate.PreviewPositive.URL
		stockSignal.PreviewPositiveAt = aggregate.PreviewPositive.PublishedAt.Format(time.RFC3339)
	}
	if aggregate.PreviewNegative != nil {
		stockSignal.PreviewNegativeID = aggregate.PreviewNegative.ArticleID
		stockSignal.PreviewNegativeTitle = clipRunes(aggregate.PreviewNegative.Title, 160)
		stockSignal.PreviewNegativeURL = aggregate.PreviewNegative.URL
		stockSignal.PreviewNegativeAt = aggregate.PreviewNegative.PublishedAt.Format(time.RFC3339)
	}
	if overall.PositiveSummary != "" {
		stockSignal.PositiveSummary = clipRunes(NormalizeText(overall.PositiveSummary), 220)
	}
	if overall.NegativeSummary != "" {
		stockSignal.NegativeSummary = clipRunes(NormalizeText(overall.NegativeSummary), 220)
	}
	stockSignal.RiskNotes = clipRunes(NormalizeText(overall.RiskNotes), 260)
	if err := s.DB.SaveStockSignal(ctx, stockSignal); err != nil {
		result.fatal = err
		return result
	}
	return result
}

func (s *Syncer) fetchDocuments(ctx context.Context, source Source, stock Stock, kind string, limit int, since time.Time) ([]Document, error) {
	if incremental, ok := source.(IncrementalSource); ok {
		return incremental.FetchSince(ctx, stock, kind, limit, since)
	}
	return source.Fetch(ctx, stock, kind, limit)
}

func parseCrawlCursor(value string) time.Time {
	if value == "" {
		return time.Time{}
	}
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}
	}
	return parsed
}

func candidatesForLLM(stock Stock, documents []Document, ids map[string]int64, now time.Time, halfLife float64) []Candidate {
	out := make([]Candidate, 0, len(documents))
	seen := map[string]bool{}
	for _, document := range documents {
		id := ids[articleKey(document.Source, document.SourceID)]
		if id == 0 {
			continue
		}
		signal := RuleSignal(stock, document, now, halfLife)
		if signal.Polarity != PolarityPositive && signal.Polarity != PolarityNegative {
			continue
		}
		hash := ContentHash(document.Title, document.Summary)
		if seen[hash] {
			continue
		}
		seen[hash] = true
		out = append(out, Candidate{ArticleID: id, ContentHash: hash, Source: document.Source, SourceID: document.SourceID, Title: document.Title,
			Summary: document.Summary, URL: document.URL, Publisher: document.Publisher, PublishedAt: document.PublishedAt, Signal: signal})
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Signal.Score > out[j].Signal.Score })
	return out
}

func llmCandidatesAboveScore(candidates []Candidate, minScore float64) []Candidate {
	if len(candidates) == 0 || candidates[0].Signal.Score < minScore {
		return nil
	}
	return candidates
}

func (s *Syncer) takeLLMBudget() bool {
	if s == nil {
		return false
	}
	for {
		left := atomic.LoadInt64(&s.llmBudget)
		if left <= 0 {
			return false
		}
		if atomic.CompareAndSwapInt64(&s.llmBudget, left, left-1) {
			return true
		}
	}
}

func articleKey(source, id string) string { return source + "\x00" + id }

func errorKindFor(result SyncResult) string {
	if result.Failed == 0 {
		return ""
	}
	if result.Status == "failed" {
		return "all_stocks_failed"
	}
	return "partial_stock_failures"
}
