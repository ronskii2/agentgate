package tokenizer

import (
	"runtime"
	"strings"
	"testing"

	tiktoken "github.com/pkoukk/tiktoken-go"
	tiktoken_loader "github.com/pkoukk/tiktoken-go-loader"
)

func TestCountKnownValues(t *testing.T) {
	if err := Init(); err != nil {
		t.Fatalf("offline vocabulary must load without network: %v", err)
	}
	// Reference values for o200k_base.
	for s, want := range map[string]int{
		"hello world": 2,
		"":            0,
	} {
		if got := Count(s); got != want {
			t.Errorf("Count(%q) = %d, want %d", s, got, want)
		}
	}
}

// The compact counter must agree with a reference o200k_base encoder.
func TestCountMatchesReferenceEncoder(t *testing.T) {
	tiktoken.SetBpeLoader(tiktoken_loader.NewOfflineLoader())
	ref, err := tiktoken.GetEncoding(Name)
	if err != nil {
		t.Fatal(err)
	}
	corpus := []string{
		"The quick brown fox jumps over the lazy dog.",
		"  leading and trailing spaces   \n\n\ttabs\r\nCRLF lines\n",
		"I'm sure they'll say it's fine; we've done what we'd planned. DON'T SHOUT'S",
		"Numbers: 1 12 123 1234 12345 3.14159 -42 1e10 0x1F 2026-12-04T10:00:00Z",
		"func main() {\n\tfmt.Println(\"hello\")\n\tfor i := 0; i < 10; i++ { x[i] += y }\n}\n",
		"# Title\n\n- [Link](https://example.com/docs/page.md): summary\n\n```sh\ncurl -s https://x/y?z=1&w=2\n```\n",
		"Привет, мир! Это проверка подсчёта токенов для кириллицы — с ёлками и «кавычками».",
		"日本語のテキストと中文文本，还有한국어 텍스트。",
		"emoji 👩‍👩‍👧‍👦 🚀✨ and symbols ©®™ ∑∫√ ← → ⇒",
		"MixedCASEWordsLikeHTTPServerAndXMLHttpRequest camelCase snake_case kebab-case",
		"<|endoftext|> special token text counted as ordinary text <|endofprompt|>",
		strings.Repeat("a", 1000) + strings.Repeat(" ", 50) + strings.Repeat("ab", 300),
		"Ελληνικά, עברית, العربية, हिन्दी, ไทย",
		" non-breaking em-space​zero-width",
	}
	// Deterministic random mixes of scripts, digits, punctuation and whitespace.
	alphabet := []rune("abcXYZ019 \t\n\r'.,;:!?-_/()[]{}<>\"#@$%^&*+=~`|\\ЖжЁёßéÜ日本語中文한국👍🏽\u00a0\u200b")
	seed := uint32(2026)
	for i := 0; i < 300; i++ {
		var b strings.Builder
		for j := 0; j < 5+i%80; j++ {
			seed = seed*1664525 + 1013904223
			b.WriteRune(alphabet[int(seed>>8)%len(alphabet)])
		}
		corpus = append(corpus, b.String())
	}
	for _, s := range corpus {
		want := len(ref.EncodeOrdinary(s))
		if got := Count(s); got != want {
			t.Errorf("Count(%.40q) = %d, reference %d", s, got, want)
		}
	}
}

func TestVocabularyIsCompact(t *testing.T) {
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	v, err := parseVocab(vocabGZ)
	if err != nil {
		t.Fatal(err)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	live := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	if len(v.ranks) != 199998 || live > 8<<20 {
		t.Fatalf("vocabulary: %d tokens, %d MiB live heap", len(v.ranks), live>>20)
	}
	runtime.KeepAlive(v)
}

func TestHeader(t *testing.T) {
	if got := Header(42); got != `42; tokenizer="o200k_base"` {
		t.Fatalf("header %q", got)
	}
}
