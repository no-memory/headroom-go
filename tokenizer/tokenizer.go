// Package tokenizer provides token counting for post-compression validation.
//
// Uses tiktoken-go for OpenAI models. When compressed tokens >= original
// tokens, the original is forwarded unchanged (the token-validation gate).
package tokenizer

import (
	"fmt"
	"sync"

	"github.com/pkoukk/tiktoken-go"
)

// Tokenizer counts tokens in text for a specific model.
type Tokenizer interface {
	// Count returns the number of tokens in text.
	Count(text string) (int, error)
}

type tiktokenTokenizer struct {
	tk *tiktoken.Tiktoken
}

func (t *tiktokenTokenizer) Count(text string) (int, error) {
	tokens := t.tk.Encode(text, nil, nil)
	return len(tokens), nil
}

var (
	mu    sync.Mutex
	cache = map[string]Tokenizer{}
)

// Get returns a cached tokenizer for the given model name.
// Model names follow the OpenAI convention: "gpt-4o", "gpt-4", "gpt-3.5-turbo", etc.
// For unknown models, falls back to cl100k_base encoding.
func Get(model string) (Tokenizer, error) {
	mu.Lock()
	defer mu.Unlock()

	if tok, ok := cache[model]; ok {
		return tok, nil
	}

	// Try model-specific encoding first
	tk, err := tiktoken.EncodingForModel(model)
	if err != nil {
		// Fallback to cl100k_base for modern OpenAI models
		tk, err = tiktoken.GetEncoding("cl100k_base")
		if err != nil {
			return nil, fmt.Errorf("tokenizer: %w", err)
		}
	}

	tok := &tiktokenTokenizer{tk: tk}
	cache[model] = tok
	return tok, nil
}
