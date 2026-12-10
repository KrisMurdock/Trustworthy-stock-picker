package storage

import (
	"context"
	"database/sql"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	_ "modernc.org/sqlite"
)

const (
	newsDBName        = "news.db"
	newsSchemaVersion = 1
	newsLockName      = ".news.lock"
)

// NewsDB stores the independent stock-news corpus. It deliberately owns its
// own write lock and schema so crawler or LLM failures cannot block the market
// synchronization database.
type NewsDB struct {
	db          *sql.DB
	root        string
	writable    bool
	requireCIFS bool
	lock        *os.File
}

type NewsStock struct {
	Code      string
	Name      string
	Exchange  string
	Active    bool
	UpdatedAt time.Time
}

type NewsSector struct {
	Code      string
	Name      string
	Kind      string
	Source    string
	Active    bool
	UpdatedAt time.Time
}

type NewsStockSector struct {
	StockCode  string
	SectorCode string
	Primary    bool
	UpdatedAt  time.Time
}

type NewsArticle struct {
	ID          int64
	Source      string
	SourceID    string
	Title       string
	Summary     string
	URL         string
	Publisher   string
	PublishedAt time.Time
	FetchedAt   time.Time
	ContentHash string
	Payload     string
}

type NewsArticleStock struct {
	Source         string
	SourceID       string
	StockCode      string
	LinkMethod     string
	LinkConfidence float64
}

type NewsSignal struct {
	ArticleID     int64
	StockCode     string
	Polarity      string
	EventType     string
	Materiality   int
	Confidence    float64
	Score         float64
	Summary       string
	Evidence      string
	Model         string
	PromptVersion string
	CreatedAt     time.Time
}

type NewsStockSignal struct {
	AsOf                 string    `json:"as_of"`
	StockCode            string    `json:"stock_code"`
	PositiveScore        float64   `json:"positive_score"`
	NegativeScore        float64   `json:"negative_score"`
	NetScore             float64   `json:"net_score"`
	PositiveCount        int       `json:"positive_count"`
	NegativeCount        int       `json:"negative_count"`
	PreviewPositiveID    int64     `json:"preview_positive_id,omitempty"`
	PreviewNegativeID    int64     `json:"preview_negative_id,omitempty"`
	PreviewPositiveTitle string    `json:"preview_positive_title,omitempty"`
	PreviewNegativeTitle string    `json:"preview_negative_title,omitempty"`
	PreviewPositiveURL   string    `json:"preview_positive_url,omitempty"`
	PreviewNegativeURL   string    `json:"preview_negative_url,omitempty"`
	PreviewPositiveAt    string    `json:"preview_positive_at,omitempty"`
	PreviewNegativeAt    string    `json:"preview_negative_at,omitempty"`
	PositiveSummary      string    `json:"positive_summary,omitempty"`
	NegativeSummary      string    `json:"negative_summary,omitempty"`
	RiskNotes            string    `json:"risk_notes,omitempty"`
	LLMStatus            string    `json:"llm_status"`
	UpdatedAt            time.Time `json:"updated_at"`
}

type NewsArticleSignal struct {
	ArticleID     int64     `json:"article_id"`
	ContentHash   string    `json:"content_hash,omitempty"`
	Title         string    `json:"title"`
	Summary       string    `json:"summary,omitempty"`
	URL           string    `json:"url,omitempty"`
	Publisher     string    `json:"publisher,omitempty"`
	PublishedAt   time.Time `json:"published_at"`
	Polarity      string    `json:"polarity"`
	EventType     string    `json:"event_type,omitempty"`
	Materiality   int       `json:"materiality"`
	Confidence    float64   `json:"confidence"`
	Score         float64   `json:"score"`
	SignalSummary string    `json:"signal_summary,omitempty"`
	Evidence      string    `json:"evidence,omitempty"`
	Model         string    `json:"model"`
	PromptVersion string    `json:"prompt_version,omitempty"`
}

type NewsStockCard struct {
	Code                 string  `json:"code"`
	Name                 string  `json:"name"`
	Exchange             string  `json:"exchange,omitempty"`
	PositiveScore        float64 `json:"positive_score"`
	NegativeScore        float64 `json:"negative_score"`
	NetScore             float64 `json:"net_score"`
	PositiveCount        int     `json:"positive_count"`
	NegativeCount        int     `json:"negative_count"`
	PreviewPositiveTitle string  `json:"preview_positive_title,omitempty"`
	PreviewPositiveURL   string  `json:"preview_positive_url,omitempty"`
	PreviewPositiveAt    string  `json:"preview_positive_at,omitempty"`
	PreviewNegativeTitle string  `json:"preview_negative_title,omitempty"`
	PreviewNegativeURL   string  `json:"preview_negative_url,omitempty"`
	PreviewNegativeAt    string  `json:"preview_negative_at,omitempty"`
	LLMStatus            string  `json:"llm_status"`
}

type NewsSectorSummary struct {
	Code          string `json:"code"`
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	StockCount    int    `json:"stock_count"`
	PositiveCount int    `json:"positive_count"`
	NegativeCount int    `json:"negative_count"`
}

type NewsBoardPage struct {
	AsOf   string            `json:"as_of"`
	Sector NewsSectorSummary `json:"sector"`
	Total  int               `json:"total"`
	Offset int               `json:"offset"`
	Limit  int               `json:"limit"`
	Stocks []NewsStockCard   `json:"stocks"`
}

type NewsStockDetail struct {
	AsOf          string              `json:"as_of"`
	Code          string              `json:"code"`
	Name          string              `json:"name"`
	Exchange      string              `json:"exchange,omitempty"`
	Sectors       []NewsSectorSummary `json:"sectors"`
	Signal        NewsStockSignal     `json:"signal"`
	Positive      []NewsArticleSignal `json:"positive"`
	Negative      []NewsArticleSignal `json:"negative"`
	PositiveTotal int                 `json:"positive_total"`
	NegativeTotal int                 `json:"negative_total"`
}

type NewsStatus struct {
	AsOf         string    `json:"as_of"`
	Stocks       int       `json:"stocks"`
	Sectors      int       `json:"sectors"`
	Articles     int       `json:"articles"`
	Signals      int       `json:"signals"`
	LastRun      NewsRun   `json:"last_run"`
	LastSyncedAt time.Time `json:"last_synced_at"`
}

