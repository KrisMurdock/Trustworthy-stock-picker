package news

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/KrisMurdock/Trustworthy-stock-picker/internal/llm"
)

const (
	PromptVersion = "news-v1"
	maxLLMInput   = 20
)

var ErrLLMNotConfigured = errors.New("news llm is not configured")

type LLMCache interface {
	LoadLLMCache(context.Context, string) (string, bool, error)
	SaveLLMCache(context.Context, string, string, string, string, int, int) error
}

type LLMOverall struct {
	PositiveSummary string  `json:"positive_summary"`
	NegativeSummary string  `json:"negative_summary"`
	RiskNotes       string  `json:"risk_notes"`
	Confidence      float64 `json:"confidence"`
}

type LLMArticle struct {
	ArticleID   int64   `json:"article_id"`
	Polarity    string  `json:"polarity"`
	EventType   string  `json:"event_type"`
	Materiality int     `json:"materiality"`
	Confidence  float64 `json:"confidence"`
	Summary     string  `json:"summary"`
	Evidence    string  `json:"evidence"`
	TimeHorizon string  `json:"time_horizon"`
}

type LLMOutput struct {
	SchemaVersion int          `json:"schema_version"`
	StockCode     string       `json:"stock_code"`
	Overall       LLMOverall   `json:"overall"`
	Articles      []LLMArticle `json:"articles"`
}

type Summarizer struct {
	client        *llm.Client
	model         string
	promptVersion string
	cache         LLMCache
	maxArticles   int
}

func NewSummarizer(client *llm.Client, model string, cache LLMCache, maxArticles int) *Summarizer {
	if maxArticles <= 0 || maxArticles > maxLLMInput {
		maxArticles = 12
	}
	return &Summarizer{client: client, model: strings.TrimSpace(model), promptVersion: PromptVersion, cache: cache, maxArticles: maxArticles}
}

func (s *Summarizer) Available() bool {
	return s != nil && s.client != nil && s.model != ""
}

type llmInputArticle struct {
	ArticleID   int64  `json:"article_id"`
	Kind        string `json:"kind,omitempty"`
	Source      string `json:"source"`
	Publisher   string `json:"publisher,omitempty"`
	PublishedAt string `json:"published_at"`
	Title       string `json:"title"`
	Summary     string `json:"summary,omitempty"`
}

type llmInput struct {
	Stock    Stock             `json:"stock"`
	Articles []llmInputArticle `json:"articles"`
}

func (s *Summarizer) Summarize(ctx context.Context, stock Stock, candidates []Candidate) (LLMOutput, error) {
	if !s.Available() {
		return LLMOutput{}, ErrLLMNotConfigured
	}
	if len(candidates) == 0 {
		return LLMOutput{SchemaVersion: 1, StockCode: stock.Code, Articles: []LLMArticle{}}, nil
	}
	if len(candidates) > s.maxArticles {
		candidates = candidates[:s.maxArticles]
	}
	input := llmInput{Stock: stock, Articles: make([]llmInputArticle, 0, len(candidates))}
	articleByID := map[int64]Candidate{}
	for _, candidate := range candidates {
		articleByID[candidate.ArticleID] = candidate
		input.Articles = append(input.Articles, llmInputArticle{
			ArticleID:   candidate.ArticleID,
			Source:      candidate.Source,
			Publisher:   candidate.Publisher,
			PublishedAt: candidate.PublishedAt.In(time.FixedZone("CST", 8*60*60)).Format("2006-01-02 15:04:05"),
			Title:       candidate.Title,
			Summary:     candidate.Summary,
		})
	}
	rawInput, err := json.Marshal(input)
	if err != nil {
		return LLMOutput{}, errors.New("cannot encode news llm input")
	}
	cacheKey := llmCacheKey(s.model, s.promptVersion, stock, input.Articles)
	if s.cache != nil {
		if cached, ok, err := s.cache.LoadLLMCache(ctx, cacheKey); err == nil && ok {
			var output LLMOutput
			if json.Unmarshal([]byte(cached), &output) == nil {
				if err := validateLLMOutput(output, stock, articleByID); err == nil {
					return output, nil
				}
			}
		}
	}
	result, err := s.client.Chat(ctx, llm.ChatRequest{
		System:          llmSystemPrompt,
		Messages:        []llm.Message{{Role: "user", Content: string(rawInput)}},
		Temperature:     0,
		MaxOutputTokens: 1800,
	}, nil)
	if err != nil {
		return LLMOutput{}, err
	}
	output, err := parseLLMOutput(result.Text)
	if err != nil {
		return LLMOutput{}, err
	}
	if err := validateLLMOutput(output, stock, articleByID); err != nil {
		return LLMOutput{}, err
	}
	if s.cache != nil {
		encoded, _ := json.Marshal(output)
		_ = s.cache.SaveLLMCache(ctx, cacheKey, s.model, s.promptVersion, string(encoded), result.Usage.PromptTokens, result.Usage.CompletionTokens)
	}
	return output, nil
}

