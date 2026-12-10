package news

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/config"
)

const (
	sectorPageSize = 100
	sectorMaxBody  = 8 << 20
)

// SectorSource discovers Eastmoney industry and concept boards and their
// constituent stocks. Board membership is a current vendor snapshot, not a
// point-in-time historical classification.
type SectorSource struct {
	http     *http.Client
	endpoint string
	pacer    pacer
}

func NewSectorSource(endpoint string, timeout, interval time.Duration) *SectorSource {
	return &SectorSource{http: newHTTPClient(timeout), endpoint: strings.TrimSpace(endpoint), pacer: pacer{interval: interval}}
}

func (s *SectorSource) Close() {
	if s != nil && s.http != nil {
		s.http.CloseIdleConnections()
	}
}

type eastmoneyEnvelope struct {
	RC   *int `json:"rc"`
	Data *struct {
		Total *int            `json:"total"`
		Diff  json.RawMessage `json:"diff"`
	} `json:"data"`
}

type eastmoneyBoard struct {
	Code string `json:"f12"`
	Name string `json:"f14"`
}

type eastmoneyMember struct {
	Code   string `json:"f12"`
	Market int    `json:"f13"`
	Name   string `json:"f14"`
}

func (s *SectorSource) List(ctx context.Context) ([]Sector, error) {
	if s == nil || s.http == nil || s.endpoint == "" {
		return nil, errors.New("sector source is not configured")
	}
	merged := map[string]Sector{}
	for _, definition := range []struct {
		kind string
		fs   string
	}{
		{kind: "industry", fs: "m:90+t:2"},
		{kind: "concept", fs: "m:90+t:3"},
	} {
		total := 0
		for page := 1; ; page++ {
			raw, count, err := s.page(ctx, definition.fs, page)
			if err != nil {
				return nil, err
			}
			if page == 1 {
				total = count
				if total < 1 || total > 5000 {
					return nil, errors.New("sector list returned an invalid total")
				}
			}
			if len(raw) == 0 {
				break
			}
			for _, item := range raw {
				code := strings.TrimSpace(item.Code)
				name := NormalizeText(item.Name)
				if !strings.HasPrefix(code, "BK") || len(code) != 6 || name == "" {
					return nil, errors.New("sector list contained an invalid board")
				}
				existing, ok := merged[code]
				if !ok {
					merged[code] = Sector{Code: code, Name: name, Kind: definition.kind, Source: "eastmoney"}
					continue
				}
				if !hasKind(existing.Kind, definition.kind) {
					existing.Kind += "," + definition.kind
					merged[code] = existing
				}
			}
			if page*sectorPageSize >= total {
				break
			}
		}
	}
	if len(merged) == 0 {
		return nil, errors.New("sector list returned no boards")
	}
	out := make([]Sector, 0, len(merged))
	for _, sector := range merged {
		out = append(out, sector)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Code < out[j].Code })
	return out, nil
}

func (s *SectorSource) page(ctx context.Context, fs string, page int) ([]eastmoneyBoard, int, error) {
	u, err := url.Parse(s.endpoint)
	if err != nil {
		return nil, 0, errors.New("invalid sector endpoint")
	}
	q := u.Query()
	q.Set("pn", strconv.Itoa(page))
	q.Set("pz", strconv.Itoa(sectorPageSize))
	q.Set("po", "1")
	q.Set("np", "1")
	q.Set("fltt", "2")
	q.Set("invt", "2")
	q.Set("fid", "f3")
	q.Set("fs", fs)
	q.Set("fields", "f12,f14")
	u.RawQuery = q.Encode()
	var envelope eastmoneyEnvelope
	if err := s.getJSON(ctx, u.String(), &envelope); err != nil {
		return nil, 0, err
	}
	if envelope.RC == nil || *envelope.RC != 0 || envelope.Data == nil || envelope.Data.Total == nil {
		return nil, 0, errors.New("sector list returned an invalid envelope")
	}
	var rows []eastmoneyBoard
	if len(envelope.Data.Diff) > 0 && string(envelope.Data.Diff) != "null" {
		if err := json.Unmarshal(envelope.Data.Diff, &rows); err != nil {
			return nil, 0, errors.New("sector list returned invalid rows")
		}
	}
	return rows, *envelope.Data.Total, nil
}

