package news

import (
	"crypto/sha256"
	"encoding/hex"
	"html"
	"math"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"
)

var (
	htmlTagPattern = regexp.MustCompile(`<[^>]{0,200}>`)
	spacePattern   = regexp.MustCompile(`\s+`)
)

type keywordRule struct {
	Event string
	Words []string
	Boost float64
}

var positiveRules = []keywordRule{
	{Event: "earnings", Words: []string{"预增", "扭亏", "净利润增长", "业绩增长", "业绩超预期", "营收增长"}, Boost: 1.3},
	{Event: "buyback", Words: []string{"回购", "增持", "员工持股", "股权激励"}, Boost: 1.15},
	{Event: "order", Words: []string{"中标", "订单", "签订合同", "战略合作", "框架协议", "大单"}, Boost: 1.2},
	{Event: "dividend", Words: []string{"分红", "派息", "高送转", "现金分红"}, Boost: 1.0},
	{Event: "approval", Words: []string{"获批", "核准", "注册生效", "临床进展", "研发成功", "专利"}, Boost: 1.1},
	{Event: "restructuring", Words: []string{"重组", "收购", "资产注入", "控制权变更", "借壳"}, Boost: 1.2},
	{Event: "policy", Words: []string{"政策支持", "补贴", "纳入试点", "规划出台", "降准", "降息"}, Boost: 1.05},
	{Event: "price", Words: []string{"提价", "涨价", "涨价函", "产品价格上涨"}, Boost: 1.0},
	{Event: "market", Words: []string{"涨停", "大涨", "创新高", "主力净流入", "融资净买入", "机构调研"}, Boost: 0.8},
}

var negativeRules = []keywordRule{
	{Event: "earnings", Words: []string{"预亏", "亏损", "净利润下降", "业绩下滑", "营收下降", "计提减值", "商誉减值"}, Boost: 1.3},
	{Event: "shareholder", Words: []string{"减持", "清仓减持", "质押", "冻结", "平仓风险"}, Boost: 1.2},
	{Event: "regulatory", Words: []string{"立案", "调查", "处罚", "监管函", "关注函", "问询函", "警示函", "违规", "虚假陈述"}, Boost: 1.35},
	{Event: "legal", Words: []string{"诉讼", "仲裁", "被执行", "失信", "破产", "清算"}, Boost: 1.2},
	{Event: "risk", Words: []string{"风险提示", "退市", "终止上市", "停牌", "违约", "爆雷", "冻结", "担保逾期"}, Boost: 1.25},
	{Event: "deal", Words: []string{"终止", "失败", "取消", "撤回", "未获通过"}, Boost: 1.0},
	{Event: "price", Words: []string{"跌停", "大跌", "暴跌", "创新低", "主力净流出", "融资净卖出"}, Boost: 0.85},
	{Event: "policy", Words: []string{"反垄断", "调查措施", "关税", "制裁", "出口管制"}, Boost: 1.05},
}

func NormalizeText(value string) string {
	value = html.UnescapeString(value)
	value = htmlTagPattern.ReplaceAllString(value, " ")
	value = strings.Map(func(r rune) rune {
		switch r {
		case '\u200b', '\u200c', '\u200d', '\ufeff', '\u00a0':
			return ' '
		}
		if unicode.IsSpace(r) {
			return ' '
		}
		return r
	}, value)
	return strings.TrimSpace(spacePattern.ReplaceAllString(value, " "))
}

func ContentHash(title, summary string) string {
	normalized := strings.ToLower(NormalizeText(title) + "\n" + NormalizeText(summary))
	sum := sha256.Sum256([]byte(normalized))
	return hex.EncodeToString(sum[:])
}

func HasExplicitStock(stock Stock, text string) bool {
	text = strings.ToLower(NormalizeText(text))
	return strings.Contains(text, strings.ToLower(stock.Code)) || (stock.Name != "" && strings.Contains(text, strings.ToLower(stock.Name)))
}

