package headroom_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/headroom-go/headroom/compress"
	"github.com/headroom-go/headroom/detect"
)

// simpleCount is a character-based token estimator for tests.
// Avoids network dependency on tiktoken encoding downloads.
func simpleCount(s string) int { return len(s) / 3 }

func TestContentDetection(t *testing.T) {
	tests := []struct {
		name     string
		input    string
		wantType detect.ContentType
	}{
		{
			name:     "json_array_of_dicts",
			input:    `[{"name": "Alice", "age": 30}, {"name": "Bob", "age": 25}]`,
			wantType: detect.JsonArray,
		},
		{
			name:     "git_diff",
			input:    "diff --git a/main.go b/main.go\n--- a/main.go\n+++ b/main.go\n@@ -1,3 +1,5 @@\n+package main\n+import \"fmt\"\n func main() {}",
			wantType: detect.GitDiff,
		},
		{
			name:     "log_output",
			input:    "2024-01-15 10:30:00 ERROR something went wrong\n2024-01-15 10:30:01 INFO retrying\n2024-01-15 10:30:02 WARN deprecated",
			wantType: detect.BuildOutput,
		},
		{
			name:     "search_results",
			input:    "main.go:42:func main() {\nutils.go:15:import \"fmt\"",
			wantType: detect.SearchResults,
		},
		{
			name: "source_code_go",
			input: strings.Join([]string{
				"package main",
				"import \"fmt\"",
				"func main() {",
				"	fmt.Println(\"hello\")",
				"}",
				"func helper() bool {",
				"	return true",
				"}",
			}, "\n"),
			wantType: detect.SourceCode,
		},
		{
			name:     "plain_text",
			input:    "This is just some regular text with no special formatting.",
			wantType: detect.PlainText,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := detect.Classify(tt.input)
			if result.Type != tt.wantType {
				t.Errorf("Classify() = %v, want %v (conf=%.2f)", result.Type, tt.wantType, result.Confidence)
			}
		})
	}
}

func TestSmartCrusher(t *testing.T) {
	items := make([]map[string]any, 100)
	for i := range items {
		items[i] = map[string]any{
			"id":    i,
			"name":  "item-" + string(rune('A'+i%26)),
			"score": float64(100 - i),
			"data":  "some padding text to increase token count significantly",
		}
	}
	input, _ := json.Marshal(items)
	inputStr := string(input)

	cfg := compress.DefaultSmartCrusherConfig()
	cfg.MinTokensToCrush = 50
	cfg.MaxItemsAfterCrush = 20

	result := compress.CrushJSON(inputStr, cfg, "Alice", simpleCount)

	if !result.Modified {
		t.Error("CrushJSON should have modified the input")
	}
	if result.Compressed == inputStr {
		t.Error("compressed output should differ from input")
	}

	var parsed []map[string]any
	if err := json.Unmarshal([]byte(result.Compressed), &parsed); err != nil {
		t.Fatalf("compressed output is not valid JSON: %v", err)
	}

	if len(parsed) > cfg.MaxItemsAfterCrush {
		t.Errorf("kept %d items, want at most %d", len(parsed), cfg.MaxItemsAfterCrush)
	}
	if len(parsed) < cfg.KeepFirst+cfg.KeepLast {
		t.Errorf("kept only %d items, want at least keep_first+keep_last=%d", len(parsed), cfg.KeepFirst+cfg.KeepLast)
	}

	t.Logf("SmartCrusher: %d items → %d items", len(items), len(parsed))
}

func TestLogCompressor(t *testing.T) {
	var lines []string
	for i := 0; i < 100; i++ {
		lines = append(lines, "2024-01-15 10:30:00 INFO processing item")
	}
	lines = append(lines, "2024-01-15 10:31:00 ERROR something broke!")
	input := strings.Join(lines, "\n")

	result := compress.CompressLog(input, simpleCount)

	if !result.Modified {
		t.Error("CompressLog should have modified the input")
	}
	t.Logf("Log compressor: %d bytes → %d bytes", len(input), len(result.Compressed))
}