type NewsRun struct {
	ID         string    `json:"id"`
	StartedAt  time.Time `json:"started_at"`
	FinishedAt time.Time `json:"finished_at"`
	Status     string    `json:"status"`
	Stocks     int       `json:"stocks"`
	Articles   int       `json:"articles"`
	Signals    int       `json:"signals"`
	LLMCalls   int       `json:"llm_calls"`
	ErrorKind  string    `json:"error_kind,omitempty"`
}

type NewsPurgeResult struct {
	StockSignals   int64 `json:"stock_signals"`
	SyncRuns       int64 `json:"sync_runs"`
	LLMCache       int64 `json:"llm_cache"`
	OrphanArticles int64 `json:"orphan_articles"`
}

func OpenNews(root string, requireCIFS bool) (*NewsDB, error) {
	return openNews(root, requireCIFS, true, false)
}

func OpenNewsView(root string, requireCIFS bool) (*NewsDB, error) {
	return openNews(root, requireCIFS, false, false)
}

func InitNews(root string, requireCIFS bool) (*NewsDB, error) {
	return openNews(root, requireCIFS, true, true)
}

func openNews(root string, requireCIFS bool, writable, create bool) (*NewsDB, error) {
	root, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	check := &Store{root: root, requireCIFS: requireCIFS}
	if err := check.Check(); err != nil {
		return nil, err
	}
	path := filepath.Join(root, newsDBName)
	if err := validateNewsPath(path); err != nil {
		return nil, err
	}
	if _, err := os.Stat(path); err != nil {
		if !errors.Is(err, fs.ErrNotExist) {
			return nil, errors.New("cannot inspect news database")
		}
		if !create {
			return nil, fs.ErrNotExist
		}
	}
	var lock *os.File
	if writable {
		lock, err = os.OpenFile(filepath.Join(root, newsLockName), os.O_CREATE|os.O_RDWR, 0600)
		if err != nil {
			return nil, errors.New("cannot create news lock")
		}
		if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
			_ = lock.Close()
			return nil, errors.New("another news synchronization owns the data directory")
		}
	}
	mode := "ro"
	if writable {
		mode = "rw"
		if create {
			mode = "rwc"
		}
	}
	db, err := sql.Open("sqlite", "file:"+filepath.ToSlash(path)+"?mode="+mode)
	if err != nil {
		if lock != nil {
			_ = syscall.Flock(int(lock.Fd()), syscall.LOCK_UN)
			_ = lock.Close()
		}
		return nil, errors.New("cannot open news database")
	}
	db.SetMaxOpenConns(1)
	db.SetMaxIdleConns(1)
	n := &NewsDB{db: db, root: root, writable: writable, requireCIFS: requireCIFS, lock: lock}
	if err := n.configure(create); err != nil {
		_ = n.Close()
		return nil, err
	}
	return n, nil
}

func validateNewsPath(path string) error {
	info, err := os.Lstat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return errors.New("cannot inspect news database")
	}
	if info.Mode()&os.ModeSymlink != 0 || !info.Mode().IsRegular() {
		return errors.New("news database must be a regular file")
	}
	return nil
}

func (n *NewsDB) configure(create bool) error {
	if n.writable {
		for _, statement := range []string{
			"PRAGMA journal_mode=DELETE",
			"PRAGMA synchronous=FULL",
			"PRAGMA foreign_keys=ON",
			"PRAGMA busy_timeout=5000",
		} {
			if _, err := n.db.Exec(statement); err != nil {
				return errors.New("cannot configure news database")
			}
		}
		if err := n.initSchema(create); err != nil {
			return err
		}
	} else {
		for _, statement := range []string{
			"PRAGMA query_only=ON",
			"PRAGMA foreign_keys=ON",
			"PRAGMA busy_timeout=5000",
		} {
			if _, err := n.db.Exec(statement); err != nil {
				return errors.New("cannot configure news database view")
			}
		}
	}
	var version int
	if err := n.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil || version != newsSchemaVersion {
		return errors.New("unsupported news database version")
	}
	return nil
}

