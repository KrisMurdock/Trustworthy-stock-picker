package news

import (
	"testing"
	"time"
)

func TestValidateLLMOutputRejectsUnknownArticleAndUnsupportedEvidence(t *testing.T) {
	stock := Stock{Code: "sh600000"}
	articles := map[int64]Candidate{1: {ArticleID: 1, Title: "浦发银行中标5亿元订单", Summary: "公司公告"}}
	valid := LLMOutput{SchemaVersion: 1, StockCode: stock.Code, Articles: []LLMArticle{{ArticleID: 1, Polarity: PolarityPositive, Materiality: 80, Confidence: 0.9, Summary: "中标大单", Evidence: "中标5亿元订单"}}}
	if err := validateLLMOutput(valid, stock, articles); err != nil {
		t.Fatalf("valid output rejected: %v", err)
	}
	unknown := valid
	unknown.Articles = []LLMArticle{{ArticleID: 2, Polarity: PolarityPositive, Materiality: 80, Confidence: 0.9, Summary: "x", Evidence: "中标5亿元订单"}}
	if err := validateLLMOutput(unknown, stock, articles); err == nil {
		t.Fatal("unknown article accepted")
	}
	unsupported := valid
	unsupported.Articles = []LLMArticle{{ArticleID: 1, Polarity: PolarityPositive, Materiality: 80, Confidence: 0.9, Summary: "x", Evidence: "公司即将被收购"}}
	if err := validateLLMOutput(unsupported, stock, articles); err == nil {
		t.Fatal("unsupported evidence accepted")
	}
}

func TestParseLLMOutputStripsFence(t *testing.T) {
	output, err := parseLLMOutput("```json\n{\"schema_version\":1,\"stock_code\":\"sh600000\",\"articles\":[]}\n```")
	if err != nil || output.StockCode != "sh600000" {
		t.Fatalf("output = %+v, err = %v", output, err)
	}
}

func TestCandidatesForLLMKeepsDirectionalUniqueDocuments(t *testing.T) {
	now := time.Date(2026, 12, 10, 15, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	stock := Stock{Code: "sh600000", Name: "浦发银行"}
	documents := []Document{
		{Source: "test", SourceID: "positive", Title: "浦发银行中标5亿元订单", PublishedAt: now.Add(-time.Hour)},
		{Source: "test", SourceID: "positive-duplicate", Title: "浦发银行中标5亿元订单", PublishedAt: now.Add(-time.Hour)},
		{Source: "test", SourceID: "negative", Title: "浦发银行收到监管问询函", PublishedAt: now.Add(-2 * time.Hour)},
		{Source: "test", SourceID: "neutral", Title: "浦发银行发布日常公告", PublishedAt: now.Add(-3 * time.Hour)},
	}
	ids := map[string]int64{}
	for index, document := range documents {
		ids[articleKey(document.Source, document.SourceID)] = int64(index + 1)
	}
	candidates := candidatesForLLM(stock, documents, ids, now, 36)
	if len(candidates) != 2 {
		t.Fatalf("candidates = %+v, want two directional unique documents", candidates)
	}
	if candidates[0].Signal.Polarity != PolarityPositive || candidates[1].Signal.Polarity != PolarityNegative {
		t.Fatalf("candidate polarity = %s, %s", candidates[0].Signal.Polarity, candidates[1].Signal.Polarity)
	}
	if candidates[0].Signal.Score < candidates[1].Signal.Score {
		t.Fatal("candidates are not sorted by descending score")
	}
}

func TestLLMCandidateThresholdAndRunBudget(t *testing.T) {
	candidates := []Candidate{{Signal: Signal{Score: 0.2}}, {Signal: Signal{Score: 0.19}}}
	if got := llmCandidatesAboveScore(candidates, 0.2); len(got) != 2 {
		t.Fatalf("threshold kept %d candidates, want 2", len(got))
	}
	if got := llmCandidatesAboveScore(candidates, 0.21); got != nil {
		t.Fatalf("threshold kept %d candidates, want none", len(got))
	}

	syncer := &Syncer{llmBudget: 2}
	if !syncer.takeLLMBudget() || !syncer.takeLLMBudget() {
		t.Fatal("budget rejected a call within the configured limit")
	}
	if syncer.takeLLMBudget() {
		t.Fatal("budget accepted a call after the configured limit")
	}
}