func TestDiffCompressor(t *testing.T) {
	var parts []string
	parts = append(parts, "diff --git a/main.go b/main.go")
	parts = append(parts, "--- a/main.go")
	parts = append(parts, "+++ b/main.go")
	for i := 0; i < 20; i++ {
		parts = append(parts, "@@ -1,5 +1,6 @@")
		parts = append(parts, " context line")
		parts = append(parts, " context line")
		if i%3 == 0 {
			parts = append(parts, "+added line")
			parts = append(parts, "-removed line")
		} else {
			parts = append(parts, " context line")
		}
	}
	input := strings.Join(parts, "\n")

	result := compress.CompressDiff(input, simpleCount)

	if !result.Modified {
		t.Error("CompressDiff should have modified the input")
	}
	t.Logf("Diff compressor: %d bytes → %d bytes", len(input), len(result.Compressed))
}

func TestCompressBlock(t *testing.T) {
	thresholds := compress.Thresholds{
		JSON: 50, Log: 50, Diff: 50, Search: 50, Code: 2048, Text: 512,
	}
	scCfg := compress.DefaultSmartCrusherConfig()
	scCfg.MinTokensToCrush = 20
	scCfg.MaxItemsAfterCrush = 10

	// Test JSON dispatch
	jsonInput := `[{"a": 1}, {"b": 2}, {"c": 3}, {"d": 4}, {"e": 5}, {"f": 6}, {"g": 7}, {"h": 8}, {"i": 9}, {"j": 10}, {"k": 11}]`
	result := compress.CompressBlock(jsonInput, "", thresholds, scCfg, simpleCount)
	if result.Strategy != "smart_crusher" {
		t.Errorf("expected smart_crusher strategy, got %q", result.Strategy)
	}

	// Test log dispatch
	var logLines []string
	for i := 0; i < 50; i++ {
		logLines = append(logLines, "2024-01-15 10:30:00 ERROR something broke!")
	}
	logInput := strings.Join(logLines, "\n")
	result = compress.CompressBlock(logInput, "", thresholds, scCfg, simpleCount)
	if result.Strategy != "log_compressor" {
		t.Errorf("expected log_compressor strategy, got %q", result.Strategy)
	}
}

func TestCompressFullPipeline(t *testing.T) {
	// Build a realistic OpenAI Chat Completions request with a large tool output.
	// Uses simpleCount to avoid tiktoken network dependency.
	toolOutput := make([]map[string]any, 200)
	for i := range toolOutput {
		toolOutput[i] = map[string]any{
			"file":     "src/main.go",
			"function": "processItems",
			"line":     i * 10,
			"severity": "info",
			"message":  "processed item successfully with no issues found in the pipeline",
		}
	}
	toolOutputJSON, _ := json.Marshal(toolOutput)

	request := map[string]any{
		"model": "gpt-4o",
		"messages": []map[string]any{
			{"role": "system", "content": "You are a helpful assistant."},
			{"role": "user", "content": "Find all errors in the codebase."},
			{
				"role":       "assistant",
				"content":    nil,
				"tool_calls": []map[string]any{{"id": "call_1", "type": "function", "function": map[string]any{"name": "search", "arguments": `{"q":"error"}`}}},
			},
			{
				"role":         "tool",
				"tool_call_id": "call_1",
				"content":      string(toolOutputJSON),
			},
			{"role": "user", "content": "Show me the top results."},
		},
	}

	// Build request JSON (for reference; compression tested directly below)
	_, _ = json.Marshal(request)
	// Test at the compression level directly (avoids tiktoken network dep)
	thresholds := compress.Thresholds{
		JSON: 50, Log: 50, Diff: 50, Search: 50, Code: 2048, Text: 512,
	}
	scCfg := compress.DefaultSmartCrusherConfig()
	scCfg.MinTokensToCrush = 10
	scCfg.MaxItemsAfterCrush = 20

	// Find and compress the tool message content
	result := compress.CompressBlock(string(toolOutputJSON), "", thresholds, scCfg, simpleCount)

	if !result.Modified {
		t.Fatal("expected SmartCrusher to compress the tool output")
	}
	if result.Strategy != "smart_crusher" {
		t.Errorf("expected smart_crusher strategy, got %q", result.Strategy)
	}

	var compressedItems []map[string]any
	if err := json.Unmarshal([]byte(result.Compressed), &compressedItems); err != nil {
		t.Fatalf("compressed output is not valid JSON: %v", err)
	}

	if len(compressedItems) >= len(toolOutput) {
		t.Errorf("tool output not compressed: %d items (was %d)", len(compressedItems), len(toolOutput))
	}

	t.Logf("Full pipeline: %d items → %d items", len(toolOutput), len(compressedItems))
	t.Logf("Strategy: %s, ContentType: %s", result.Strategy, result.ContentType)
}