func (n *NewsDB) initSchema(create bool) error {
	var version int
	if err := n.db.QueryRow("PRAGMA user_version").Scan(&version); err != nil {
		return err
	}
	if version != 0 && version != newsSchemaVersion {
		return errors.New("unsupported news database version")
	}
	if version == 0 && !create {
		return errors.New("news database is not initialized; run stock-watcher init-news")
	}
	tx, err := n.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	_, err = tx.Exec(`
		CREATE TABLE IF NOT EXISTS stock (
			code TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			exchange TEXT NOT NULL DEFAULT '',
			active INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
			updated_at TEXT NOT NULL
		);
		CREATE TABLE IF NOT EXISTS sector (
			code TEXT PRIMARY KEY,
			name TEXT NOT NULL,
			kind TEXT NOT NULL DEFAULT '',
			source TEXT NOT NULL DEFAULT '',
			active INTEGER NOT NULL DEFAULT 1 CHECK (active IN (0, 1)),
			updated_at TEXT NOT NULL
		);
		CREATE TABLE IF NOT EXISTS stock_sector (
			stock_code TEXT NOT NULL REFERENCES stock(code),
			sector_code TEXT NOT NULL REFERENCES sector(code),
			primary_flag INTEGER NOT NULL DEFAULT 0 CHECK (primary_flag IN (0, 1)),
			updated_at TEXT NOT NULL,
			PRIMARY KEY (stock_code, sector_code)
		);
		CREATE INDEX IF NOT EXISTS stock_sector_sector ON stock_sector(sector_code, stock_code);
		CREATE TABLE IF NOT EXISTS article (
			id INTEGER PRIMARY KEY AUTOINCREMENT,
			source TEXT NOT NULL,
			source_id TEXT NOT NULL,
			title TEXT NOT NULL,
			summary TEXT NOT NULL DEFAULT '',
			url TEXT NOT NULL DEFAULT '',
			publisher TEXT NOT NULL DEFAULT '',
			published_at TEXT NOT NULL,
			fetched_at TEXT NOT NULL,
			content_hash TEXT NOT NULL,
			payload TEXT NOT NULL DEFAULT '',
			UNIQUE(source, source_id)
		);
		CREATE INDEX IF NOT EXISTS article_published ON article(published_at);
		CREATE INDEX IF NOT EXISTS article_hash ON article(content_hash);
		CREATE TABLE IF NOT EXISTS article_stock (
			article_id INTEGER NOT NULL REFERENCES article(id) ON DELETE CASCADE,
			stock_code TEXT NOT NULL REFERENCES stock(code),
			link_method TEXT NOT NULL DEFAULT '',
			link_confidence REAL NOT NULL DEFAULT 0 CHECK (link_confidence >= 0 AND link_confidence <= 1),
			PRIMARY KEY (article_id, stock_code)
		);
		CREATE INDEX IF NOT EXISTS article_stock_stock ON article_stock(stock_code, article_id);
		CREATE TABLE IF NOT EXISTS article_signal (
			article_id INTEGER NOT NULL REFERENCES article(id) ON DELETE CASCADE,
			stock_code TEXT NOT NULL REFERENCES stock(code),
			polarity TEXT NOT NULL CHECK (polarity IN ('positive', 'negative', 'neutral', 'uncertain')),
			event_type TEXT NOT NULL DEFAULT '',
			materiality INTEGER NOT NULL CHECK (materiality BETWEEN 0 AND 100),
			confidence REAL NOT NULL CHECK (confidence >= 0 AND confidence <= 1),
			score REAL NOT NULL CHECK (score >= 0),
			summary TEXT NOT NULL DEFAULT '',
			evidence TEXT NOT NULL DEFAULT '',
			model TEXT NOT NULL DEFAULT 'rules',
			prompt_version TEXT NOT NULL DEFAULT '',
			created_at TEXT NOT NULL,
			PRIMARY KEY (article_id, stock_code)
		);
		CREATE INDEX IF NOT EXISTS article_signal_stock ON article_signal(stock_code, polarity, score DESC);
		CREATE TABLE IF NOT EXISTS stock_signal (
			as_of TEXT NOT NULL,
			stock_code TEXT NOT NULL REFERENCES stock(code),
			positive_score REAL NOT NULL DEFAULT 0 CHECK (positive_score >= 0),
			negative_score REAL NOT NULL DEFAULT 0 CHECK (negative_score >= 0),
			net_score REAL NOT NULL DEFAULT 0,
			positive_count INTEGER NOT NULL DEFAULT 0 CHECK (positive_count >= 0),
			negative_count INTEGER NOT NULL DEFAULT 0 CHECK (negative_count >= 0),
			preview_positive_id INTEGER NOT NULL DEFAULT 0,
			preview_negative_id INTEGER NOT NULL DEFAULT 0,
			preview_positive_title TEXT NOT NULL DEFAULT '',
			preview_negative_title TEXT NOT NULL DEFAULT '',
			preview_positive_url TEXT NOT NULL DEFAULT '',
			preview_negative_url TEXT NOT NULL DEFAULT '',
			preview_positive_at TEXT NOT NULL DEFAULT '',
			preview_negative_at TEXT NOT NULL DEFAULT '',
			positive_summary TEXT NOT NULL DEFAULT '',
			negative_summary TEXT NOT NULL DEFAULT '',
			risk_notes TEXT NOT NULL DEFAULT '',
			llm_status TEXT NOT NULL DEFAULT 'rules',
			updated_at TEXT NOT NULL,
			PRIMARY KEY (as_of, stock_code)
		);
		CREATE INDEX IF NOT EXISTS stock_signal_asof ON stock_signal(as_of, net_score DESC);
		CREATE TABLE IF NOT EXISTS crawl_state (
			source TEXT NOT NULL,
			scope TEXT NOT NULL,
			cursor TEXT NOT NULL DEFAULT '',
			status TEXT NOT NULL DEFAULT '',
			updated_at TEXT NOT NULL,
			PRIMARY KEY (source, scope)
		);
		CREATE TABLE IF NOT EXISTS llm_cache (
			cache_key TEXT PRIMARY KEY,
			model TEXT NOT NULL,
			prompt_version TEXT NOT NULL,
			output TEXT NOT NULL,
			prompt_tokens INTEGER NOT NULL DEFAULT 0,
			completion_tokens INTEGER NOT NULL DEFAULT 0,
			created_at TEXT NOT NULL
		);
		CREATE TABLE IF NOT EXISTS sync_run (
			id TEXT PRIMARY KEY,
			started_at TEXT NOT NULL,
			finished_at TEXT NOT NULL,
			status TEXT NOT NULL,
			stocks INTEGER NOT NULL DEFAULT 0,
			articles INTEGER NOT NULL DEFAULT 0,
			signals INTEGER NOT NULL DEFAULT 0,
			llm_calls INTEGER NOT NULL DEFAULT 0,
			error_kind TEXT NOT NULL DEFAULT ''
		);
	`)
	if err != nil {
		return errors.New("cannot initialize news database schema")
	}
	if _, err := tx.Exec("PRAGMA user_version=1"); err != nil {
		return errors.New("cannot update news database version")
	}
	if err := tx.Commit(); err != nil {
		return errors.New("cannot commit news database migration")
	}
	return nil
}

func (n *NewsDB) Close() error {
	if n == nil {
		return nil
	}
	var err error
	if n.db != nil {
		err = n.db.Close()
		n.db = nil
	}
	if n.lock != nil {
		unlockErr := syscall.Flock(int(n.lock.Fd()), syscall.LOCK_UN)
		closeErr := n.lock.Close()
		n.lock = nil
		err = errors.Join(err, unlockErr, closeErr)
	}
	return err
}

func (n *NewsDB) HasDatabase() bool {
	if n == nil || n.root == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(n.root, newsDBName))
	return err == nil
}

func (n *NewsDB) Path() string { return filepath.Join(n.root, newsDBName) }

func (n *NewsDB) checkWriter(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if n == nil || !n.writable || n.db == nil {
		return errors.New("news database is read-only")
	}
	return (&Store{root: n.root, requireCIFS: n.requireCIFS}).Check()
}

func newsTime(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func parseNewsTime(value string) time.Time {
	t, _ := time.Parse(time.RFC3339Nano, value)
	return t
}

func newsLocation() *time.Location {
	loc, err := time.LoadLocation("Asia/Shanghai")
	if err != nil {
		return time.FixedZone("CST", 8*60*60)
	}
	return loc
}

func (n *NewsDB) SaveStockSnapshot(ctx context.Context, stocks []NewsStock) error {
	if err := n.checkWriter(ctx); err != nil {
		return err
	}
	if len(stocks) == 0 {
		return errors.New("news stock snapshot is empty")
	}
	tx, err := n.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE stock SET active=0`); err != nil {
		return errors.New("cannot deactivate old news stocks")
	}
	for _, stock := range stocks {
		if stock.Code == "" || stock.Name == "" {
			return errors.New("news stock snapshot contains an empty code or name")
		}
		updated := stock.UpdatedAt
		if updated.IsZero() {
			updated = time.Now()
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO stock(code, name, exchange, active, updated_at) VALUES(?, ?, ?, 1, ?)
			ON CONFLICT(code) DO UPDATE SET name=excluded.name, exchange=excluded.exchange, active=1, updated_at=excluded.updated_at
		`, stock.Code, stock.Name, stock.Exchange, newsTime(updated)); err != nil {
			return errors.New("cannot save news stock metadata")
		}
	}
	if err := tx.Commit(); err != nil {
		return errors.New("cannot commit news stock metadata")
	}
	return nil
}

