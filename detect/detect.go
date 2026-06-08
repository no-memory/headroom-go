// Package detect identifies content type for routing to the right compressor.
//
// Detection is regex-based — no ML, no model loading, no I/O.
// Dispatch order (from headroom-core content_detector.rs):
//  1. Empty/whitespace → PlainText
//  2. JSON array of dicts → JsonArray (for SmartCrusher)
//  3. Git diff → GitDiff
//  4. HTML → Html
//  5. Search results (grep -n style) → SearchResults
//  6. Build/log output → BuildOutput
//  7. Source code → SourceCode
//  8. Fallback → PlainText
package detect

import (
	"encoding/json"
	"regexp"
	"strings"
)

// ContentType identifies the kind of content in a block.
type ContentType int

const (
	PlainText    ContentType = iota // generic fallback
	JsonArray                       // JSON array of objects — route to SmartCrusher
	SourceCode                      // code in a known language
	SearchResults                   // grep/ripgrep output (file:line:content)
	BuildOutput                     // compiler/test/lint logs
	GitDiff                         // unified diff format
	Html                            // web page markup
)

// String returns the lowercase name of the content type.
func (c ContentType) String() string {
	switch c {
	case PlainText:
		return "plain_text"
	case JsonArray:
		return "json_array"
	case SourceCode:
		return "source_code"
	case SearchResults:
		return "search_results"
	case BuildOutput:
		return "build_output"
	case GitDiff:
		return "git_diff"
	case Html:
		return "html"
	default:
		return "unknown"
	}
}

// IsCompressible reports whether this content type has a compressor.
func (c ContentType) IsCompressible() bool {
	switch c {
	case JsonArray, BuildOutput, SearchResults, GitDiff:
		return true
	default:
		return false
	}
}

// Result holds the detection outcome.
type Result struct {
	Type       ContentType
	Confidence float64
	// Free-form metadata; per-type keys vary.
	Metadata map[string]any
}

// ─── Regex patterns (compiled once) ────────────────────────────────────

var (
	// file:line: (grep -n style)
	searchResultRe = regexp.MustCompile(`^[^\s:]+:\d+:`)

	// Diff headers: diff --git, --- a/, +++ b/, @@ hunk headers
	diffHeaderRe = regexp.MustCompile(`^(?:diff\s--(?:git|combined|cc)\s|--+\s[ab]/|@@@?\s)`)
	// Real change lines: + or - followed by non-+/-
	diffChangeRe = regexp.MustCompile(`^[+-][^+-]`)

	// HTML structural patterns
	htmlDoctypeRe     = regexp.MustCompile(`(?i)^\s*<!doctype\s+html`)
	htmlTagRe         = regexp.MustCompile(`(?i)<html[\s>]`)
	htmlHeadRe        = regexp.MustCompile(`(?i)<head[\s>]`)
	htmlBodyRe        = regexp.MustCompile(`(?i)<body[\s>]`)
	htmlStructuralRe  = regexp.MustCompile(`(?i)</?(?:div|span|p|table|tr|td|th|ul|ol|li|a|img|h[1-6]|form|input|button|select|option|nav|header|footer|section|article|main|aside)[\s>]`)

	// Log/build output patterns. Order matters: error patterns first.
	logPatterns = []*regexp.Regexp{
		// Error indicators (indices 0-1 = "error" family)
		regexp.MustCompile(`(?i)\b(?:ERROR|FATAL|CRITICAL|PANIC|FAILED|FAILURE|ABORTED|SEGV)\b`),
		regexp.MustCompile(`(?i)\b(?:WARN|WARNING|DEPRECATED|OBSOLETE)\b`),
		// Build markers
		regexp.MustCompile(`(?i)\b(?:INFO|DEBUG|TRACE|NOTICE)\b`),
		regexp.MustCompile(`(?i)^\s*(?:\[|\()?\d{4}[-/]\d{2}[-/]\d{2}[T ]\d{2}:\d{2}:\d{2}(?:[.,]\d+)?(?:Z|[+-]\d{2}:?\d{2})?`),
		regexp.MustCompile(`^\s*(?:\[|\()?\d{2}:\d{2}:\d{2}(?:[.,]\d+)?`),
		regexp.MustCompile(`(?i)\b(?:Compiling|Building|Running|Testing|Linking|Installing)\b`),
		regexp.MustCompile(`^={3,}|^-{3,}$`),
		regexp.MustCompile(`^\s*\d+%\s`),
		regexp.MustCompile(`(?i)\b(?:passed|failed|ok|skipped|ignored)\b.*\d+`),
	}

	// Code patterns by language — keywords that strongly signal code.
	codePatterns = []struct {
		name    string
		pattern *regexp.Regexp
	}{
		{"python", regexp.MustCompile(`(?m)^(?:def |class |import |from \w+ import |if __name__|async def |@\w+)`)},
		{"javascript", regexp.MustCompile(`(?m)^(?:const |let |var |function |class |import |export |async function|=> \{|\.\.\.\w+)`)},
		{"go", regexp.MustCompile(`(?m)^(?:func |package |import |type \w+ struct|go func|defer |chan |:= |var \w+ =)`)},
		{"rust", regexp.MustCompile(`(?m)^(?:fn |pub fn |use |impl |struct |enum |trait |mod |let mut |match |async fn)`)},
		{"java", regexp.MustCompile(`(?m)^(?:public class |private |protected |import java|@Override|@Autowired)`)},
		{"c", regexp.MustCompile(`(?m)^(?:#include|#define|int main|void \w+\()`)},
	}
)

// ─── Public API ────────────────────────────────────────────────────────

