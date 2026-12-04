// Package tokenizer estimates token counts offline with the o200k_base BPE
// vocabulary embedded into the binary (SPEC §5.2, §2.4). The estimate is exact for
// OpenAI models that use o200k_base and only approximate for every other model family.
package tokenizer

import (
	"fmt"
	"sync"

	tiktoken "github.com/pkoukk/tiktoken-go"
	tiktoken_loader "github.com/pkoukk/tiktoken-go-loader"
)

// Name is the tokenizer identifier advertised in X-Estimated-Tokens.
const Name = "o200k_base"

var (
	once sync.Once
	enc  *tiktoken.Tiktoken
	err  error
)

func load() {
	// The offline loader reads the vocabulary from go:embed assets; no network access.
	tiktoken.SetBpeLoader(tiktoken_loader.NewOfflineLoader())
	enc, err = tiktoken.GetEncoding(Name)
}

// Init loads the vocabulary eagerly (it is otherwise loaded on first use).
func Init() error {
	once.Do(load)
	return err
}

// Count returns the number of o200k_base tokens in s. Special-token text is counted
// as ordinary text.
func Count(s string) int {
	if s == "" {
		return 0
	}
	once.Do(load)
	if err != nil {
		// Fall back to a conservative byte-based estimate; never fail a request.
		return (len(s) + 3) / 4
	}
	return len(enc.Encode(s, nil, nil))
}

// Header formats the X-Estimated-Tokens header value.
func Header(n int) string {
	return fmt.Sprintf("%d; tokenizer=%q", n, Name)
}