func (n *NewsDB) LoadStocks(ctx context.Context) ([]NewsStock, error) {
	if n == nil || n.db == nil {
		return nil, fs.ErrNotExist
	}
	rows, err := n.db.QueryContext(ctx, `SELECT code, name, exchange, active, updated_at FROM stock WHERE active=1 ORDER BY code`)
	if err != nil {
		return nil, errors.New("cannot read news stocks")
	}
	defer rows.Close()
	out := []NewsStock{}
	for rows.Next() {
		var stock NewsStock
		var updated string
		if err := rows.Scan(&stock.Code, &stock.Name, &stock.Exchange, &stock.Active, &updated); err != nil {
			return nil, errors.New("cannot decode news stocks")
		}
		stock.UpdatedAt = parseNewsTime(updated)
		out = append(out, stock)
	}
	return out, rows.Err()
}

// SaveSectorSnapshot upserts sector metadata and replaces membership only for
// the sectors whose membership fetch succeeded. A partially failed refresh must
// not erase still-valid members of the sectors it could not read.
func (n *NewsDB) SaveSectorSnapshot(ctx context.Context, sectors []NewsSector, links []NewsStockSector, replaced []string) error {
	if err := n.checkWriter(ctx); err != nil {
		return err
	}
	if len(sectors) == 0 {
		return errors.New("news sector snapshot is empty")
	}
	tx, err := n.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.ExecContext(ctx, `UPDATE sector SET active=0`); err != nil {
		return errors.New("cannot deactivate old news sectors")
	}
	for _, code := range replaced {
		if code == "" {
			continue
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM stock_sector WHERE sector_code=?`, code); err != nil {
			return errors.New("cannot replace news sector membership")
		}
	}
	for _, sector := range sectors {
		if sector.Code == "" || sector.Name == "" || sector.Kind == "" {
			return errors.New("news sector snapshot contains an empty code, name or kind")
		}
		updated := sector.UpdatedAt
		if updated.IsZero() {
			updated = time.Now()
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO sector(code, name, kind, source, active, updated_at) VALUES(?, ?, ?, ?, 1, ?)
			ON CONFLICT(code) DO UPDATE SET name=excluded.name, kind=excluded.kind, source=excluded.source, active=1, updated_at=excluded.updated_at
		`, sector.Code, sector.Name, sector.Kind, sector.Source, newsTime(updated)); err != nil {
			return errors.New("cannot save news sector metadata")
		}
	}
	for _, link := range links {
		if link.StockCode == "" || link.SectorCode == "" {
			continue
		}
		updated := link.UpdatedAt
		if updated.IsZero() {
			updated = time.Now()
		}
		primary := 0
		if link.Primary {
			primary = 1
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO stock_sector(stock_code, sector_code, primary_flag, updated_at) VALUES(?, ?, ?, ?)
			ON CONFLICT(stock_code, sector_code) DO UPDATE SET primary_flag=excluded.primary_flag, updated_at=excluded.updated_at
		`, link.StockCode, link.SectorCode, primary, newsTime(updated)); err != nil {
			return errors.New("cannot save news sector membership")
		}
	}
	if err := tx.Commit(); err != nil {
		return errors.New("cannot commit news sector metadata")
	}
	return nil
}

func (n *NewsDB) LastSectorUpdate(ctx context.Context) (time.Time, error) {
	if n == nil || n.db == nil {
		return time.Time{}, fs.ErrNotExist
	}
	var value string
	if err := n.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(updated_at), '') FROM sector WHERE active=1`).Scan(&value); err != nil {
		return time.Time{}, errors.New("cannot read news sector timestamp")
	}
	return parseNewsTime(value), nil
}

func (n *NewsDB) SaveArticles(ctx context.Context, articles []NewsArticle, links []NewsArticleStock) (map[string]int64, error) {
	if err := n.checkWriter(ctx); err != nil {
		return nil, err
	}
	ids := map[string]int64{}
	if len(articles) == 0 {
		return ids, nil
	}
	tx, err := n.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	for _, article := range articles {
		if article.Source == "" || article.SourceID == "" || article.Title == "" || article.PublishedAt.IsZero() {
			return nil, errors.New("news article contains an empty source, id, title or publish time")
		}
		fetched := article.FetchedAt
		if fetched.IsZero() {
			fetched = time.Now()
		}
		var id int64
		if err := tx.QueryRowContext(ctx, `
			INSERT INTO article(source, source_id, title, summary, url, publisher, published_at, fetched_at, content_hash, payload)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(source, source_id) DO UPDATE SET
				title=excluded.title, summary=excluded.summary, url=excluded.url, publisher=excluded.publisher,
				published_at=excluded.published_at, fetched_at=excluded.fetched_at, content_hash=excluded.content_hash, payload=excluded.payload
			RETURNING id
		`, article.Source, article.SourceID, article.Title, article.Summary, article.URL, article.Publisher,
			newsTime(article.PublishedAt), newsTime(fetched), article.ContentHash, article.Payload).Scan(&id); err != nil {
			return nil, errors.New("cannot save news article")
		}
		ids[newsArticleKey(article.Source, article.SourceID)] = id
	}
	for _, link := range links {
		id, ok := ids[newsArticleKey(link.Source, link.SourceID)]
		if !ok {
			continue
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO article_stock(article_id, stock_code, link_method, link_confidence) VALUES(?, ?, ?, ?)
			ON CONFLICT(article_id, stock_code) DO UPDATE SET link_method=excluded.link_method, link_confidence=excluded.link_confidence
		`, id, link.StockCode, link.LinkMethod, link.LinkConfidence); err != nil {
			return nil, errors.New("cannot save news article stock link")
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, errors.New("cannot commit news articles")
	}
	return ids, nil
}

func newsArticleKey(source, id string) string { return source + "\x00" + id }

func (n *NewsDB) SaveArticleSignals(ctx context.Context, signals []NewsSignal) error {
	if err := n.checkWriter(ctx); err != nil {
		return err
	}
	if len(signals) == 0 {
		return nil
	}
	tx, err := n.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	for _, signal := range signals {
		created := signal.CreatedAt
		if created.IsZero() {
			created = time.Now()
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO article_signal(article_id, stock_code, polarity, event_type, materiality, confidence, score, summary, evidence, model, prompt_version, created_at)
			VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(article_id, stock_code) DO UPDATE SET
				polarity=excluded.polarity, event_type=excluded.event_type, materiality=excluded.materiality,
				confidence=excluded.confidence, score=excluded.score, summary=excluded.summary, evidence=excluded.evidence,
				model=excluded.model, prompt_version=excluded.prompt_version, created_at=excluded.created_at
		`, signal.ArticleID, signal.StockCode, signal.Polarity, signal.EventType, signal.Materiality, signal.Confidence,
			signal.Score, signal.Summary, signal.Evidence, signal.Model, signal.PromptVersion, newsTime(created)); err != nil {
			return errors.New("cannot save news article signal")
		}
	}
	if err := tx.Commit(); err != nil {
		return errors.New("cannot commit news article signals")
	}
	return nil
}

func (n *NewsDB) LoadCandidates(ctx context.Context, stockCode string, since time.Time, limit int) ([]NewsArticle, error) {
	if n == nil || n.db == nil {
		return nil, fs.ErrNotExist
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := n.db.QueryContext(ctx, `
		SELECT a.id, a.source, a.source_id, a.title, a.summary, a.url, a.publisher, a.published_at, a.fetched_at, a.content_hash, a.payload
		FROM article_stock l JOIN article a ON a.id=l.article_id
		WHERE l.stock_code=? AND a.published_at>=?
		ORDER BY a.published_at DESC, a.id DESC LIMIT ?
	`, stockCode, newsTime(since), limit)
	if err != nil {
		return nil, errors.New("cannot read news candidates")
	}
	defer rows.Close()
	out := []NewsArticle{}
	for rows.Next() {
		var article NewsArticle
		var published, fetched string
		if err := rows.Scan(&article.ID, &article.Source, &article.SourceID, &article.Title, &article.Summary, &article.URL,
			&article.Publisher, &published, &fetched, &article.ContentHash, &article.Payload); err != nil {
			return nil, errors.New("cannot decode news candidates")
		}
		article.PublishedAt = parseNewsTime(published)
		article.FetchedAt = parseNewsTime(fetched)
		out = append(out, article)
	}
	return out, rows.Err()
}

func (n *NewsDB) LoadCandidateSignals(ctx context.Context, stockCode string, since time.Time, limit int) ([]NewsArticleSignal, error) {
	if n == nil || n.db == nil {
		return nil, fs.ErrNotExist
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := n.db.QueryContext(ctx, `
		SELECT a.id, a.content_hash, a.title, a.summary, a.url, a.publisher, a.published_at,
			s.polarity, s.event_type, s.materiality, s.confidence, s.score, s.summary, s.evidence, s.model, s.prompt_version
		FROM article_stock l
		JOIN article a ON a.id=l.article_id
		JOIN article_signal s ON s.article_id=l.article_id AND s.stock_code=l.stock_code
		WHERE l.stock_code=? AND a.published_at>=?
		ORDER BY a.published_at DESC, a.id DESC LIMIT ?
	`, stockCode, newsTime(since), limit)
	if err != nil {
		return nil, errors.New("cannot read news candidate signals")
	}
	defer rows.Close()
	out := []NewsArticleSignal{}
	for rows.Next() {
		var item NewsArticleSignal
		var published string
		if err := rows.Scan(&item.ArticleID, &item.ContentHash, &item.Title, &item.Summary, &item.URL, &item.Publisher, &published,
			&item.Polarity, &item.EventType, &item.Materiality, &item.Confidence, &item.Score, &item.SignalSummary,
			&item.Evidence, &item.Model, &item.PromptVersion); err != nil {
			return nil, errors.New("cannot decode news candidate signals")
		}
		item.PublishedAt = parseNewsTime(published)
		out = append(out, item)
	}
	return out, rows.Err()
}

func (n *NewsDB) SaveStockSignal(ctx context.Context, signal NewsStockSignal) error {
	if err := n.checkWriter(ctx); err != nil {
		return err
	}
	updated := signal.UpdatedAt
	if updated.IsZero() {
		updated = time.Now()
	}
	_, err := n.db.ExecContext(ctx, `
		INSERT INTO stock_signal(as_of, stock_code, positive_score, negative_score, net_score, positive_count, negative_count,
			preview_positive_id, preview_negative_id, preview_positive_title, preview_negative_title, preview_positive_url,
			preview_negative_url, preview_positive_at, preview_negative_at, positive_summary, negative_summary, risk_notes, llm_status, updated_at)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(as_of, stock_code) DO UPDATE SET
			positive_score=excluded.positive_score, negative_score=excluded.negative_score, net_score=excluded.net_score,
			positive_count=excluded.positive_count, negative_count=excluded.negative_count,
			preview_positive_id=excluded.preview_positive_id, preview_negative_id=excluded.preview_negative_id,
			preview_positive_title=excluded.preview_positive_title, preview_negative_title=excluded.preview_negative_title,
			preview_positive_url=excluded.preview_positive_url, preview_negative_url=excluded.preview_negative_url,
			preview_positive_at=excluded.preview_positive_at, preview_negative_at=excluded.preview_negative_at,
			positive_summary=excluded.positive_summary, negative_summary=excluded.negative_summary,
			risk_notes=excluded.risk_notes, llm_status=excluded.llm_status, updated_at=excluded.updated_at
	`, signal.AsOf, signal.StockCode, signal.PositiveScore, signal.NegativeScore, signal.NetScore, signal.PositiveCount, signal.NegativeCount,
		signal.PreviewPositiveID, signal.PreviewNegativeID, signal.PreviewPositiveTitle, signal.PreviewNegativeTitle,
		signal.PreviewPositiveURL, signal.PreviewNegativeURL, signal.PreviewPositiveAt, signal.PreviewNegativeAt,
		signal.PositiveSummary, signal.NegativeSummary, signal.RiskNotes, signal.LLMStatus, newsTime(updated))
	if err != nil {
		return errors.New("cannot save stock news signal")
	}
	return nil
}

func (n *NewsDB) LatestAsOf(ctx context.Context) (string, error) {
	if n == nil || n.db == nil {
		return "", fs.ErrNotExist
	}
	var value string
	if err := n.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(as_of), '') FROM stock_signal`).Scan(&value); err != nil {
		return "", errors.New("cannot read latest news date")
	}
	return value, nil
}

func (n *NewsDB) LoadSectorSummaries(ctx context.Context, kind string) ([]NewsSectorSummary, error) {
	asOf, err := n.LatestAsOf(ctx)
	if err != nil {
		return nil, err
	}
	rows, err := n.db.QueryContext(ctx, `
		SELECT s.code, s.name, s.kind,
			COUNT(DISTINCT m.stock_code),
			COALESCE(SUM(CASE WHEN sig.positive_score > 0 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN sig.negative_score > 0 THEN 1 ELSE 0 END), 0),
			COALESCE(SUM(CASE WHEN sig.positive_score > 0 OR sig.negative_score > 0 THEN 1 ELSE 0 END), 0) AS active_count
		FROM sector s
		LEFT JOIN stock_sector m ON m.sector_code=s.code
		LEFT JOIN stock_signal sig ON sig.stock_code=m.stock_code AND sig.as_of=?
		WHERE s.active=1 AND (?='' OR instr(','||s.kind||',', ','||?||',') > 0)
		GROUP BY s.code, s.name, s.kind
		ORDER BY active_count DESC,
			(COALESCE(SUM(CASE WHEN sig.positive_score > 0 THEN 1 ELSE 0 END), 0) +
			 COALESCE(SUM(CASE WHEN sig.negative_score > 0 THEN 1 ELSE 0 END), 0)) DESC,
			COUNT(DISTINCT m.stock_code) DESC,
			s.name, s.code
	`, asOf, kind, kind)
	if err != nil {
		return nil, errors.New("cannot read news sectors")
	}
	defer rows.Close()
	out := []NewsSectorSummary{}
	for rows.Next() {
		var item NewsSectorSummary
		var activeCount int
		if err := rows.Scan(&item.Code, &item.Name, &item.Kind, &item.StockCount, &item.PositiveCount, &item.NegativeCount, &activeCount); err != nil {
			return nil, errors.New("cannot decode news sectors")
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (n *NewsDB) LoadBoardPage(ctx context.Context, sectorCode, kind, sortBy, query string, offset, limit int) (NewsBoardPage, error) {
	page := NewsBoardPage{Offset: offset, Limit: limit, Stocks: []NewsStockCard{}}
	asOf, err := n.LatestAsOf(ctx)
	if err != nil {
		return page, err
	}
	page.AsOf = asOf
	if limit <= 0 || limit > 500 {
		limit = 50
	}
	page.Limit = limit
	if offset < 0 {
		offset = 0
	}
	order := "sig.net_score DESC, sig.positive_score DESC, sig.negative_score DESC, st.code"
	switch sortBy {
	case "positive", "bullish":
		order = "sig.positive_score DESC, sig.net_score DESC, st.code"
	case "negative", "bearish":
		order = "sig.negative_score DESC, -sig.net_score DESC, st.code"
	case "net", "":
	default:
		return page, errors.New("unsupported news sort")
	}
	var sector NewsSectorSummary
	if err := n.db.QueryRowContext(ctx, `SELECT code, name, kind FROM sector WHERE code=? AND active=1`, sectorCode).Scan(&sector.Code, &sector.Name, &sector.Kind); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return page, fs.ErrNotExist
		}
		return page, errors.New("cannot read news sector")
	}
	if kind != "" && !strings.Contains(","+sector.Kind+",", ","+kind+",") {
		return page, fs.ErrNotExist
	}
	page.Sector = sector
	like := "%" + strings.TrimSpace(query) + "%"
	countQuery := `
		SELECT COUNT(*) FROM stock st
		JOIN stock_sector m ON m.stock_code=st.code AND m.sector_code=?
		LEFT JOIN stock_signal sig ON sig.stock_code=st.code AND sig.as_of=?
		WHERE st.active=1
		  AND (?='' OR st.code LIKE ? OR st.name LIKE ?)
	`
	var total int
	if err := n.db.QueryRowContext(ctx, countQuery, sectorCode, asOf, strings.TrimSpace(query), like, like).Scan(&total); err != nil {
		return page, errors.New("cannot count news sector stocks")
	}
	page.Total = total
	rows, err := n.db.QueryContext(ctx, `
		SELECT st.code, st.name, st.exchange,
			COALESCE(sig.positive_score, 0), COALESCE(sig.negative_score, 0), COALESCE(sig.net_score, 0),
			COALESCE(sig.positive_count, 0), COALESCE(sig.negative_count, 0),
			COALESCE(sig.preview_positive_title, ''), COALESCE(sig.preview_positive_url, ''), COALESCE(sig.preview_positive_at, ''),
			COALESCE(sig.preview_negative_title, ''), COALESCE(sig.preview_negative_url, ''), COALESCE(sig.preview_negative_at, ''),
			COALESCE(sig.llm_status, '')
		FROM stock st
		JOIN stock_sector m ON m.stock_code=st.code AND m.sector_code=?
		LEFT JOIN stock_signal sig ON sig.stock_code=st.code AND sig.as_of=?
		WHERE st.active=1
		  AND (?='' OR st.code LIKE ? OR st.name LIKE ?)
		ORDER BY `+order+`
		LIMIT ? OFFSET ?
	`, sectorCode, asOf, strings.TrimSpace(query), like, like, limit, offset)
	if err != nil {
		return page, errors.New("cannot read news sector stocks")
	}
	defer rows.Close()
	for rows.Next() {
		var card NewsStockCard
		if err := rows.Scan(&card.Code, &card.Name, &card.Exchange, &card.PositiveScore, &card.NegativeScore, &card.NetScore,
			&card.PositiveCount, &card.NegativeCount, &card.PreviewPositiveTitle, &card.PreviewPositiveURL, &card.PreviewPositiveAt,
			&card.PreviewNegativeTitle, &card.PreviewNegativeURL, &card.PreviewNegativeAt, &card.LLMStatus); err != nil {
			return page, errors.New("cannot decode news sector stocks")
		}
		page.Stocks = append(page.Stocks, card)
	}
	return page, rows.Err()
}

func (n *NewsDB) LoadStockDetail(ctx context.Context, code string, k, historyDays int) (NewsStockDetail, error) {
	detail := NewsStockDetail{Code: code, Sectors: []NewsSectorSummary{}, Positive: []NewsArticleSignal{}, Negative: []NewsArticleSignal{}}
	if k != 3 && k != 5 && k != 10 {
		k = 5
	}
	var err error
	detail.AsOf, err = n.LatestAsOf(ctx)
	if err != nil {
		return detail, err
	}
	if err := n.db.QueryRowContext(ctx, `SELECT name, exchange FROM stock WHERE code=? AND active=1`, code).Scan(&detail.Name, &detail.Exchange); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return detail, fs.ErrNotExist
		}
		return detail, errors.New("cannot read news stock")
	}
	rows, err := n.db.QueryContext(ctx, `
		SELECT s.code, s.name, s.kind
		FROM stock_sector m JOIN sector s ON s.code=m.sector_code
		WHERE m.stock_code=? AND s.active=1 ORDER BY m.primary_flag DESC, s.kind, s.name
	`, code)
	if err != nil {
		return detail, errors.New("cannot read news stock sectors")
	}
	for rows.Next() {
		var sector NewsSectorSummary
		if err := rows.Scan(&sector.Code, &sector.Name, &sector.Kind); err != nil {
			rows.Close()
			return detail, errors.New("cannot decode news stock sectors")
		}
		detail.Sectors = append(detail.Sectors, sector)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		return detail, err
	}
	var updatedAt string
	err = n.db.QueryRowContext(ctx, `
		SELECT as_of, stock_code, positive_score, negative_score, net_score, positive_count, negative_count,
			preview_positive_id, preview_negative_id, preview_positive_title, preview_negative_title, preview_positive_url,
			preview_negative_url, preview_positive_at, preview_negative_at, positive_summary, negative_summary, risk_notes, llm_status, updated_at
		FROM stock_signal WHERE stock_code=? AND as_of=? LIMIT 1
	`, code, detail.AsOf).Scan(&detail.Signal.AsOf, &detail.Signal.StockCode, &detail.Signal.PositiveScore, &detail.Signal.NegativeScore,
		&detail.Signal.NetScore, &detail.Signal.PositiveCount, &detail.Signal.NegativeCount, &detail.Signal.PreviewPositiveID,
		&detail.Signal.PreviewNegativeID, &detail.Signal.PreviewPositiveTitle, &detail.Signal.PreviewNegativeTitle,
		&detail.Signal.PreviewPositiveURL, &detail.Signal.PreviewNegativeURL, &detail.Signal.PreviewPositiveAt,
		&detail.Signal.PreviewNegativeAt, &detail.Signal.PositiveSummary, &detail.Signal.NegativeSummary,
		&detail.Signal.RiskNotes, &detail.Signal.LLMStatus, &updatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		// A stock may be present while an individual day has no signal, for
		// example after a limited sync. Keep the stock page usable and expose an
		// explicit empty snapshot instead of turning it into a 404.
		detail.Signal = NewsStockSignal{AsOf: detail.AsOf, StockCode: code, LLMStatus: "rules"}
	} else if err != nil {
		return detail, errors.New("cannot read stock news signal")
	} else {
		detail.Signal.UpdatedAt = parseNewsTime(updatedAt)
	}
	since := time.Time{}
	if historyDays > 0 {
		anchor := time.Now().In(newsLocation())
		if parsed, parseErr := time.ParseInLocation("2006-01-02", detail.AsOf, newsLocation()); parseErr == nil {
			anchor = parsed
		}
		since = anchor.AddDate(0, 0, -historyDays)
	}
	detail.Positive, detail.PositiveTotal, err = n.loadStockArticles(ctx, code, "positive", k, since)
	if err != nil {
		return detail, err
	}
	detail.Negative, detail.NegativeTotal, err = n.loadStockArticles(ctx, code, "negative", k, since)
	return detail, err
}

func (n *NewsDB) loadStockArticles(ctx context.Context, code, polarity string, limit int, since time.Time) ([]NewsArticleSignal, int, error) {
	var total int
	if err := n.db.QueryRowContext(ctx, `
		SELECT COUNT(DISTINCT CASE WHEN a.content_hash='' THEN CAST(a.id AS TEXT) ELSE a.content_hash END)
		FROM article_signal s JOIN article a ON a.id=s.article_id
		WHERE s.stock_code=? AND s.polarity=? AND (?='' OR a.published_at>=?)
	`, code, polarity, newsTime(since), newsTime(since)).Scan(&total); err != nil {
		return nil, 0, errors.New("cannot count stock news articles")
	}
	rows, err := n.db.QueryContext(ctx, `
		SELECT article_id, title, summary, url, publisher, published_at,
			polarity, event_type, materiality, confidence, score, signal_summary, evidence, model, prompt_version
		FROM (
			SELECT a.id AS article_id, a.title AS title, a.summary AS summary, a.url AS url, a.publisher AS publisher,
				a.published_at AS published_at, s.polarity AS polarity, s.event_type AS event_type,
				s.materiality AS materiality, s.confidence AS confidence, s.score AS score, s.summary AS signal_summary,
				s.evidence AS evidence, s.model AS model, s.prompt_version AS prompt_version,
				ROW_NUMBER() OVER (
					PARTITION BY CASE WHEN a.content_hash='' THEN CAST(a.id AS TEXT) ELSE a.content_hash END
					ORDER BY s.score DESC, a.published_at DESC, a.id DESC
				) AS row_number
			FROM article_signal s JOIN article a ON a.id=s.article_id
			WHERE s.stock_code=? AND s.polarity=? AND (?='' OR a.published_at>=?)
		)
		WHERE row_number=1
		ORDER BY score DESC, published_at DESC, article_id DESC LIMIT ?
	`, code, polarity, newsTime(since), newsTime(since), limit)
	if err != nil {
		return nil, 0, errors.New("cannot read stock news articles")
	}
	defer rows.Close()
	out := []NewsArticleSignal{}
	for rows.Next() {
		var item NewsArticleSignal
		var published string
		if err := rows.Scan(&item.ArticleID, &item.Title, &item.Summary, &item.URL, &item.Publisher, &published,
			&item.Polarity, &item.EventType, &item.Materiality, &item.Confidence, &item.Score, &item.SignalSummary,
			&item.Evidence, &item.Model, &item.PromptVersion); err != nil {
			return nil, 0, errors.New("cannot decode stock news articles")
		}
		item.PublishedAt = parseNewsTime(published)
		out = append(out, item)
	}
	return out, total, rows.Err()
}

func (n *NewsDB) SaveCrawlState(ctx context.Context, source, scope, cursor, status string) error {
	if err := n.checkWriter(ctx); err != nil {
		return err
	}
	_, err := n.db.ExecContext(ctx, `
		INSERT INTO crawl_state(source, scope, cursor, status, updated_at) VALUES(?, ?, ?, ?, ?)
		ON CONFLICT(source, scope) DO UPDATE SET cursor=excluded.cursor, status=excluded.status, updated_at=excluded.updated_at
	`, source, scope, cursor, status, newsTime(time.Now()))
	if err != nil {
		return errors.New("cannot save news crawl state")
	}
	return nil
}

func (n *NewsDB) LoadCrawlState(ctx context.Context, source, scope string) (string, error) {
	if n == nil || n.db == nil {
		return "", fs.ErrNotExist
	}
	var cursor string
	if err := n.db.QueryRowContext(ctx, `SELECT cursor FROM crawl_state WHERE source=? AND scope=?`, source, scope).Scan(&cursor); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", nil
		}
		return "", errors.New("cannot read news crawl state")
	}
	return cursor, nil
}

func (n *NewsDB) LoadLLMCache(ctx context.Context, key string) (string, bool, error) {
	if n == nil || n.db == nil || key == "" {
		return "", false, nil
	}
	var output string
	if err := n.db.QueryRowContext(ctx, `SELECT output FROM llm_cache WHERE cache_key=?`, key).Scan(&output); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return "", false, nil
		}
		return "", false, errors.New("cannot read news llm cache")
	}
	return output, true, nil
}

func (n *NewsDB) SaveLLMCache(ctx context.Context, key, model, promptVersion, output string, promptTokens, completionTokens int) error {
	if err := n.checkWriter(ctx); err != nil {
		return err
	}
	if key == "" || output == "" {
		return nil
	}
	_, err := n.db.ExecContext(ctx, `
		INSERT INTO llm_cache(cache_key, model, prompt_version, output, prompt_tokens, completion_tokens, created_at)
		VALUES(?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(cache_key) DO UPDATE SET model=excluded.model, prompt_version=excluded.prompt_version,
			output=excluded.output, prompt_tokens=excluded.prompt_tokens, completion_tokens=excluded.completion_tokens,
			created_at=excluded.created_at
	`, key, model, promptVersion, output, promptTokens, completionTokens, newsTime(time.Now()))
	if err != nil {
		return errors.New("cannot save news llm cache")
	}
	return nil
}

func (n *NewsDB) SaveRun(ctx context.Context, run NewsRun) error {
	if err := n.checkWriter(ctx); err != nil {
		return err
	}
	_, err := n.db.ExecContext(ctx, `
		INSERT INTO sync_run(id, started_at, finished_at, status, stocks, articles, signals, llm_calls, error_kind)
		VALUES(?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(id) DO UPDATE SET finished_at=excluded.finished_at, status=excluded.status, stocks=excluded.stocks,
			articles=excluded.articles, signals=excluded.signals, llm_calls=excluded.llm_calls, error_kind=excluded.error_kind
	`, run.ID, newsTime(run.StartedAt), newsTime(run.FinishedAt), run.Status, run.Stocks, run.Articles, run.Signals, run.LLMCalls, run.ErrorKind)
	if err != nil {
		return errors.New("cannot save news run")
	}
	return nil
}

func (n *NewsDB) Purge(ctx context.Context, retentionDays int, now time.Time) (NewsPurgeResult, error) {
	result := NewsPurgeResult{}
	if err := n.checkWriter(ctx); err != nil {
		return result, err
	}
	if retentionDays <= 0 {
		return result, nil
	}
	cutoff := now.In(newsLocation()).AddDate(0, 0, -retentionDays)
	cutoffDate := cutoff.Format("2006-01-02")
	cutoffTime := newsTime(cutoff)
	tx, err := n.db.BeginTx(ctx, nil)
	if err != nil {
		return result, err
	}
	defer tx.Rollback()
	for _, statement := range []struct {
		query string
		args  []any
		dest  *int64
	}{
		{`DELETE FROM stock_signal WHERE as_of < ?`, []any{cutoffDate}, &result.StockSignals},
		{`DELETE FROM sync_run WHERE started_at < ?`, []any{cutoffTime}, &result.SyncRuns},
		{`DELETE FROM llm_cache WHERE created_at < ?`, []any{cutoffTime}, &result.LLMCache},
		{`DELETE FROM article
			WHERE published_at < ?
			  AND NOT EXISTS (SELECT 1 FROM article_stock WHERE article_stock.article_id=article.id)
			  AND NOT EXISTS (SELECT 1 FROM article_signal WHERE article_signal.article_id=article.id)`,
			[]any{cutoffTime}, &result.OrphanArticles},
	} {
		rows, err := tx.ExecContext(ctx, statement.query, statement.args...)
		if err != nil {
			return result, errors.New("cannot purge expired news data")
		}
		affected, err := rows.RowsAffected()
		if err != nil {
			return result, errors.New("cannot count purged news data")
		}
		*statement.dest = affected
	}
	if err := tx.Commit(); err != nil {
		return result, errors.New("cannot commit news data purge")
	}
	return result, nil
}

func (n *NewsDB) LoadStatus(ctx context.Context) (NewsStatus, error) {
	status := NewsStatus{}
	if n == nil || n.db == nil {
		return status, fs.ErrNotExist
	}
	if err := n.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM stock WHERE active=1`).Scan(&status.Stocks); err != nil {
		return status, errors.New("cannot count news stocks")
	}
	if err := n.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM sector WHERE active=1`).Scan(&status.Sectors); err != nil {
		return status, errors.New("cannot count news sectors")
	}
	if err := n.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM article`).Scan(&status.Articles); err != nil {
		return status, errors.New("cannot count news articles")
	}
	if err := n.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM article_signal`).Scan(&status.Signals); err != nil {
		return status, errors.New("cannot count news signals")
	}
	if err := n.db.QueryRowContext(ctx, `SELECT COALESCE(MAX(as_of), '') FROM stock_signal`).Scan(&status.AsOf); err != nil {
		return status, errors.New("cannot read news status date")
	}
	var started, finished string
	if err := n.db.QueryRowContext(ctx, `SELECT id, started_at, finished_at, status, stocks, articles, signals, llm_calls, error_kind FROM sync_run ORDER BY started_at DESC LIMIT 1`).Scan(
		&status.LastRun.ID, &started, &finished, &status.LastRun.Status, &status.LastRun.Stocks,
		&status.LastRun.Articles, &status.LastRun.Signals, &status.LastRun.LLMCalls, &status.LastRun.ErrorKind); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return status, errors.New("cannot read news run status")
	}
	status.LastRun.StartedAt = parseNewsTime(started)
	status.LastRun.FinishedAt = parseNewsTime(finished)
	status.LastSyncedAt = status.LastRun.FinishedAt
	return status, nil
}
