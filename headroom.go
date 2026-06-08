// Package headroom provides context optimization for LLM applications.
//
// It compresses tool outputs, logs, code, and other content before they
// reach the model, reducing token usage by 60-95% while preserving answer
// quality. Compression is reversible via CCR (Compress-Cache-Retrieve):
// originals are cached by content-hash and retrievable on demand.
//
// The primary entry point is [Compress], which takes raw LLM request JSON
// (OpenAI Chat Completions shape) and returns the compressed version.
package headroom

import (
	"fmt"

	"github.com/headroom-go/headroom/compress"
	"github.com/headroom-go/headroom/livezone"
	"github.com/headroom-go/headroom/tokenizer"
)

// Config holds all compression settings.
type Config struct {
	// SmartCrusher configuration for JSON/array compression.
	SmartCrusher compress.SmartCrusherConfig

	// Minimum bytes before attempting compression per content type.
	// Content below its threshold is forwarded unchanged.
	MinBytesJSON   int // default 512
	MinBytesLog    int // default 512
	MinBytesDiff   int // default 512
	MinBytesSearch int // default 512
	MinBytesCode   int // default 512
	MinBytesText   int // default 512

	// Tokenizer model name for token counting (e.g. "gpt-4o").
	// Used for post-compression validation: if compressed tokens >=
	// original tokens, the original is forwarded unchanged.
	TokenizerModel string // default "gpt-4o"
}

// DefaultConfig returns a Config with sensible defaults.
func DefaultConfig() Config {
	return Config{
		SmartCrusher:    compress.DefaultSmartCrusherConfig(),
		MinBytesJSON:    512,
		MinBytesLog:     512,
		MinBytesDiff:    512,
		MinBytesSearch:  512,
		MinBytesCode:    2048,
		MinBytesText:    512,
		TokenizerModel:  "gpt-4o",
	}
}

// Compress takes raw OpenAI Chat Completions request JSON and returns
// a token-optimized version. The live zone (latest tool + user messages)
// is identified and each block is content-detected, type-aware compressed,
// and token-validated. Everything outside the live zone passes through
// byte-for-byte identical.
//
// The body must be valid JSON with a "messages" array. If the body
// cannot be parsed or has no compressible blocks, it is returned unchanged
// with nil stats and nil error.
func Compress(body []byte, cfg Config) ([]byte, *compress.Stats, error) {
	tok, err := tokenizer.Get(cfg.TokenizerModel)
	if err != nil {
		return body, nil, fmt.Errorf("headroom: tokenizer %q: %w", cfg.TokenizerModel, err)
	}

	thresholds := compress.Thresholds{
		JSON:   cfg.MinBytesJSON,
		Log:    cfg.MinBytesLog,
		Diff:   cfg.MinBytesDiff,
		Search: cfg.MinBytesSearch,
		Code:   cfg.MinBytesCode,
		Text:   cfg.MinBytesText,
	}

	dispatcher := livezone.NewOpenAIChatDispatcher(tok, thresholds, cfg.SmartCrusher)
	return dispatcher.Compress(body)
}
