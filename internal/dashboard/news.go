package dashboard

import (
	"context"
	"errors"
	"io/fs"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/config"
	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/storage"
)

type newsSectorsResponse struct {
	AsOf    string                      `json:"as_of"`
	Kind    string                      `json:"kind"`
	Sectors []storage.NewsSectorSummary `json:"sectors"`
}

func (h *handler) openNews() (*storage.NewsDB, error) {
	if !h.config.News.Enabled {
		return nil, errNewsDisabled
	}
	return storage.OpenNewsView(h.config.DataDir, h.config.RequireCIFS)
}

var errNewsDisabled = errors.New("news domain is disabled")

func (h *handler) newsError(w http.ResponseWriter, r *http.Request, ctx context.Context, err error) {
	status, message := http.StatusServiceUnavailable, "news data is temporarily unavailable"
	switch {
	case errors.Is(err, errNewsDisabled):
		status, message = http.StatusNotFound, "news domain is not enabled"
	case errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, context.DeadlineExceeded):
		status, message = http.StatusGatewayTimeout, "news request timed out"
	case errors.Is(err, fs.ErrNotExist):
		status, message = http.StatusNotFound, "news data is not initialized"
	}
	if status != http.StatusNotFound {
		h.log.Warn("News data request failed", "status", status)
	}
	writeError(w, r, status, message)
}

func (h *handler) serveNewsSectors(w http.ResponseWriter, r *http.Request) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid news sectors query")
		return
	}
	kind := ""
	if kinds, present := values["kind"]; present {
		if len(kinds) != 1 || (kinds[0] != "industry" && kinds[0] != "concept") {
			writeError(w, r, http.StatusBadRequest, "kind must be industry or concept")
			return
		}
		kind = kinds[0]
	}
	for key := range values {
		if key != "kind" {
			writeError(w, r, http.StatusBadRequest, "unsupported news sectors parameter")
			return
		}
	}
	db, err := h.openNews()
	if err != nil {
		h.newsError(w, r, r.Context(), err)
		return
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()
	sectors, err := db.LoadSectorSummaries(ctx, kind)
	if err != nil {
		h.newsError(w, r, ctx, err)
		return
	}
	asOf, err := db.LatestAsOf(ctx)
	if err != nil {
		h.newsError(w, r, ctx, err)
		return
	}
	writeJSON(w, r, http.StatusOK, newsSectorsResponse{AsOf: asOf, Kind: kind, Sectors: sectors})
}

func (h *handler) serveNewsBoard(w http.ResponseWriter, r *http.Request) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid news board query")
		return
	}
	allowed := map[string]bool{"sector": true, "kind": true, "sort": true, "query": true, "offset": true, "limit": true}
	for key := range values {
		if !allowed[key] {
			writeError(w, r, http.StatusBadRequest, "unsupported news board parameter")
			return
		}
		if len(values[key]) != 1 {
			writeError(w, r, http.StatusBadRequest, "news board parameters must appear once")
			return
		}
	}
	sector := oneValue(values, "sector")
	if len(sector) != len("BK0000") || !strings.HasPrefix(sector, "BK") || !digits(sector[2:]) {
		writeError(w, r, http.StatusBadRequest, "one BK sector code is required")
		return
	}
	kind := oneValue(values, "kind")
	if kind != "" && kind != "industry" && kind != "concept" {
		writeError(w, r, http.StatusBadRequest, "kind must be industry or concept")
		return
	}
	sortBy := oneValue(values, "sort")
	if sortBy == "" {
		sortBy = "net"
	}
	if sortBy != "net" && sortBy != "positive" && sortBy != "negative" {
		writeError(w, r, http.StatusBadRequest, "sort must be net, positive or negative")
		return
	}
	query := strings.TrimSpace(oneValue(values, "query"))
	if len([]rune(query)) > 40 {
		writeError(w, r, http.StatusBadRequest, "query is too long")
		return
	}
	offset, err := optionalInt(values, "offset", 0, 0, 1_000_000)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "offset must be a non-negative integer")
		return
	}
	limit, err := optionalInt(values, "limit", 50, 1, 200)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "limit must be between 1 and 200")
		return
	}
	db, err := h.openNews()
	if err != nil {
		h.newsError(w, r, r.Context(), err)
		return
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()
	page, err := db.LoadBoardPage(ctx, sector, kind, sortBy, query, offset, limit)
	if err != nil {
		h.newsError(w, r, ctx, err)
		return
	}
	writeJSON(w, r, http.StatusOK, page)
}

func (h *handler) serveNewsStock(w http.ResponseWriter, r *http.Request) {
	values, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		writeError(w, r, http.StatusBadRequest, "invalid news stock query")
		return
	}
	for key := range values {
		if key != "code" && key != "k" {
			writeError(w, r, http.StatusBadRequest, "unsupported news stock parameter")
			return
		}
		if len(values[key]) != 1 {
			writeError(w, r, http.StatusBadRequest, "news stock parameters must appear once")
			return
		}
	}
	code := oneValue(values, "code")
	if !config.ValidCode(code) {
		writeError(w, r, http.StatusBadRequest, "one valid stock code is required")
		return
	}
	k := 5
	if raw := oneValue(values, "k"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || (parsed != 3 && parsed != 5 && parsed != 10) {
			writeError(w, r, http.StatusBadRequest, "k must be 3, 5 or 10")
			return
		}
		k = parsed
	}
	db, err := h.openNews()
	if err != nil {
		h.newsError(w, r, r.Context(), err)
		return
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()
	detail, err := db.LoadStockDetail(ctx, code, k, h.config.News.HistoryDays)
	if err != nil {
		h.newsError(w, r, ctx, err)
		return
	}
	writeJSON(w, r, http.StatusOK, detail)
}

func (h *handler) serveNewsStatus(w http.ResponseWriter, r *http.Request) {
	if r.URL.RawQuery != "" {
		writeError(w, r, http.StatusBadRequest, "news status does not accept query parameters")
		return
	}
	db, err := h.openNews()
	if err != nil {
		h.newsError(w, r, r.Context(), err)
		return
	}
	defer db.Close()
	ctx, cancel := context.WithTimeout(r.Context(), requestTimeout)
	defer cancel()
	status, err := db.LoadStatus(ctx)
	if err != nil {
		h.newsError(w, r, ctx, err)
		return
	}
	writeJSON(w, r, http.StatusOK, status)
}

func oneValue(values url.Values, key string) string {
	items := values[key]
	if len(items) == 0 {
		return ""
	}
	if len(items) != 1 {
		return ""
	}
	return items[0]
}

func optionalInt(values url.Values, key string, fallback, minimum, maximum int) (int, error) {
	raw := oneValue(values, key)
	if raw == "" {
		return fallback, nil
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < minimum || value > maximum {
		return 0, errors.New("invalid integer parameter")
	}
	return value, nil
}

func digits(value string) bool {
	if value == "" {
		return false
	}
	for _, character := range value {
		if character < '0' || character > '9' {
			return false
		}
	}
	return true
}
