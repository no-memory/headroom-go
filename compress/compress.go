// Package compress provides type-aware content compressors.
//
// Each compressor reduces token count while preserving information the
// model needs. All compressors are token-validated: if the compressed
// output has >= tokens than the original, the original is kept.
package compress

import (
	"math"
	"sort"
	"strconv"
	"strings"

	"github.com/headroom-go/headroom/detect"
)

// ─── Common types ──────────────────────────────────────────────────────

// Thresholds controls per-content-type minimum byte sizes.
// Content below its threshold is never compressed.
type Thresholds struct {
	JSON   int
	Log    int
	Diff   int
	Search int
	Code   int
	Text   int
}

// ThresholdFor returns the byte threshold for a content type.
func (t Thresholds) ThresholdFor(ct detect.ContentType) int {
	switch ct {
	case detect.JsonArray:
		return t.JSON
	case detect.BuildOutput:
		return t.Log
	case detect.GitDiff:
		return t.Diff
	case detect.SearchResults:
		return t.Search
	case detect.SourceCode:
		return t.Code
	default:
		return t.Text
	}
}

// Result holds the output of a single compression operation.
type Result struct {
	Compressed    string // the compressed text (or original if not smaller)
	OriginalHash  string // CCR hash of the original content
	TokensBefore  int
	TokensAfter   int
	Modified      bool
	Strategy      string
	ContentType   detect.ContentType
}

// ─── SmartCrusher ──────────────────────────────────────────────────────

// SmartCrusherConfig controls JSON/array compression behavior.
type SmartCrusherConfig struct {
	// MinTokensToCrush: only compress arrays with > this many tokens.
	MinTokensToCrush int
	// MaxItemsAfterCrush: keep at most this many items.
	MaxItemsAfterCrush int
	// KeepFirst: always preserve the first N items.
	KeepFirst int
	// KeepLast: always preserve the last N items.
	KeepLast int
	// RelevanceThreshold: keep items with BM25 relevance > this.
	RelevanceThreshold float64
	// AnomalyStdThreshold: keep items > this many stddevs from mean.
	AnomalyStdThreshold float64
	// PreserveErrors: always keep items that look like errors.
	PreserveErrors bool
}

// DefaultSmartCrusherConfig returns sensible defaults.
func DefaultSmartCrusherConfig() SmartCrusherConfig {
	return SmartCrusherConfig{
		MinTokensToCrush:    200,
		MaxItemsAfterCrush:  50,
		KeepFirst:           3,
		KeepLast:            2,
		RelevanceThreshold:  0.3,
		AnomalyStdThreshold: 2.0,
		PreserveErrors:      true,
	}
}

// CrushJSON compresses a JSON array of objects, keeping the most
// important items and dropping the rest.
//
// Selection rules (in priority order):
//  1. First N items (pagination context)
//  2. Last N items (recency)
//  3. Error items (100% preserved if PreserveErrors)
//  4. Statistical anomalies (z-score > threshold on numeric fields)
//  5. BM25-relevant items (match against query)
//
// Returns the compressed JSON array as a string.
func CrushJSON(jsonText string, cfg SmartCrusherConfig, query string, tokenCount func(string) int) Result {
	result := Result{
		ContentType: detect.JsonArray,
		Strategy:    "smart_crusher",
	}

	items, err := parseJSONArray(jsonText)
	if err != nil || len(items) == 0 {
		result.Compressed = jsonText
		return result
	}

	originalTokens := tokenCount(jsonText)
	result.TokensBefore = originalTokens

	if originalTokens <= cfg.MinTokensToCrush || len(items) <= cfg.MaxItemsAfterCrush {
		result.Compressed = jsonText
		result.TokensAfter = originalTokens
		return result
	}

	// Score each item
	type scored struct {
		idx   int
		item  string
		score float64
	}
	scoredItems := make([]scored, len(items))
	for i, item := range items {
		scoredItems[i] = scored{idx: i, item: item, score: scoreItem(item, query)}
	}

	// Build keep set
	keep := make(map[int]bool)

	// First N
	for i := 0; i < cfg.KeepFirst && i < len(items); i++ {
		keep[i] = true
	}
	// Last N
	for i := len(items) - cfg.KeepLast; i < len(items); i++ {
		if i >= 0 {
			keep[i] = true
		}
	}
	// Error items
	if cfg.PreserveErrors {
		for i, item := range items {
			if itemLooksLikeError(item) {
				keep[i] = true
			}
		}
	}

	// Anomalies: look at numeric fields across all items
	if cfg.AnomalyStdThreshold > 0 {
		for _, idx := range findAnomalies(items, cfg.AnomalyStdThreshold) {
			keep[idx] = true
		}
	}

	// Relevance scoring (BM25-ish)
	if query != "" && cfg.RelevanceThreshold > 0 {
		for i, s := range scoredItems {
			if s.score >= cfg.RelevanceThreshold {
				keep[i] = true
			}
		}
	}

	// If we're still over budget, fill remaining slots by score
	remaining := cfg.MaxItemsAfterCrush - len(keep)
	if remaining > 0 {
		// Sort unscored items by score descending
		candidates := make([]scored, 0)
		for _, s := range scoredItems {
			if !keep[s.idx] {
				candidates = append(candidates, s)
			}
		}
		sort.Slice(candidates, func(i, j int) bool {
			return candidates[i].score > candidates[j].score
		})
		for i := 0; i < remaining && i < len(candidates); i++ {
			keep[candidates[i].idx] = true
		}
	}

	// Build compressed output
	var kept []string
	for i, item := range items {
		if keep[i] {
			kept = append(kept, item)
		}
	}

	compressed := "[" + strings.Join(kept, ",") + "]"
	compressedTokens := tokenCount(compressed)
	result.Compressed = compressed
	result.TokensAfter = compressedTokens
	result.Modified = true

	// Token-validation gate
	if compressedTokens >= originalTokens {
		result.Compressed = jsonText
		result.TokensAfter = originalTokens
		result.Modified = false
	}

	return result
}

