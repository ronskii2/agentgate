// Package axioms checks the cross-cutting engineering axioms of SPEC §2 over the
// source tree (PHASES.md A1–A7). The checks are static: they read the repository.
package axioms

import (
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"unicode"

	"github.com/ronskii2/agentgate/internal/config"
)

const root = "../.."

// sources returns the non-test Go files of the shipped binary.
func sources(t *testing.T) []string {
	t.Helper()
	var out []string
	for _, dir := range []string{"cmd", "internal"} {
		_ = filepath.WalkDir(filepath.Join(root, dir), func(p string, d os.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(p, ".go") && !strings.HasSuffix(p, "_test.go") {
				out = append(out, p)
			}
			return nil
		})
	}
	if len(out) < 50 {
		t.Fatalf("source walk found only %d files", len(out))
	}
	return out
}

func imports(t *testing.T, path string) []string {
	t.Helper()
	f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.ImportsOnly)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, im := range f.Imports {
		v, _ := strconv.Unquote(im.Path.Value)
		out = append(out, v)
	}
	return out
}

// A1: HTTP serving, TLS, reverse proxying and FastCGI only through Caddy.
func TestA1NoHandWrittenServers(t *testing.T) {
	banned := regexp.MustCompile(`http\.ListenAndServe|http\.Serve\(|\.ListenAndServe(TLS)?\(|tls\.Listen\(|httputil\.NewSingleHostReverseProxy|httputil\.ReverseProxy|net\.Listen\(`)
	for _, p := range sources(t) {
		b, _ := os.ReadFile(p)
		if m := banned.Find(b); m != nil {
			t.Errorf("%s: %s — serving and proxying belong to Caddy (SPEC §2.1)", p, m)
		}
		for _, im := range imports(t, p) {
			if im == "net/http/fcgi" || im == "net/http/httputil" {
				t.Errorf("%s imports %s", p, im)
			}
		}
	}
}

// A2: no LLM calls.
func TestA2NoLLMClients(t *testing.T) {
	sdk := regexp.MustCompile(`(?i)(anthropic|openai|generativeai|genai|mistral|cohere|ollama|langchain)`)
	hosts := regexp.MustCompile(`(?i)api\.openai\.com|api\.anthropic\.com|generativelanguage\.googleapis\.com|api\.mistral\.ai`)
	for _, p := range sources(t) {
		for _, im := range imports(t, p) {
			if sdk.MatchString(im) {
				t.Errorf("%s imports an LLM SDK: %s", p, im)
			}
		}
		b, _ := os.ReadFile(p)
		if m := hosts.Find(b); m != nil {
			t.Errorf("%s references an LLM API host: %s", p, m)
		}
	}
}

// A3: the configuration cannot hold wallet keys or card data.
func TestA3NonCustodialConfig(t *testing.T) {
	banned := regexp.MustCompile(`(?i)(private_?key|mnemonic|seed_?phrase|secret_?key|card_?number|\bpan\b|cvc|cvv)`)
	var walk func(tp reflect.Type, path string)
	seen := map[reflect.Type]bool{}
	walk = func(tp reflect.Type, path string) {
		for tp.Kind() == reflect.Pointer || tp.Kind() == reflect.Slice || tp.Kind() == reflect.Map {
			tp = tp.Elem()
		}
		if tp.Kind() != reflect.Struct || seen[tp] {
			return
		}
		seen[tp] = true
		for i := 0; i < tp.NumField(); i++ {
			f := tp.Field(i)
			name := strings.Split(f.Tag.Get("yaml"), ",")[0]
			if banned.MatchString(name) {
				t.Errorf("config field %s.%s (%s) could hold custodial secrets", path, f.Name, name)
			}
			walk(f.Type, path+"."+name)
		}
	}
	walk(reflect.TypeOf(config.Config{}), "config")
	// Card data never enters the commerce model: only Stripe Shared Payment Tokens.
	for _, p := range sources(t) {
		if !strings.Contains(p, filepath.Join("internal", "commerce")) {
			continue
		}
		b, _ := os.ReadFile(p)
		if m := regexp.MustCompile(`(?i)json:"(card_number|cvc|cvv|exp_month|exp_year)"`).Find(b); m != nil {
			t.Errorf("%s: %s — raw card fields must not be modeled", p, m)
		}
	}
}

// A4: no cgo; reference data embedded.
func TestA4NoCgoAndEmbeddedData(t *testing.T) {
	embeds := 0
	for _, p := range sources(t) {
		for _, im := range imports(t, p) {
			if im == "C" {
				t.Errorf("%s uses cgo", p)
			}
		}
		b, _ := os.ReadFile(p)
		embeds += strings.Count(string(b), "//go:embed")
	}
	if embeds == 0 {
		t.Error("reference data must be embedded with go:embed")
	}
	mk, _ := os.ReadFile(filepath.Join(root, "Makefile"))
	if !strings.Contains(string(mk), "CGO_ENABLED := 0") {
		t.Error("Makefile must build with CGO_ENABLED=0")
	}
}

// A5: secure_delete on every connection is enforced by the only SQLite opener.
func TestA5SingleSQLiteOpener(t *testing.T) {
	for _, p := range sources(t) {
		b, _ := os.ReadFile(p)
		if strings.Contains(string(b), `sql.Open(`) && !strings.Contains(p, filepath.Join("internal", "store")) {
			t.Errorf("%s opens a database outside internal/store (which sets PRAGMA secure_delete = ON)", p)
		}
	}
	b, _ := os.ReadFile(filepath.Join(root, "internal", "store", "store.go"))
	if !strings.Contains(string(b), "secure_delete") {
		t.Error("internal/store must set PRAGMA secure_delete")
	}
}

// A6: everything in English. Non-Latin text is allowed only as test data.
func TestA6English(t *testing.T) {
	allowed := map[string]bool{
		filepath.Join(root, "internal", "tokenizer", "tokenizer_test.go"): true, // multilingual tokenizer corpus
	}
	exts := map[string]bool{".go": true, ".md": true, ".yaml": true, ".yml": true, ".sh": true, ".php": true, ".json": true, ".hujson": true}
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() {
			switch d.Name() {
			case ".git", "upstream", "bin", "dist", "node_modules":
				return filepath.SkipDir
			}
			return nil
		}
		if !exts[filepath.Ext(p)] && d.Name() != "Makefile" && !strings.HasPrefix(d.Name(), "Dockerfile") || allowed[p] {
			return nil
		}
		b, _ := os.ReadFile(p)
		for i, line := range strings.Split(string(b), "\n") {
			for _, r := range line {
				if unicode.In(r, unicode.Cyrillic, unicode.Han, unicode.Hiragana, unicode.Katakana, unicode.Hangul, unicode.Arabic, unicode.Hebrew, unicode.Greek) {
					t.Errorf("%s:%d: non-English text: %.80s", p, i+1, line)
					break
				}
			}
		}
		return nil
	})
}

// A7: protocol sources are frozen and pinned.
func TestA7FrozenSourcesPinned(t *testing.T) {
	for _, f := range []string{"MANIFEST.lock.json", "SPEC_LOCK_NOTES.md"} {
		if _, err := os.Stat(filepath.Join(root, "testdata", "specs", f)); err != nil {
			t.Errorf("testdata/specs/%s: %v", f, err)
		}
	}
	ents, _ := os.ReadDir(filepath.Join(root, "testdata", "specs", "upstream"))
	if len(ents) == 0 {
		t.Error("testdata/specs/upstream is empty")
	}
}