func ruleMatches(rules []keywordRule, text string) (string, int, float64) {
	event := ""
	count := 0
	boost := 0.0
	for _, rule := range rules {
		for _, word := range rule.Words {
			if strings.Contains(text, word) {
				count++
				boost += rule.Boost
				if event == "" {
					event = rule.Event
				}
			}
		}
	}
	return event, count, boost
}

func SourceWeight(document Document) float64 {
	switch document.Kind {
	case KindAnnouncement:
		return 1.0
	case KindResearch:
		return 0.85
	default:
		switch {
		case strings.Contains(document.Publisher, "公告"), strings.Contains(document.Publisher, "交易所"):
			return 0.95
		case strings.Contains(document.Publisher, "证券"), strings.Contains(document.Publisher, "研究"):
			return 0.85
		default:
			return 0.75
		}
	}
}

func RecencyFactor(published, now time.Time, halfLifeHours float64) float64 {
	if halfLifeHours <= 0 {
		halfLifeHours = 36
	}
	age := now.Sub(published).Hours()
	if math.IsNaN(age) || age < 0 {
		age = 0
	}
	return math.Pow(0.5, age/halfLifeHours)
}

func Score(materiality int, confidence, sourceWeight, recency float64) float64 {
	if materiality < 0 {
		materiality = 0
	}
	if materiality > 100 {
		materiality = 100
	}
	if confidence < 0 {
		confidence = 0
	}
	if confidence > 1 {
		confidence = 1
	}
	if sourceWeight < 0 {
		sourceWeight = 0
	}
	if sourceWeight > 1 {
		sourceWeight = 1
	}
	if recency < 0 {
		recency = 0
	}
	if recency > 1 {
		recency = 1
	}
	return float64(materiality) / 100 * confidence * sourceWeight * recency
}

// RuleSignal is the deterministic fallback and the prefilter used before any
// model call. It intentionally keeps the evidence to an exact title or snippet
// so later validation can prove that a generated summary cites input text.
func RuleSignal(stock Stock, document Document, now time.Time, halfLifeHours float64) Signal {
	title := NormalizeText(document.Title)
	summary := NormalizeText(document.Summary)
	text := title + "\n" + summary
	positiveEvent, positiveCount, positiveBoost := ruleMatches(positiveRules, text)
	negativeEvent, negativeCount, negativeBoost := ruleMatches(negativeRules, text)
	polarity := PolarityNeutral
	event := ""
	confidence := 0.45
	materiality := 25
	switch {
	case positiveCount == 0 && negativeCount == 0:
		confidence = 0.5
		materiality = 20
	case positiveCount > 0 && negativeCount > 0 && math.Min(positiveBoost, negativeBoost) >= 0.5*math.Max(positiveBoost, negativeBoost):
		// Both sides carry comparable evidence. Treat the document as mixed
		// instead of letting repeated positive wording drown out one strong
		// negative event (or the reverse).
		polarity = PolarityUncertain
		event = positiveEvent
		if negativeBoost > positiveBoost {
			event = negativeEvent
		}
		confidence = 0.4
		materiality = 35
	case positiveBoost > negativeBoost*1.15:
		polarity = PolarityPositive
		event = positiveEvent
		confidence = 0.5 + math.Min(0.4, float64(positiveCount)*0.1)
		materiality = 30 + int(math.Min(55, positiveBoost*18))
	case negativeBoost > positiveBoost*1.15:
		polarity = PolarityNegative
		event = negativeEvent
		confidence = 0.5 + math.Min(0.4, float64(negativeCount)*0.1)
		materiality = 30 + int(math.Min(55, negativeBoost*18))
	default:
		polarity = PolarityUncertain
		event = positiveEvent
		if event == "" {
			event = negativeEvent
		}
		confidence = 0.4
		materiality = 35
	}
	if HasExplicitStock(stock, text) {
		confidence = math.Min(0.98, confidence+0.1)
		materiality += 5
	}
	if document.Kind == KindAnnouncement {
		confidence = math.Min(0.98, confidence+0.05)
		materiality += 10
	}
	if strings.Contains(title, stock.Name) || strings.Contains(title, stock.Code) {
		materiality += 5
	}
	if materiality > 100 {
		materiality = 100
	}
	evidence := title
	if summary != "" {
		evidence = title + " " + summary
	}
	evidence = clipRunes(evidence, 240)
	recency := RecencyFactor(document.PublishedAt, now, halfLifeHours)
	return Signal{
		Polarity:    polarity,
		EventType:   event,
		Materiality: materiality,
		Confidence:  confidence,
		Score:       Score(materiality, confidence, SourceWeight(document), recency),
		Summary:     clipRunes(title, 160),
		Evidence:    evidence,
		Model:       "rules",
	}
}