// parseJSONArray extracts raw JSON object strings from a JSON array.
// Each element is returned as its raw JSON text.
func parseJSONArray(text string) ([]string, error) {
	text = strings.TrimSpace(text)
	if len(text) < 2 || text[0] != '[' {
		return nil, nil
	}

	var items []string
	depth := 0
	inString := false
	escaped := false
	start := 1 // skip opening [

	for i := 1; i < len(text); i++ {
		c := text[i]
		if escaped {
			escaped = false
			continue
		}
		if c == '\\' && inString {
			escaped = true
			continue
		}
		if c == '"' {
			inString = !inString
			continue
		}
		if inString {
			continue
		}
		switch c {
		case '{', '[':
			depth++
		case '}', ']':
			depth--
		}
		if depth == 0 && (c == ',' || c == ']') {
			item := strings.TrimSpace(text[start:i])
			if item != "" {
				items = append(items, item)
			}
			start = i + 1
			if c == ']' {
				break
			}
		}
	}
	return items, nil
}

// scoreItem returns a relevance score for an item against a query.
// Uses a simple BM25-like approach: token overlap + field boosting.
func scoreItem(item, query string) float64 {
	if query == "" {
		return 0.5 // neutral
	}

	itemLower := strings.ToLower(item)
	queryTokens := strings.Fields(strings.ToLower(query))
	if len(queryTokens) == 0 {
		return 0.5
	}

	hits := 0
	for _, qt := range queryTokens {
		if strings.Contains(itemLower, qt) {
			hits++
		}
	}

	return float64(hits) / float64(len(queryTokens))
}

// itemLooksLikeError returns true if the JSON item contains error indicators.
func itemLooksLikeError(item string) bool {
	lower := strings.ToLower(item)
	errorKeywords := []string{
		"\"error\"", "\"failed\"", "\"failure\"", "\"exception\"",
		"\"fatal\"", "\"panic\"", "\"timeout\"", "\"aborted\"",
		"\"status\":\"error\"", "\"level\":\"error\"",
		"\"severity\":\"error\"", "\"code\":5", "\"code\": 5",
	}
	for _, kw := range errorKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}
	return false
}

// findAnomalies returns indices of items whose numeric fields are
// statistical outliers (z-score > threshold).
func findAnomalies(items []string, threshold float64) []int {
	if len(items) < 3 {
		return nil
	}

	// Extract numeric values from each item (first number found per item)
	values := make([]float64, len(items))
	hasValue := make([]bool, len(items))
	for i, item := range items {
		v, ok := extractFirstNumber(item)
		if ok {
			values[i] = v
			hasValue[i] = true
		}
	}

	// Compute mean and stddev
	var sum float64
	count := 0
	for i, ok := range hasValue {
		if ok {
			sum += values[i]
			count++
		}
	}
	if count < 3 {
		return nil
	}
	mean := sum / float64(count)

	var sumSqDiff float64
	for i, ok := range hasValue {
		if ok {
			diff := values[i] - mean
			sumSqDiff += diff * diff
		}
	}
	stddev := math.Sqrt(sumSqDiff / float64(count))
	if stddev == 0 {
		return nil
	}

	// Find outliers
	var anomalies []int
	for i, ok := range hasValue {
		if ok {
			zScore := math.Abs(values[i]-mean) / stddev
			if zScore > threshold {
				anomalies = append(anomalies, i)
			}
		}
	}
	return anomalies
}

// extractFirstNumber extracts the first numeric value from a JSON string.
func extractFirstNumber(item string) (float64, bool) {
	// Walk through the string looking for a number pattern
	i := 0
	for i < len(item) {
		// Skip until we find a digit or minus sign
		for i < len(item) && !isDigit(item[i]) && item[i] != '-' {
			i++
		}
		if i >= len(item) {
			break
		}
		start := i
		// Consume the number
		if item[i] == '-' {
			i++
		}
		for i < len(item) && isDigit(item[i]) {
			i++
		}
		if i < len(item) && item[i] == '.' {
			i++
			for i < len(item) && isDigit(item[i]) {
				i++
			}
		}
		if i < len(item) && (item[i] == 'e' || item[i] == 'E') {
			i++
			if i < len(item) && (item[i] == '+' || item[i] == '-') {
				i++
			}
			for i < len(item) && isDigit(item[i]) {
				i++
			}
		}
		if i > start {
			v, err := strconv.ParseFloat(item[start:i], 64)
			if err == nil {
				return v, true
			}
		}
	}
	return 0, false
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }

// ─── Stats types ───────────────────────────────────────────────────────

// Stats reports what happened during compression.
type Stats struct {
	TokensBefore int
	TokensAfter  int
	Blocks       []BlockStats
}

// BlockStats reports the outcome for a single compressed block.
type BlockStats struct {
	ContentType  detect.ContentType
	Strategy     string
	TokensBefore int
	TokensAfter  int
	Modified     bool
}
