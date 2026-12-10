package news

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

const (
	tencentSourceName = "tencent"
	tencentMaxBody    = 4 << 20
	tencentPageSize   = 50
	tencentMaxPages   = 20
	tencentMaxItems   = tencentPageSize * tencentMaxPages
)

// TencentSource reads the public per-stock news/announcement feed used by the
// Tencent Finance quote page. The feed is fetched per stock; the ingestion
// layer deduplicates articles that appear under multiple stocks.
type TencentSource struct {
	http     *http.Client
	endpoint string
	pacer    pacer
	now      func() time.Time
}

func NewTencentSource(endpoint string, timeout, interval time.Duration) *TencentSource {
	return &TencentSource{
		http:     newHTTPClient(timeout),
		endpoint: strings.TrimSpace(endpoint),
		pacer:    pacer{interval: interval},
		now:      time.Now,
	}
}

func (s *TencentSource) Name() string { return tencentSourceName }

func (s *TencentSource) Close() {
	if s != nil && s.http != nil {
		s.http.CloseIdleConnections()
	}
}

func tencentType(kind string) (string, error) {
	switch kind {
	case KindAnnouncement:
		return "0", nil
	case KindResearch:
		return "1", nil
	case KindNews:
		return "2", nil
	default:
		return "", errors.New("unsupported news kind")
	}
}

func (s *TencentSource) Fetch(ctx context.Context, stock Stock, kind string, limit int) ([]Document, error) {
	return s.fetch(ctx, stock, kind, limit, time.Time{})
}

func (s *TencentSource) FetchSince(ctx context.Context, stock Stock, kind string, limit int, since time.Time) ([]Document, error) {
	return s.fetch(ctx, stock, kind, limit, since)
}

func (s *TencentSource) fetch(ctx context.Context, stock Stock, kind string, limit int, since time.Time) ([]Document, error) {
	if s == nil || s.http == nil || s.endpoint == "" {
		return nil, errors.New("tencent news source is not configured")
	}
	if stock.Code == "" {
		return nil, errors.New("stock code is required")
	}
	feedType, err := tencentType(kind)
	if err != nil {
		return nil, err
	}
	if limit <= 0 {
		limit = tencentPageSize
	}
	if limit > tencentMaxItems {
		limit = tencentMaxItems
	}
	u, err := url.Parse(s.endpoint)
	if err != nil {
		return nil, errors.New("invalid tencent news endpoint")
	}
	seen := map[string]bool{}
	out := make([]Document, 0, limit)
	for page := 1; page <= tencentMaxPages && len(out) < limit; page++ {
		remaining := limit - len(out)
		pageSize := remaining
		if pageSize > tencentPageSize {
			pageSize = tencentPageSize
		}
		docs, totalPage, rawCount, err := s.fetchPage(ctx, u, stock, kind, feedType, page, pageSize)
		if err != nil {
			if page == 1 {
				return nil, err
			}
			// Keep the pages that already decoded: a later-page failure is a
			// partial crawl, not a reason to discard usable recent news.
			break
		}
		pageOldest := time.Time{}
		for _, document := range docs {
			if pageOldest.IsZero() || document.PublishedAt.Before(pageOldest) {
				pageOldest = document.PublishedAt
			}
			if !since.IsZero() && document.PublishedAt.Before(since) {
				continue
			}
			if seen[document.SourceID] {
				continue
			}
			seen[document.SourceID] = true
			out = append(out, document)
			if len(out) >= limit {
				break
			}
		}
		if !since.IsZero() && !pageOldest.IsZero() && !pageOldest.After(since) {
			break
		}
		if rawCount == 0 || rawCount < pageSize || (totalPage > 0 && page >= totalPage) {
			break
		}
	}
	return out, nil
}