func clipRunes(value string, max int) string {
	if max <= 0 {
		return ""
	}
	runes := []rune(strings.TrimSpace(value))
	if len(runes) <= max {
		return string(runes)
	}
	return string(runes[:max])
}

func AggregateCandidates(candidates []Candidate, topN int) Aggregate {
	if topN <= 0 {
		topN = 3
	}
	aggregate := Aggregate{}
	positive := make([]Candidate, 0)
	negative := make([]Candidate, 0)
	for _, candidate := range dedupeCandidates(candidates) {
		switch candidate.Signal.Polarity {
		case PolarityPositive:
			positive = append(positive, candidate)
		case PolarityNegative:
			negative = append(negative, candidate)
		}
	}
	sort.SliceStable(positive, func(i, j int) bool {
		if positive[i].Signal.Score != positive[j].Signal.Score {
			return positive[i].Signal.Score > positive[j].Signal.Score
		}
		return positive[i].PublishedAt.After(positive[j].PublishedAt)
	})
	sort.SliceStable(negative, func(i, j int) bool {
		if negative[i].Signal.Score != negative[j].Signal.Score {
			return negative[i].Signal.Score > negative[j].Signal.Score
		}
		return negative[i].PublishedAt.After(negative[j].PublishedAt)
	})
	aggregate.PositiveCount = len(positive)
	aggregate.NegativeCount = len(negative)
	for i := 0; i < len(positive) && i < topN; i++ {
		aggregate.PositiveScore += positive[i].Signal.Score
	}
	for i := 0; i < len(negative) && i < topN; i++ {
		aggregate.NegativeScore += negative[i].Signal.Score
	}
	aggregate.NetScore = aggregate.PositiveScore - aggregate.NegativeScore
	if len(positive) > 0 {
		aggregate.PreviewPositive = &positive[0]
		aggregate.PositiveSummary = positive[0].Signal.Summary
	}
	if len(negative) > 0 {
		aggregate.PreviewNegative = &negative[0]
		aggregate.NegativeSummary = negative[0].Signal.Summary
	}
	return aggregate
}

// dedupeCandidates keeps one copy of an identical event. Feeds frequently
// republish the same announcement under multiple article ids; counting those
// copies would inflate the score far beyond their real information value.
func dedupeCandidates(candidates []Candidate) []Candidate {
	out := make([]Candidate, 0, len(candidates))
	index := map[string]int{}
	for i, candidate := range candidates {
		key := candidate.ContentHash
		if key == "" {
			if candidate.ArticleID != 0 {
				key = "article:" + strconv.FormatInt(candidate.ArticleID, 10)
			} else {
				key = "row:" + strconv.Itoa(i)
			}
		}
		if at, ok := index[key]; ok {
			if candidate.Signal.Score > out[at].Signal.Score {
				out[at] = candidate
			}
			continue
		}
		index[key] = len(out)
		out = append(out, candidate)
	}
	return out
}
