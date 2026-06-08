// Package livezone identifies and compresses the "live zone" of an LLM
// request — the blocks the model will respond against, which are the only
// blocks safe to mutate without busting the provider's prompt cache.
//
// For OpenAI Chat Completions:
//   - Live zone = latest "tool" role message content + latest "user"
//     role message text content.
//   - All other messages (system, assistant, earlier turns) are frozen
//     and pass through byte-for-byte identical.
//
// Compression is done via byte-range surgery: we locate each compressible
// block's byte range in the original JSON, compress the content, and splice
// the replacement in. Bytes outside the live zone are literally copied from
// the input — never re-serialized — guaranteeing cache stability.
package livezone

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"github.com/headroom-go/headroom/compress"
	"github.com/headroom-go/headroom/tokenizer"
)

// OpenAIChatDispatcher handles live-zone compression for OpenAI Chat Completions.
type OpenAIChatDispatcher struct {
	tok        tokenizer.Tokenizer
	thresholds compress.Thresholds
	scCfg      compress.SmartCrusherConfig
}

// NewOpenAIChatDispatcher creates a new dispatcher.
func NewOpenAIChatDispatcher(
	tok tokenizer.Tokenizer,
	thresholds compress.Thresholds,
	scCfg compress.SmartCrusherConfig,
) *OpenAIChatDispatcher {
	return &OpenAIChatDispatcher{
		tok:        tok,
		thresholds: thresholds,
		scCfg:      scCfg,
	}
}

// tokenCount is a convenience wrapper.
func (d *OpenAIChatDispatcher) tokenCount(text string) int {
	n, _ := d.tok.Count(text)
	return n
}

// replacement describes one byte-range edit to the request body.
type replacement struct {
	start, end int
	newContent string
	blockStats compress.BlockStats
}

// Compress takes raw OpenAI Chat Completions request JSON and returns
// the compressed version with stats. On parse failure or no compressible
// blocks, returns the original body unchanged.
func (d *OpenAIChatDispatcher) Compress(body []byte) ([]byte, *compress.Stats, error) {
	if len(body) == 0 || body[0] != '{' {
		return body, nil, nil
	}

	var raw struct {
		Messages []json.RawMessage `json:"messages"`
	}
	if err := json.Unmarshal(body, &raw); err != nil || len(raw.Messages) == 0 {
		return body, nil, nil
	}

	// Find live-zone message indices (scan from end)
	latestToolIdx := -1
	latestUserIdx := -1
	for i := len(raw.Messages) - 1; i >= 0; i-- {
		var msg struct {
			Role string `json:"role"`
		}
		if err := json.Unmarshal(raw.Messages[i], &msg); err != nil {
			continue
		}
		if msg.Role == "tool" && latestToolIdx == -1 {
			latestToolIdx = i
		}
		if msg.Role == "user" && latestUserIdx == -1 {
			latestUserIdx = i
		}
		if latestToolIdx >= 0 && latestUserIdx >= 0 {
			break
		}
	}
	if latestToolIdx < 0 && latestUserIdx < 0 {
		return body, nil, nil
	}

	// Plan replacements
	var reps []replacement
	if latestToolIdx >= 0 {
		reps = d.planToolMessage(body, raw.Messages, latestToolIdx, reps)
	}
	if latestUserIdx >= 0 {
		reps = d.planUserMessage(body, raw.Messages, latestUserIdx, reps)
	}
	if len(reps) == 0 {
		return body, nil, nil
	}

	// Sort by start offset and validate no overlaps
	sort.Slice(reps, func(i, j int) bool { return reps[i].start < reps[j].start })
	for i := 1; i < len(reps); i++ {
		if reps[i].start < reps[i-1].end {
			return body, nil, nil
		}
	}

	// Byte-range surgery
	var out strings.Builder
	out.Grow(len(body) + 1024)
	cursor := 0
	stats := &compress.Stats{TokensBefore: d.tokenCount(string(body))}

	for _, r := range reps {
		if r.start > cursor {
			out.Write(body[cursor:r.start])
		}
		out.WriteString(r.newContent)
		cursor = r.end
		stats.Blocks = append(stats.Blocks, r.blockStats)
	}
	if cursor < len(body) {
		out.Write(body[cursor:])
	}

	compressed := []byte(out.String())
	stats.TokensAfter = d.tokenCount(string(compressed))

	// Token-validation gate
	if stats.TokensAfter >= stats.TokensBefore {
		return body, nil, nil
	}

	// Verify valid JSON
	var validate any
	if err := json.Unmarshal(compressed, &validate); err != nil {
		return body, nil, nil
	}

	return compressed, stats, nil
}

// planToolMessage compresses the content of the tool message at msgIdx.
func (d *OpenAIChatDispatcher) planToolMessage(
	body []byte, msgs []json.RawMessage, msgIdx int, reps []replacement,
) []replacement {
	var toolMsg struct {
		Content string `json:"content"`
	}
	if err := json.Unmarshal(msgs[msgIdx], &toolMsg); err != nil || toolMsg.Content == "" {
		return reps
	}

	result := compress.CompressBlock(toolMsg.Content, "", d.thresholds, d.scCfg, d.tokenCount)
	if !result.Modified {
		return reps
	}

	msgBytes := []byte(msgs[msgIdx])
	absStart, absEnd := findStringValue(body, msgBytes, "content")
	if absStart < 0 {
		return reps
	}

	escaped, _ := json.Marshal(result.Compressed)
	return append(reps, replacement{
		start:      absStart,
		end:        absEnd,
		newContent: string(escaped),
		blockStats: compress.BlockStats{
			ContentType: result.ContentType,
			Strategy:    result.Strategy,
			Modified:    true,
		},
	})
}

