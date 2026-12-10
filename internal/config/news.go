package config

import (
	"errors"
	"time"
)

// News configures the independent stock-news domain. It deliberately has its
// own endpoints, pacing and limits so a failing news source cannot affect the
// market synchronization pipeline.
type News struct {
	Enabled               bool    `yaml:"enabled"`
	RequestInterval       string  `yaml:"request_interval"`
	Workers               int     `yaml:"workers"`
	Timeout               string  `yaml:"timeout"`
	HistoryDays           int     `yaml:"history_days"`
	RetentionDays         int     `yaml:"retention_days"`
	MaxArticlesPerStock   int     `yaml:"max_articles_per_stock"`
	LLMPerStock           int     `yaml:"llm_per_stock"`
	LLMEnabled            bool    `yaml:"llm_enabled"`
	LLMMinScore           float64 `yaml:"llm_min_score"`
	LLMMaxCallsPerRun     int     `yaml:"llm_max_calls_per_run"`
	SectorRefreshHours    int     `yaml:"sector_refresh_hours"`
	ScoreHalfLifeHours    float64 `yaml:"score_half_life_hours"`
	UniverseEndpoint      string  `yaml:"universe_endpoint"`
	UniverseCountEndpoint string  `yaml:"universe_count_endpoint"`
	BoardEndpoint         string  `yaml:"board_endpoint"`
	TencentEndpoint       string  `yaml:"tencent_endpoint"`
}

func DefaultNews() News {
	return News{
		Enabled:               true,
		RequestInterval:       "350ms",
		Workers:               4,
		Timeout:               "10s",
		HistoryDays:           30,
		RetentionDays:         180,
		MaxArticlesPerStock:   100,
		LLMPerStock:           12,
		LLMEnabled:            true,
		LLMMinScore:           0.18,
		LLMMaxCallsPerRun:     80,
		SectorRefreshHours:    168,
		ScoreHalfLifeHours:    36,
		UniverseEndpoint:      "https://vip.stock.finance.sina.com.cn/quotes_service/api/json_v2.php/Market_Center.getHQNodeData",
		UniverseCountEndpoint: "https://vip.stock.finance.sina.com.cn/quotes_service/api/json_v2.php/Market_Center.getHQNodeStockCount",
		BoardEndpoint:         "https://push2.eastmoney.com/api/qt/clist/get",
		TencentEndpoint:       "https://proxy.finance.qq.com/ifzqgtimg/appstock/news/info/search",
	}
}

func (n News) Validate() error {
	if !n.Enabled {
		return nil
	}
	for _, endpoint := range []struct {
		name, value string
	}{
		{"news.universe_endpoint", n.UniverseEndpoint},
		{"news.universe_count_endpoint", n.UniverseCountEndpoint},
		{"news.board_endpoint", n.BoardEndpoint},
		{"news.tencent_endpoint", n.TencentEndpoint},
	} {
		if !validMarketEndpoint(endpoint.value) {
			return errors.New(endpoint.name + " requires HTTPS or loopback HTTP, without credentials or query parameters")
		}
	}
	interval, err := time.ParseDuration(n.RequestInterval)
	if err != nil || interval < 350*time.Millisecond || interval > time.Minute {
		return errors.New("news.request_interval must be between 350ms and 1m")
	}
	timeout, err := time.ParseDuration(n.Timeout)
	if err != nil || timeout < time.Second || timeout > time.Minute {
		return errors.New("news.timeout must be between 1s and 1m")
	}
	if n.Workers < 1 || n.Workers > 16 {
		return errors.New("news.workers must be between 1 and 16")
	}
	if n.HistoryDays < 1 || n.HistoryDays > 730 {
		return errors.New("news.history_days must be between 1 and 730")
	}
	if n.RetentionDays < n.HistoryDays || n.RetentionDays > 3650 {
		return errors.New("news.retention_days must be between news.history_days and 3650")
	}
	if n.MaxArticlesPerStock < 10 || n.MaxArticlesPerStock > 200 {
		return errors.New("news.max_articles_per_stock must be between 10 and 200")
	}
	if n.LLMPerStock < 1 || n.LLMPerStock > n.MaxArticlesPerStock {
		return errors.New("news.llm_per_stock must be between 1 and max_articles_per_stock")
	}
	if n.LLMMinScore < 0 || n.LLMMinScore > 1 {
		return errors.New("news.llm_min_score must be between 0 and 1")
	}
	if n.LLMMaxCallsPerRun < 0 || n.LLMMaxCallsPerRun > 10000 {
		return errors.New("news.llm_max_calls_per_run must be between 0 and 10000")
	}
	if n.SectorRefreshHours < 1 || n.SectorRefreshHours > 24*30 {
		return errors.New("news.sector_refresh_hours must be between 1 and 720")
	}
	if n.ScoreHalfLifeHours < 1 || n.ScoreHalfLifeHours > 24*30 {
		return errors.New("news.score_half_life_hours must be between 1 and 720")
	}
	return nil
}
