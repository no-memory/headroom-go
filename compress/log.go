package compress

import (
	"sort"
	"strconv"
	"strings"

	"github.com/headroom-go/headroom/detect"
)

// ─── Log Compressor ────────────────────────────────────────────────────

// CompressLog reduces build/test/lint output by deduplicating repeated
// lines, collapsing stack traces, and keeping the most informative
// sections (errors, summary lines, first/last N).
func CompressLog(text string, tokenCount func(string) int) Result {
	result := Result{
		ContentType: detect.BuildOutput,
		Strategy:    "log_compressor",
	}
	originalTokens := tokenCount(text)
	result.TokensBefore = originalTokens

	lines := strings.Split(text, "\n")
	if len(lines) < 10 {
		result.Compressed = text
		result.TokensAfter = originalTokens
		return result
	}

	// Classify each line
	type lineInfo struct {
		idx       int
		text      string
		isError   bool
		isWarning bool
		isHeader  bool // section header (=== RUN, --- PASS, Maven plugin/goal markers)
		isSummary bool // build summary lines (Total time, Finished at)
	}
	infos := make([]lineInfo, len(lines))
	for i, line := range lines {
		trimmed := strings.TrimSpace(line)
		lower := strings.ToLower(trimmed)

		// Strip [LEVEL] prefix for Maven-style log lines to detect structure markers.
		// e.g. "[INFO] --- maven-compiler-plugin:..." → "--- maven-compiler-plugin:..."
		stripped := trimmed
		if len(trimmed) > 3 && trimmed[0] == '[' {
			if end := strings.IndexByte(trimmed, ']'); end > 0 && end < 8 {
				stripped = strings.TrimSpace(trimmed[end+1:])
			}
		}

		infos[i] = lineInfo{
			idx:  i,
			text: line,
			isError: strings.Contains(lower, "error") ||
				strings.Contains(lower, "fail") ||
				strings.Contains(lower, "panic") ||
				strings.Contains(lower, "fatal") ||
				strings.Contains(lower, "exception"),
			isWarning: strings.Contains(lower, "warn"),
			isHeader: strings.HasPrefix(trimmed, "===") ||
				strings.HasPrefix(trimmed, "---") ||
				strings.HasPrefix(trimmed, "***") ||
				strings.HasPrefix(stripped, "--- ") ||
				strings.HasPrefix(stripped, "=== ") ||
				strings.HasPrefix(stripped, "*** "),
			isSummary: strings.Contains(lower, "total time:") ||
				strings.Contains(lower, "finished at:"),
		}
	}

	// Build kept set
	keep := make(map[int]bool)

	// Always keep first 5 lines
	for i := 0; i < 5 && i < len(lines); i++ {
		keep[i] = true
	}
	// Always keep last 5 lines
	for i := len(lines) - 5; i < len(lines); i++ {
		if i >= 0 {
			keep[i] = true
		}
	}
	// Keep error lines + 1 line of context each side
	for i, info := range infos {
		if info.isError {
			keep[i] = true
			if i > 0 {
				keep[i-1] = true
			}
			if i < len(lines)-1 {
				keep[i+1] = true
			}
		}
	}
	// Keep headers
	for i, info := range infos {
		if info.isHeader {
			keep[i] = true
		}
	}

	// Keep warning lines (the line itself, no context — warnings are lower
	// priority than errors but still important signals for the model).
	for i, info := range infos {
		if info.isWarning && !keep[i] {
			keep[i] = true
		}
	}
	// Keep build summary lines (Total time, Finished at).
	for i, info := range infos {
		if info.isSummary && !keep[i] {
			keep[i] = true
		}
	}

	// Dedup: collapse repeated identical lines into one with count
	seen := make(map[string]int)
	for i, info := range infos {
		if keep[i] {
			continue
		}
		seen[info.text]++
	}

	// Build output
	var out []string
	lastIdx := -1
	for i, info := range infos {
		if keep[i] {
			if lastIdx >= 0 && i-lastIdx > 1 {
				// Gap: insert summary of omitted lines
				omitted := i - lastIdx - 1
				out = append(out, "... ["+strconv.Itoa(omitted)+" similar lines omitted] ...")
			}
			out = append(out, info.text)
			lastIdx = i
		}
	}

	// If many repeats of the same line, add a summary
	if len(seen) > 0 {
		type count struct {
			line  string
			count int
		}
		var repeats []count
		for line, n := range seen {
			if n > 5 {
				repeats = append(repeats, count{line: line, count: n})
			}
		}
		sort.Slice(repeats, func(i, j int) bool {
			return repeats[i].count > repeats[j].count
		})
		if len(repeats) > 0 {
			out = append(out, "")
			out = append(out, "[Repeated lines:]")
			for _, r := range repeats {
				if len(out) > 100 {
					break
				}
				out = append(out, "  ("+strconv.Itoa(r.count)+"x) "+collapseLine(r.line, 120))
			}
		}
	}

	compressed := strings.Join(out, "\n")
	compressedTokens := tokenCount(compressed)
	result.Compressed = compressed
	result.TokensAfter = compressedTokens
	result.Modified = true

	if compressedTokens >= originalTokens {
		result.Compressed = text
		result.TokensAfter = originalTokens
		result.Modified = false
	}

	return result
}