func (s *TencentSource) fetchPage(ctx context.Context, base *url.URL, stock Stock, kind, feedType string, page, pageSize int) ([]Document, int, int, error) {
	u := *base
	q := u.Query()
	q.Set("symbol", stock.Code)
	q.Set("page", strconv.Itoa(page))
	q.Set("n", strconv.Itoa(pageSize))
	q.Set("type", feedType)
	u.RawQuery = q.Encode()

	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(300 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, 0, 0, ctx.Err()
			case <-timer.C:
			}
		}
		if err := s.pacer.wait(ctx); err != nil {
			return nil, 0, 0, err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
		if err != nil {
			return nil, 0, 0, err
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 stock-watcher/1.0")
		req.Header.Set("Referer", "https://gu.qq.com/")
		resp, err := s.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return nil, 0, 0, ctx.Err()
			}
			lastErr = err
			continue
		}
		raw, readErr := readLimitedBody(resp.Body, tencentMaxBody)
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("tencent news returned HTTP %d", resp.StatusCode)
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return nil, 0, 0, fmt.Errorf("tencent news returned HTTP %d", resp.StatusCode)
		}
		docs, totalPage, rawCount, err := s.decode(stock, kind, raw)
		return docs, totalPage, rawCount, err
	}
	if lastErr == nil {
		lastErr = errors.New("tencent news request failed")
	}
	return nil, 0, 0, lastErr
}

type tencentEnvelope struct {
	Code int    `json:"code"`
	Msg  string `json:"msg"`
	Data struct {
		TotalNum  int               `json:"total_num"`
		TotalPage int               `json:"total_page"`
		Data      []json.RawMessage `json:"data"`
	} `json:"data"`
}

type tencentRow struct {
	ID               string          `json:"id"`
	Symbol           string          `json:"symbol"`
	Title            string          `json:"title"`
	Time             string          `json:"time"`
	CreateTime       string          `json:"create_time"`
	UpdateTime       string          `json:"update_time"`
	URL              string          `json:"url"`
	Src              string          `json:"src"`
	Summary          string          `json:"summary"`
	Type             json.RawMessage `json:"type"`
	PredictTimestamp json.RawMessage `json:"predictTimestamp"`
}

func (s *TencentSource) decode(stock Stock, kind string, raw []byte) ([]Document, int, int, error) {
	var envelope tencentEnvelope
	if err := json.Unmarshal(raw, &envelope); err != nil {
		return nil, 0, 0, errors.New("invalid tencent news response")
	}
	if envelope.Code != 0 {
		return nil, 0, 0, fmt.Errorf("tencent news error: %s", strings.TrimSpace(envelope.Msg))
	}
	rawCount := len(envelope.Data.Data)
	seen := map[string]bool{}
	out := make([]Document, 0, len(envelope.Data.Data))
	for _, item := range envelope.Data.Data {
		var row tencentRow
		if err := json.Unmarshal(item, &row); err != nil {
			continue
		}
		id := strings.TrimSpace(row.ID)
		title := NormalizeText(row.Title)
		if id == "" || title == "" {
			continue
		}
		if row.Symbol != "" && row.Symbol != stock.Code {
			continue
		}
		key := id
		if seen[key] {
			continue
		}
		published := tencentPublishedAt(row, s.now())
		if published.IsZero() {
			continue
		}
		seen[key] = true
		publisher := NormalizeText(row.Src)
		if publisher == "" {
			switch kind {
			case KindAnnouncement:
				publisher = "公司公告"
			case KindResearch:
				publisher = "研究机构"
			default:
				publisher = "腾讯财经"
			}
		}
		out = append(out, Document{
			Source:      tencentSourceName,
			SourceID:    kind + ":" + id,
			Kind:        kind,
			Title:       title,
			Summary:     NormalizeText(row.Summary),
			URL:         strings.TrimSpace(row.URL),
			Publisher:   publisher,
			PublishedAt: published,
			Payload:     clipRunes(string(item), 64000),
		})
	}
	return out, envelope.Data.TotalPage, rawCount, nil
}

func tencentPublishedAt(row tencentRow, now time.Time) time.Time {
	loc, _ := time.LoadLocation("Asia/Shanghai")
	if loc == nil {
		loc = time.FixedZone("CST", 8*60*60)
	}
	for _, value := range []string{row.Time, row.CreateTime, row.UpdateTime} {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}
		if parsed, err := time.ParseInLocation("2006-01-02 15:04:05", value, loc); err == nil {
			return parsed
		}
		if parsed, err := time.Parse(time.RFC3339, value); err == nil {
			return parsed
		}
	}
	var timestamp int64
	if len(row.PredictTimestamp) > 0 && string(row.PredictTimestamp) != "null" {
		_ = json.Unmarshal(row.PredictTimestamp, &timestamp)
	}
	if timestamp > 0 {
		return time.Unix(timestamp, 0).In(loc)
	}
	return time.Time{}
}