func llmCacheKey(model, promptVersion string, stock Stock, articles []llmInputArticle) string {
	raw, _ := json.Marshal(struct {
		Model         string            `json:"model"`
		PromptVersion string            `json:"prompt_version"`
		Stock         Stock             `json:"stock"`
		Articles      []llmInputArticle `json:"articles"`
	}{Model: model, PromptVersion: promptVersion, Stock: stock, Articles: articles})
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:])
}

const llmSystemPrompt = `你是A股公开资讯的结构化分析器。输入只包含某只股票的公告、研究和媒体资讯候选。

规则：
1. 只输出一个严格 JSON 对象，不要 Markdown、代码围栏或解释。
2. 不得补充输入之外的事实，不得编造数字、日期、公司行为或来源。
3. 每篇文章的 evidence 必须包含输入标题或摘要中的连续原文片段，至少 6 个汉字或 12 个字符。
4. 利好/利空必须基于输入文本；无法判断时使用 neutral 或 uncertain，禁止为了凑数强行分类。
5. 只分析给定 article_id；不要新增、改写或合并 article_id。
6. 输出为研究辅助，不构成投资建议。

输出结构：
{
  "schema_version": 1,
  "stock_code": "输入中的股票代码",
  "overall": {
    "positive_summary": "不超过 180 字",
    "negative_summary": "不超过 180 字",
    "risk_notes": "不超过 220 字",
    "confidence": 0.0
  },
  "articles": [
    {
      "article_id": 1,
      "polarity": "positive|negative|neutral|uncertain",
      "event_type": "earnings|buyback|order|dividend|approval|restructuring|policy|price|market|shareholder|regulatory|legal|risk|deal|other",
      "materiality": 0,
      "confidence": 0.0,
      "summary": "不超过 120 字",
      "evidence": "输入中的连续原文片段",
      "time_horizon": "intraday|short|medium"
    }
  ]
}`

func parseLLMOutput(text string) (LLMOutput, error) {
	text = strings.TrimSpace(text)
	if strings.HasPrefix(text, "```") {
		text = strings.TrimPrefix(text, "```")
		text = strings.TrimPrefix(text, "json")
		text = strings.TrimSuffix(text, "```")
	}
	start := strings.Index(text, "{")
	end := strings.LastIndex(text, "}")
	if start < 0 || end <= start {
		return LLMOutput{}, errors.New("news llm response is not a JSON object")
	}
	var output LLMOutput
	if err := json.Unmarshal([]byte(text[start:end+1]), &output); err != nil {
		return LLMOutput{}, errors.New("news llm response contains invalid JSON")
	}
	return output, nil
}

func validateLLMOutput(output LLMOutput, stock Stock, articles map[int64]Candidate) error {
	if output.SchemaVersion != 1 || output.StockCode != stock.Code {
		return errors.New("news llm response has an invalid schema or stock code")
	}
	if output.Overall.Confidence < 0 || output.Overall.Confidence > 1 {
		return errors.New("news llm overall confidence is out of range")
	}
	if len([]rune(output.Overall.PositiveSummary)) > 220 || len([]rune(output.Overall.NegativeSummary)) > 220 || len([]rune(output.Overall.RiskNotes)) > 260 {
		return errors.New("news llm overall summary is too long")
	}
	seen := map[int64]bool{}
	for _, article := range output.Articles {
		candidate, ok := articles[article.ArticleID]
		if !ok || seen[article.ArticleID] {
			return fmt.Errorf("news llm returned unknown article id %d", article.ArticleID)
		}
		seen[article.ArticleID] = true
		switch article.Polarity {
		case PolarityPositive, PolarityNegative, PolarityNeutral, PolarityUncertain:
		default:
			return errors.New("news llm returned an invalid polarity")
		}
		if article.Materiality < 0 || article.Materiality > 100 || article.Confidence < 0 || article.Confidence > 1 {
			return errors.New("news llm returned an out-of-range score")
		}
		if strings.TrimSpace(article.Summary) == "" || len([]rune(article.Summary)) > 180 {
			return errors.New("news llm returned an invalid summary")
		}
		if !evidenceSupported(candidate.Title+"\n"+candidate.Summary, article.Evidence) {
			return errors.New("news llm evidence is not supported by the input")
		}
	}
	return nil
}

func evidenceSupported(input, evidence string) bool {
	evidence = normalizeForMatch(evidence)
	if len([]rune(evidence)) < 6 {
		return false
	}
	input = normalizeForMatch(input)
	if strings.Contains(input, evidence) {
		return true
	}
	runes := []rune(evidence)
	if len(runes) < 8 {
		return false
	}
	matches := 0
	total := 0
	for i := 0; i+4 <= len(runes); i += 2 {
		total++
		if strings.Contains(input, string(runes[i:i+4])) {
			matches++
		}
	}
	return total > 0 && float64(matches)/float64(total) >= 0.6
}

func normalizeForMatch(value string) string {
	value = strings.ToLower(NormalizeText(value))
	return strings.Map(func(r rune) rune {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return r
		}
		return -1
	}, value)
}
