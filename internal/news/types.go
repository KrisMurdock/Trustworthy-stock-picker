// Package news ingests public stock news and announcements, links them to the
// local stock universe, tags them, and prepares deterministic rankings for the
// read-only dashboard. Language-model output is optional and always validated
// against the ingested evidence before it can affect a ranking.
package news

import (
	"context"
	"time"
)

const Version = 1

const (
	PolarityPositive  = "positive"
	PolarityNegative  = "negative"
	PolarityNeutral   = "neutral"
	PolarityUncertain = "uncertain"
)

const (
	KindNews         = "news"
	KindAnnouncement = "announcement"
	KindResearch     = "research"
)

type Stock struct {
	Code     string
	Name     string
	Exchange string
}

type Sector struct {
	Code   string
	Name   string
	Kind   string
	Source string
}

type SectorMember struct {
	StockCode  string
	SectorCode string
	Primary    bool
}

type Document struct {
	Source      string
	SourceID    string
	Kind        string
	Title       string
	Summary     string
	URL         string
	Publisher   string
	PublishedAt time.Time
	Payload     string
}

type Signal struct {
	Polarity      string
	EventType     string
	Materiality   int
	Confidence    float64
	Score         float64
	Summary       string
	Evidence      string
	Model         string
	PromptVersion string
}

type Candidate struct {
	ArticleID   int64
	ContentHash string
	Source      string
	SourceID    string
	Title       string
	Summary     string
	URL         string
	Publisher   string
	PublishedAt time.Time
	Signal      Signal
}

type Aggregate struct {
	PositiveScore   float64
	NegativeScore   float64
	NetScore        float64
	PositiveCount   int
	NegativeCount   int
	PreviewPositive *Candidate
	PreviewNegative *Candidate
	PositiveSummary string
	NegativeSummary string
	RiskNotes       string
	LLMStatus       string
}

type Source interface {
	Name() string
	Fetch(context.Context, Stock, string, int) ([]Document, error)
}

type SyncOptions struct {
	Codes       []string
	Workers     int
	RefreshMeta bool
	Full        bool
	Limit       int
}

type SyncError struct {
	Code   string `json:"code,omitempty"`
	Name   string `json:"name,omitempty"`
	Source string `json:"source,omitempty"`
	Reason string `json:"reason"`
}

type SyncResult struct {
	Version    int         `json:"schema_version"`
	AsOf       string      `json:"as_of"`
	StartedAt  time.Time   `json:"started_at"`
	FinishedAt time.Time   `json:"finished_at"`
	Status     string      `json:"status"`
	Stocks     int         `json:"stocks"`
	Sectors    int         `json:"sectors"`
	Fetched    int         `json:"fetched"`
	Signals    int         `json:"signals"`
	LLMCalls   int         `json:"llm_calls"`
	Failed     int         `json:"failed"`
	Errors     []SyncError `json:"errors,omitempty"`
}