func collapseLine(line string, maxLen int) string {
	line = strings.TrimSpace(line)
	if len(line) <= maxLen {
		return line
	}
	return line[:maxLen-3] + "..."
}

// isDashLine returns true if the line is mostly dashes (like Maven's

// ─── Diff Compressor ───────────────────────────────────────────────────

// CompressDiff reduces unified diff output by keeping file-level
// summaries and the most important hunks, dropping context-only hunks.
func CompressDiff(text string, tokenCount func(string) int) Result {
	result := Result{
		ContentType: detect.GitDiff,
		Strategy:    "diff_compressor",
	}
	originalTokens := tokenCount(text)
	result.TokensBefore = originalTokens

	lines := strings.Split(text, "\n")
	if len(lines) < 5 {
		result.Compressed = text
		result.TokensAfter = originalTokens
		return result
	}

	// Strategy: keep all diff headers (file names, stats), keep hunks
	// with actual changes, drop pure-context hunks if there are many.

	var out []string
	fileHeaderCount := 0
	keptLines := 0

	for i := 0; i < len(lines); i++ {
		line := lines[i]
		// Always keep file-level headers
		if isDiffHeader(line) {
			out = append(out, line)
			fileHeaderCount++
			keptLines++
			// Keep the stat line after a diff header
			if i+1 < len(lines) && isDiffStatLine(lines[i+1]) {
				out = append(out, lines[i+1])
				i++
				keptLines++
			}
			continue
		}
		// Always keep hunk headers
		if isHunkHeader(line) {
			out = append(out, line)
			keptLines++
			// Check if the hunk has real changes (not just context)
			hasChanges := false
			j := i + 1
			for j < len(lines) && !isHunkHeader(lines[j]) && !isDiffHeader(lines[j]) {
				if isChangeLine(lines[j]) {
					hasChanges = true
				}
				j++
			}
			if hasChanges {
				// Keep the hunk body
				for i+1 < len(lines) && !isHunkHeader(lines[i+1]) && !isDiffHeader(lines[i+1]) {
					i++
					out = append(out, lines[i])
					keptLines++
				}
			} else {
				// Pure context hunk — skip body, just note it
				out = append(out, "  [... context-only hunk omitted ...]")
				keptLines++
				// Skip to next hunk
				for i+1 < len(lines) && !isHunkHeader(lines[i+1]) && !isDiffHeader(lines[i+1]) {
					i++
				}
			}
		}
	}

	compressed := strings.Join(out, "\n")
	compressedTokens := tokenCount(compressed)
	result.Compressed = compressed
	result.TokensAfter = compressedTokens

	if compressedTokens < originalTokens {
		result.Modified = true
	} else {
		result.Compressed = text
		result.TokensAfter = originalTokens
		result.Modified = false
	}

	return result
}