// planUserMessage compresses text content in the user message at msgIdx.
func (d *OpenAIChatDispatcher) planUserMessage(
	body []byte, msgs []json.RawMessage, msgIdx int, reps []replacement,
) []replacement {
	var userMsg struct {
		Content json.RawMessage `json:"content"`
	}
	if err := json.Unmarshal(msgs[msgIdx], &userMsg); err != nil {
		return reps
	}
	msgBytes := []byte(msgs[msgIdx])
	msgBodyOffset := indexOf(body, msgBytes, 0)
	if msgBodyOffset < 0 {
		return reps
	}

	if len(userMsg.Content) > 0 && userMsg.Content[0] == '"' {
		// String content
		var content string
		json.Unmarshal(userMsg.Content, &content)
		if content != "" && len(content) >= d.thresholds.Text {
			result := compress.CompressBlock(content, "", d.thresholds, d.scCfg, d.tokenCount)
			if result.Modified {
				absStart, absEnd := findStringValue(body, msgBytes, "content")
				if absStart >= 0 {
					escaped, _ := json.Marshal(result.Compressed)
					reps = append(reps, replacement{
						start:      absStart,
						end:        absEnd,
						newContent: string(escaped),
						blockStats: compress.BlockStats{
							ContentType: result.ContentType,
							Strategy:    result.Strategy,
							Modified:    true,
						},
					})
				}
			}
		}
	} else if len(userMsg.Content) > 0 && userMsg.Content[0] == '[' {
		// Array content: [{"type":"text","text":"..."}]
		var parts []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		}
		if json.Unmarshal(userMsg.Content, &parts) == nil {
			reps = d.planUserParts(body, msgBytes, msgBodyOffset, parts, reps)
		}
	}

	return reps
}

// planUserParts plans replacements for individual text parts in a user message.
func (d *OpenAIChatDispatcher) planUserParts(
	body, msgBytes []byte, msgBodyOffset int,
	parts []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	},
	reps []replacement,
) []replacement {
	contentKeyIdx := indexOf(msgBytes, []byte(`"content"`), 0)
	if contentKeyIdx < 0 {
		return reps
	}
	arrStart := contentKeyIdx + len(`"content"`)
	for arrStart < len(msgBytes) && (msgBytes[arrStart] == ':' || msgBytes[arrStart] == ' ' || msgBytes[arrStart] == '\t' || msgBytes[arrStart] == '\n') {
		arrStart++
	}

	for _, part := range parts {
		if part.Type != "text" || part.Text == "" || len(part.Text) < d.thresholds.Text {
			continue
		}
		result := compress.CompressBlock(part.Text, "", d.thresholds, d.scCfg, d.tokenCount)
		if !result.Modified {
			continue
		}

		searchFor := []byte(fmt.Sprintf(`"text":"%s"`, escapeJSON(part.Text)))
		textIdx := indexOf(msgBytes, searchFor, arrStart)
		if textIdx < 0 {
			continue
		}
		valuePrefix := []byte(`"text":"`)
		valuePrefixIdx := indexOf(msgBytes, valuePrefix, textIdx)
		if valuePrefixIdx < 0 {
			continue
		}
		txtStart := valuePrefixIdx + len(valuePrefix)
		txtEnd := txtStart
		for txtEnd < len(msgBytes) {
			if msgBytes[txtEnd] == '\\' {
				txtEnd += 2
				continue
			}
			if msgBytes[txtEnd] == '"' {
				break
			}
			txtEnd++
		}

		absStart := msgBodyOffset + txtStart
		absEnd := msgBodyOffset + txtEnd
		escaped, _ := json.Marshal(result.Compressed)
		reps = append(reps, replacement{
			start:      absStart,
			end:        absEnd,
			newContent: string(escaped),
			blockStats: compress.BlockStats{
				ContentType: result.ContentType,
				Strategy:    result.Strategy,
				Modified:    true,
			},
		})
	}
	return reps
}

// findStringValue finds the byte range of a JSON string value for a given
// key within rawJSON, returning absolute offsets in body.
func findStringValue(body, rawJSON []byte, key string) (int, int) {
	searchKey := []byte(`"` + key + `"`)
	keyIdx := indexOf(rawJSON, searchKey, 0)
	if keyIdx < 0 {
		return -1, -1
	}
	valStart := keyIdx + len(searchKey)
	for valStart < len(rawJSON) && (rawJSON[valStart] == ':' || rawJSON[valStart] == ' ' || rawJSON[valStart] == '\t' || rawJSON[valStart] == '\n') {
		valStart++
	}
	if valStart >= len(rawJSON) || rawJSON[valStart] != '"' {
		return -1, -1
	}
	contentStart := valStart + 1
	contentEnd := contentStart
	for contentEnd < len(rawJSON) {
		if rawJSON[contentEnd] == '\\' {
			contentEnd += 2
			continue
		}
		if rawJSON[contentEnd] == '"' {
			break
		}
		contentEnd++
	}
	if contentEnd >= len(rawJSON) {
		return -1, -1
	}

	rawOffset := indexOf(body, rawJSON, 0)
	if rawOffset < 0 {
		return -1, -1
	}
	return rawOffset + contentStart, rawOffset + contentEnd
}

func escapeJSON(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

// indexOf finds the first occurrence of needle in haystack starting at offset.
func indexOf(haystack, needle []byte, offset int) int {
	if offset < 0 {
		offset = 0
	}
	if len(needle) == 0 {
		return offset
	}
	for i := offset; i <= len(haystack)-len(needle); i++ {
		if haystack[i] == needle[0] {
			match := true
			for j := 1; j < len(needle); j++ {
				if haystack[i+j] != needle[j] {
					match = false
					break
				}
			}
			if match {
				return i
			}
		}
	}
	return -1
}