// Classify detects the content type of text.
func Classify(text string) Result {
	trimmed := strings.TrimSpace(text)
	if trimmed == "" {
		return Result{Type: PlainText, Confidence: 0.0}
	}

	// 1. JSON array of dicts → SmartCrusher
	if r, ok := tryDetectJSON(trimmed); ok {
		return r
	}

	// 2. Git diff
	if r, ok := tryDetectDiff(trimmed); ok {
		return r
	}

	// 3. HTML
	if r, ok := tryDetectHTML(trimmed); ok {
		return r
	}

	// 4. Search results (grep -n)
	if r, ok := tryDetectSearch(trimmed); ok {
		return r
	}

	// 5. Build/log output
	if r, ok := tryDetectLog(trimmed); ok {
		return r
	}

	// 6. Source code
	if r, ok := tryDetectCode(trimmed); ok {
		return r
	}

	// 7. Fallback
	return Result{Type: PlainText, Confidence: 0.5}
}

// IsJSONArrayOfDicts is a quick check for SmartCrusher eligibility.
func IsJSONArrayOfDicts(text string) bool {
	r := Classify(text)
	return r.Type == JsonArray
}

// ─── Per-type detectors ────────────────────────────────────────────────

func tryDetectJSON(text string) (Result, bool) {
	trimmed := strings.TrimSpace(text)
	if len(trimmed) == 0 || trimmed[0] != '[' {
		return Result{}, false
	}

	var parsed []map[string]any
	if err := json.Unmarshal([]byte(trimmed), &parsed); err != nil {
		return Result{}, false
	}
	if len(parsed) == 0 {
		return Result{}, false
	}

	// Verify each element is a JSON object (map)
	for _, item := range parsed {
		if item == nil {
			return Result{}, false
		}
	}

	return Result{
		Type:       JsonArray,
		Confidence: 0.95,
		Metadata:   map[string]any{"item_count": len(parsed)},
	}, true
}

func tryDetectDiff(text string) (Result, bool) {
	lines := strings.Split(text, "\n")
	if len(lines) < 3 {
		return Result{}, false
	}

	headerHits := 0
	changeHits := 0
	for _, line := range lines {
		if diffHeaderRe.MatchString(line) {
			headerHits++
		}
		if diffChangeRe.MatchString(line) {
			changeHits++
		}
	}

	// Need at least one header and some change lines
	if headerHits == 0 || changeHits < 2 {
		return Result{}, false
	}

	conf := float64(headerHits+changeHits) / float64(len(lines))
	if conf > 1.0 {
		conf = 1.0
	}
	if conf < 0.7 {
		return Result{}, false
	}

	return Result{
		Type:       GitDiff,
		Confidence: conf,
		Metadata: map[string]any{
			"header_hits": headerHits,
			"change_hits": changeHits,
		},
	}, true
}

func tryDetectHTML(text string) (Result, bool) {
	hits := 0
	if htmlDoctypeRe.MatchString(text) {
		hits += 3
	}
	if htmlTagRe.MatchString(text) {
		hits += 2
	}
	if htmlHeadRe.MatchString(text) {
		hits += 1
	}
	if htmlBodyRe.MatchString(text) {
		hits += 1
	}

	structuralMatches := htmlStructuralRe.FindAllString(text, -1)
	hits += len(structuralMatches)

	if hits < 2 {
		return Result{}, false
	}

	conf := float64(hits) / 10.0
	if conf > 1.0 {
		conf = 1.0
	}
	if conf < 0.7 {
		return Result{}, false
	}

	return Result{Type: Html, Confidence: conf, Metadata: map[string]any{"hits": hits}}, true
}

func tryDetectSearch(text string) (Result, bool) {
	lines := strings.Split(text, "\n")
	if len(lines) < 2 {
		return Result{}, false
	}

	hits := 0
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		if searchResultRe.MatchString(line) {
			hits++
		}
	}

	if hits == 0 {
		return Result{}, false
	}

	conf := float64(hits) / float64(len(lines))
	if conf > 1.0 {
		conf = 1.0
	}
	if conf < 0.6 {
		return Result{}, false
	}

	return Result{
		Type:       SearchResults,
		Confidence: conf,
		Metadata:   map[string]any{"match_count": hits},
	}, true
}

func tryDetectLog(text string) (Result, bool) {
	lines := strings.Split(text, "\n")
	hits := 0
	errHits := 0

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		for i, pat := range logPatterns {
			if pat.MatchString(trimmed) {
				hits++
				if i <= 1 { // error/warn patterns
					errHits++
				}
				break // one hit per line max
			}
		}
	}

	if hits == 0 {
		return Result{}, false
	}

	conf := float64(hits) / float64(len(lines))
	if conf > 1.0 {
		conf = 1.0
	}
	if conf < 0.5 {
		return Result{}, false
	}

	return Result{
		Type:       BuildOutput,
		Confidence: conf,
		Metadata:   map[string]any{"hits": hits, "error_hits": errHits},
	}, true
}

func tryDetectCode(text string) (Result, bool) {
	lines := strings.Split(text, "\n")
	bestHits := 0
	bestName := ""

	for _, cp := range codePatterns {
		hits := 0
		for _, line := range lines {
			if cp.pattern.MatchString(line) {
				hits++
			}
		}
		if hits > bestHits {
			bestHits = hits
			bestName = cp.name
		}
	}

	if bestHits < 1 {
		return Result{}, false
	}

	conf := float64(bestHits) / float64(len(lines))
	if conf > 1.0 {
		conf = 1.0
	}
	if conf < 0.5 {
		return Result{}, false
	}

	return Result{
		Type:       SourceCode,
		Confidence: conf,
		Metadata:   map[string]any{"language": bestName, "hits": bestHits},
	}, true
}
