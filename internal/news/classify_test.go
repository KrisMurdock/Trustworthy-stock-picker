package news

import (
	"math"
	"testing"
	"time"
)

func TestRuleSignalClassifiesPositiveAndNegative(t *testing.T) {
	now := time.Date(2026, 12, 10, 16, 0, 0, 0, time.FixedZone("CST", 8*60*60))
	stock := Stock{Code: "sh600000", Name: "浦发银行"}
	positive := RuleSignal(stock, Document{Kind: KindAnnouncement, Title: "浦发银行中标5亿元订单，业绩预增", Summary: "公司公告中标", PublishedAt: now.Add(-time.Hour)}, now, 36)
	if positive.Polarity != PolarityPositive || positive.EventType != "earnings" || positive.Score <= 0 {
		t.Fatalf("positive signal = %+v", positive)
	}
	negative := RuleSignal(stock, Document{Kind: KindAnnouncement, Title: "浦发银行收到证监会立案告知书", Summary: "涉嫌信息披露违规", PublishedAt: now.Add(-time.Hour)}, now, 36)
	if negative.Polarity != PolarityNegative || negative.EventType != "regulatory" || negative.Score <= 0 {
		t.Fatalf("negative signal = %+v", negative)
	}
	mixed := RuleSignal(stock, Document{Kind: KindNews, Title: "中标订单但股东减持", PublishedAt: now.Add(-time.Hour)}, now, 36)
	if mixed.Polarity != PolarityUncertain {
		t.Fatalf("mixed signal = %+v", mixed)
	}
}

func TestAggregateCandidatesKeepsSeparateTopK(t *testing.T) {
	candidates := []Candidate{
		{Signal: Signal{Polarity: PolarityPositive, Score: 0.9, Summary: "p1"}},
		{Signal: Signal{Polarity: PolarityPositive, Score: 0.8, Summary: "p2"}},
		{Signal: Signal{Polarity: PolarityPositive, Score: 0.7, Summary: "p3"}},
		{Signal: Signal{Polarity: PolarityPositive, Score: 0.6, Summary: "p4"}},
		{Signal: Signal{Polarity: PolarityNegative, Score: 0.5, Summary: "n1"}},
	}
	aggregate := AggregateCandidates(candidates, 3)
	if aggregate.PositiveCount != 4 || aggregate.NegativeCount != 1 {
		t.Fatalf("counts = %+v", aggregate)
	}
	if wanted := 0.9 + 0.8 + 0.7; math.Abs(aggregate.PositiveScore-wanted) > 1e-9 {
		t.Fatalf("positive score = %v, want %v", aggregate.PositiveScore, wanted)
	}
	if aggregate.PreviewPositive == nil || aggregate.PreviewPositive.Signal.Summary != "p1" {
		t.Fatalf("preview positive = %+v", aggregate.PreviewPositive)
	}
	if aggregate.PreviewNegative == nil || aggregate.PreviewNegative.Signal.Summary != "n1" {
		t.Fatalf("preview negative = %+v", aggregate.PreviewNegative)
	}
}

func TestNormalizeAndEvidence(t *testing.T) {
	if got := NormalizeText("  <b>公司</b>&nbsp;公告\n中标  "); got != "公司 公告 中标" {
		t.Fatalf("normalize = %q", got)
	}
	if !evidenceSupported("浦发银行中标5亿元订单，业绩预增", "中标5亿元订单") {
		t.Fatal("expected supported evidence")
	}
	if evidenceSupported("浦发银行中标5亿元订单", "公司即将重组并注入资产") {
		t.Fatal("unexpected unsupported evidence")
	}
}
