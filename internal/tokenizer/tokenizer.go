// Package tokenizer estimates token counts offline with the o200k_base BPE
// vocabulary embedded into the binary (SPEC §5.2, §2.4). The estimate is exact for
// OpenAI models that use o200k_base and only approximate for every other model family.
//
// Only counting is needed, so the vocabulary is kept in a compact form: all token
// bytes in one arena and an open-addressing hash table of rank indices (about 5 MiB
// instead of the ~40 MiB of string maps a general-purpose encoder builds; SPEC §8.1
// memory budget). Pre-tokenization uses the o200k_base pattern and the merge loop is
// the reference tiktoken algorithm, so counts equal tiktoken's ordinary encoding
// (verified against github.com/pkoukk/tiktoken-go in the tests).
package tokenizer

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	_ "embed"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"strings"
	"sync"

	"github.com/dlclark/regexp2"
)

// Name is the tokenizer identifier advertised in X-Estimated-Tokens.
const Name = "o200k_base"

// vocabSHA256 is the hash tiktoken pins for o200k_base.tiktoken (uncompressed).
const vocabSHA256 = "446a9538cb6c348e3516120d7c08b09f57c36495e2acfffe59a5bf8b0cfb1a2d"

//go:embed o200k_base.tiktoken.gz
var vocabGZ []byte

// pattern is the o200k_base pre-tokenization regex (tiktoken openai_public.py).
var pattern = strings.Join([]string{
	`[^\r\n\p{L}\p{N}]?[\p{Lu}\p{Lt}\p{Lm}\p{Lo}\p{M}]*[\p{Ll}\p{Lm}\p{Lo}\p{M}]+(?i:'s|'t|'re|'ve|'m|'ll|'d)?`,
	`[^\r\n\p{L}\p{N}]?[\p{Lu}\p{Lt}\p{Lm}\p{Lo}\p{M}]+[\p{Ll}\p{Lm}\p{Lo}\p{M}]*(?i:'s|'t|'re|'ve|'m|'ll|'d)?`,
	`\p{N}{1,3}`,
	` ?[^\s\p{L}\p{N}]+[\r\n/]*`,
	`\s*[\r\n]+`,
	`\s+(?!\S)`,
	`\s+`,
}, "|")

const noRank = math.MaxUint32

// vocab maps token bytes to ranks.
type vocab struct {
	arena []byte   // token bytes, concatenated
	offs  []uint32 // token i is arena[offs[i]:offs[i+1]]
	ranks []uint32 // rank of token i
	table []int32  // open addressing: token index + 1, 0 = empty
	mask  uint64
}

func hashBytes[T string | []byte](b T) uint64 {
	h := uint64(14695981039346656037) // FNV-1a
	for i := 0; i < len(b); i++ {
		h ^= uint64(b[i])
		h *= 1099511628211
	}
	return h
}

func (v *vocab) rank(piece string) uint32 {
	for i := hashBytes(piece) & v.mask; ; i = (i + 1) & v.mask {
		e := v.table[i]
		if e == 0 {
			return noRank
		}
		t := e - 1
		if string(v.arena[v.offs[t]:v.offs[t+1]]) == piece {
			return v.ranks[t]
		}
	}
}

func parseVocab(gz []byte) (*vocab, error) {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return nil, err
	}
	h := sha256.New()
	sc := bufio.NewScanner(zr)
	v := &vocab{offs: []uint32{0}}
	buf := make([]byte, 256)
	for sc.Scan() {
		line := sc.Bytes()
		h.Write(line)
		h.Write([]byte{'\n'})
		if len(line) == 0 {
			continue
		}
		sp := bytes.IndexByte(line, ' ')
		if sp < 0 {
			return nil, fmt.Errorf("malformed vocabulary line %q", line)
		}
		n, err := base64.StdEncoding.Decode(buf, line[:sp])
		if err != nil {
			return nil, err
		}
		r, err := strconv.ParseUint(string(line[sp+1:]), 10, 32)
		if err != nil {
			return nil, err
		}
		v.arena = append(v.arena, buf[:n]...)
		v.offs = append(v.offs, uint32(len(v.arena)))
		v.ranks = append(v.ranks, uint32(r))
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != vocabSHA256 {
		return nil, fmt.Errorf("embedded %s vocabulary hash %s, want %s", Name, got, vocabSHA256)
	}
	size := 1
	for size < 2*len(v.ranks) {
		size <<= 1
	}
	v.table, v.mask = make([]int32, size), uint64(size-1)
	for t := range v.ranks {
		i := hashBytes(v.arena[v.offs[t]:v.offs[t+1]]) & v.mask
		for v.table[i] != 0 {
			i = (i + 1) & v.mask
		}
		v.table[i] = int32(t + 1)
	}
	v.arena = append([]byte(nil), v.arena...) // drop append slack
	return v, nil
}

// countPiece returns the number of tokens of one pre-tokenized piece
// (tiktoken _byte_pair_merge).
func (v *vocab) countPiece(piece string, parts []part) (int, []part) {
	if len(piece) == 1 || v.rank(piece) != noRank {
		return 1, parts
	}
	parts = parts[:0]
	minRank, minIdx := uint32(noRank), -1
	for i := 0; i < len(piece)-1; i++ {
		r := v.rank(piece[i : i+2])
		if r < minRank {
			minRank, minIdx = r, i
		}
		parts = append(parts, part{i, r})
	}
	parts = append(parts, part{len(piece) - 1, noRank}, part{len(piece), noRank})
	get := func(i int) uint32 {
		if i+3 < len(parts) {
			return v.rank(piece[parts[i].start:parts[i+3].start])
		}
		return noRank
	}
	for minRank != noRank {
		i := minIdx
		if i > 0 {
			parts[i-1].rank = get(i - 1)
		}
		parts[i].rank = get(i)
		parts = append(parts[:i+1], parts[i+2:]...)
		minRank, minIdx = noRank, -1
		for j := 0; j < len(parts)-1; j++ {
			if parts[j].rank < minRank {
				minRank, minIdx = parts[j].rank, j
			}
		}
	}
	return len(parts) - 1, parts
}

type part struct {
	start int
	rank  uint32
}

var (
	once sync.Once
	voc  *vocab
	re   *regexp2.Regexp
	err  error
)

func load() {
	if voc, err = parseVocab(vocabGZ); err != nil {
		return
	}
	re, err = regexp2.Compile(pattern, regexp2.None)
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
	n := 0
	var parts []part
	m, merr := re.FindStringMatch(s)
	for m != nil && merr == nil {
		var c int
		c, parts = voc.countPiece(m.String(), parts)
		n += c
		m, merr = re.FindNextMatch(m)
	}
	if merr != nil {
		return (len(s) + 3) / 4
	}
	return n
}

// Header formats the X-Estimated-Tokens header value.
func Header(n int) string {
	return fmt.Sprintf("%d; tokenizer=%q", n, Name)
}