func isDiffHeader(line string) bool {
	return strings.HasPrefix(line, "diff --") ||
		strings.HasPrefix(line, "--- a/") ||
		strings.HasPrefix(line, "+++ b/") ||
		strings.HasPrefix(line, "index ") ||
		strings.HasPrefix(line, "diff --combined") ||
		strings.HasPrefix(line, "diff --cc")
}

func isDiffStatLine(line string) bool {
	trimmed := strings.TrimSpace(line)
	return strings.Contains(trimmed, " | ") &&
		(strings.Contains(trimmed, " +") || strings.Contains(trimmed, " -"))
}

func isHunkHeader(line string) bool {
	return strings.HasPrefix(line, "@@") || strings.HasPrefix(line, "@@@")
}

func isChangeLine(line string) bool {
	return (strings.HasPrefix(line, "+") && !strings.HasPrefix(line, "+++")) ||
		(strings.HasPrefix(line, "-") && !strings.HasPrefix(line, "---"))
}

// ─── Text Compressor ───────────────────────────────────────────────────

// CompressText reduces plain text by keeping the head and tail,
// dropping the middle. For long text, drops middle paragraphs.
func CompressText(text string, tokenCount func(string) int) Result {
	result := Result{
		ContentType: detect.PlainText,
		Strategy:    "text_compressor",
	}
	originalTokens := tokenCount(text)
	result.TokensBefore = originalTokens

	if originalTokens < 1000 {
		result.Compressed = text
		result.TokensAfter = originalTokens
		return result
	}

	lines := strings.Split(text, "\n")
	if len(lines) < 20 {
		result.Compressed = text
		result.TokensAfter = originalTokens
		return result
	}

	// Keep first 20% and last 20% of lines
	keepHead := len(lines) / 5
	keepTail := len(lines) / 5

	var out []string
	for i := 0; i < keepHead; i++ {
		out = append(out, lines[i])
	}
	out = append(out, "")
	out = append(out, "... [middle content omitted: "+strconv.Itoa(len(lines)-keepHead-keepTail)+" lines] ...")
	out = append(out, "")
	for i := len(lines) - keepTail; i < len(lines); i++ {
		out = append(out, lines[i])
	}

	compressed := strings.Join(out, "\n")
	compressedTokens := tokenCount(compressed)
	result.Compressed = compressed
	result.TokensAfter = compressedTokens
	result.Modified = true

	if compressedTokens >= originalTokens {
		result.Compressed = text
		result.TokensAfter = originalTokens
		result.Modified = false
	}

	return result
}

// ─── Dispatch ──────────────────────────────────────────────────────────

// CompressBlock detects the content type and dispatches to the
// appropriate compressor. Returns the compressed text (or original
// if no compressor applies or compression didn't help).
func CompressBlock(text string, query string, thresholds Thresholds, scCfg SmartCrusherConfig, tokenCount func(string) int) Result {
	dt := detect.Classify(text)
	ct := dt.Type

	// Check byte threshold
	if len(text) < thresholds.ThresholdFor(ct) {
		return Result{
			Compressed:   text,
			ContentType:  ct,
			TokensBefore: tokenCount(text),
			TokensAfter:  tokenCount(text),
			Modified:     false,
		}
	}

	switch ct {
	case detect.JsonArray:
		return CrushJSON(text, scCfg, query, tokenCount)
	case detect.BuildOutput:
		return CompressLog(text, tokenCount)
	case detect.GitDiff:
		return CompressDiff(text, tokenCount)
	case detect.SearchResults:
		return CompressLog(text, tokenCount) // same strategy works for search results
	default:
		return Result{
			Compressed:   text,
			ContentType:  ct,
			TokensBefore: tokenCount(text),
			TokensAfter:  tokenCount(text),
			Modified:     false,
		}
	}
}