func (s *SectorSource) Members(ctx context.Context, sector Sector) ([]string, error) {
	if s == nil || s.http == nil || s.endpoint == "" {
		return nil, errors.New("sector source is not configured")
	}
	if !strings.HasPrefix(sector.Code, "BK") || len(sector.Code) != 6 {
		return nil, errors.New("invalid sector code")
	}
	out := map[string]bool{}
	total := 0
	for page := 1; ; page++ {
		u, err := url.Parse(s.endpoint)
		if err != nil {
			return nil, errors.New("invalid sector endpoint")
		}
		q := u.Query()
		q.Set("pn", strconv.Itoa(page))
		q.Set("pz", strconv.Itoa(sectorPageSize))
		q.Set("po", "1")
		q.Set("np", "1")
		q.Set("fltt", "2")
		q.Set("invt", "2")
		q.Set("fid", "f3")
		q.Set("fs", "b:"+sector.Code)
		q.Set("fields", "f12,f13,f14")
		u.RawQuery = q.Encode()
		var envelope eastmoneyEnvelope
		if err := s.getJSON(ctx, u.String(), &envelope); err != nil {
			return nil, err
		}
		if envelope.RC == nil || *envelope.RC != 0 || envelope.Data == nil || envelope.Data.Total == nil {
			return nil, errors.New("sector members returned an invalid envelope")
		}
		if page == 1 {
			total = *envelope.Data.Total
			if total < 0 || total > 10000 {
				return nil, errors.New("sector members returned an invalid total")
			}
			if total == 0 {
				return []string{}, nil
			}
		}
		var rows []eastmoneyMember
		if len(envelope.Data.Diff) > 0 && string(envelope.Data.Diff) != "null" {
			if err := json.Unmarshal(envelope.Data.Diff, &rows); err != nil {
				return nil, errors.New("sector members returned invalid rows")
			}
		}
		if len(rows) == 0 {
			break
		}
		for _, row := range rows {
			code := normalizeMemberCode(row.Code, row.Market)
			if code != "" {
				out[code] = true
			}
		}
		if page*sectorPageSize >= total {
			break
		}
	}
	codes := make([]string, 0, len(out))
	for code := range out {
		codes = append(codes, code)
	}
	sort.Strings(codes)
	return codes, nil
}

func (s *SectorSource) getJSON(ctx context.Context, endpoint string, target any) error {
	var lastErr error
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			timer := time.NewTimer(300 * time.Millisecond)
			select {
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			case <-timer.C:
			}
		}
		if err := s.pacer.wait(ctx); err != nil {
			return err
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
		if err != nil {
			return err
		}
		req.Header.Set("User-Agent", "Mozilla/5.0 stock-watcher/1.0")
		req.Header.Set("Referer", "https://quote.eastmoney.com/")
		resp, err := s.http.Do(req)
		if err != nil {
			if ctx.Err() != nil {
				return ctx.Err()
			}
			lastErr = err
			continue
		}
		raw, readErr := readLimitedBody(resp.Body, sectorMaxBody)
		resp.Body.Close()
		if readErr != nil {
			lastErr = readErr
			continue
		}
		if resp.StatusCode == http.StatusTooManyRequests || resp.StatusCode >= 500 {
			lastErr = fmt.Errorf("sector endpoint returned HTTP %d", resp.StatusCode)
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			return fmt.Errorf("sector endpoint returned HTTP %d", resp.StatusCode)
		}
		if err := json.Unmarshal(raw, target); err != nil {
			return errors.New("invalid sector response")
		}
		return nil
	}
	if lastErr == nil {
		lastErr = errors.New("sector request failed")
	}
	return lastErr
}

func hasKind(kinds, want string) bool {
	for _, kind := range strings.Split(kinds, ",") {
		if strings.TrimSpace(kind) == want {
			return true
		}
	}
	return false
}

func normalizeMemberCode(code string, market int) string {
	code = strings.TrimSpace(code)
	if len(code) != 6 || !config.ValidCode("sh"+code) && !config.ValidCode("sz"+code) {
		return ""
	}
	prefix := ""
	switch market {
	case 1:
		prefix = "sh"
	case 0:
		prefix = "sz"
	}
	if prefix == "" {
		switch {
		case strings.HasPrefix(code, "6"):
			prefix = "sh"
		case strings.HasPrefix(code, "0"), strings.HasPrefix(code, "2"), strings.HasPrefix(code, "3"):
			prefix = "sz"
		}
	}
	if prefix == "sh" && !strings.HasPrefix(code, "60") && !strings.HasPrefix(code, "68") {
		return ""
	}
	if prefix == "sz" && !strings.HasPrefix(code, "00") && !strings.HasPrefix(code, "30") {
		return ""
	}
	if prefix == "" {
		return ""
	}
	return prefix + code
}
