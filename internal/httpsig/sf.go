// Package httpsig implements HTTP Message Signatures (RFC 9421) verification for
// requests, the RFC 8941 Structured Field Values it is built on, and JWK public keys
// with RFC 7638 / RFC 8037 thumbprints.
package httpsig

import (
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
)

// Token is an RFC 8941 Token bare item (Strings are plain Go strings).
type Token string

// Decimal is an RFC 8941 Decimal bare item.
type Decimal float64

// Param is one parameter; Params keep their order.
type Param struct {
	Key   string
	Value any // int64, Decimal, string, Token, []byte, bool
}

// Params is an ordered parameter list.
type Params []Param

// Get returns the value of key.
func (p Params) Get(key string) (any, bool) {
	for _, x := range p {
		if x.Key == key {
			return x.Value, true
		}
	}
	return nil, false
}

// Item is a bare item with parameters.
type Item struct {
	Value  any
	Params Params
}

// InnerList is an inner list with parameters.
type InnerList struct {
	Items  []Item
	Params Params
}

// Member is a Dictionary member: exactly one of Item or List is set.
type Member struct {
	Key  string
	Item *Item
	List *InnerList
}

// Dictionary is an ordered RFC 8941 Dictionary.
type Dictionary []Member

// Get returns the member with key.
func (d Dictionary) Get(key string) (Member, bool) {
	for _, m := range d {
		if m.Key == key {
			return m, true
		}
	}
	return Member{}, false
}

// ErrParse is returned for invalid structured field values.
var ErrParse = errors.New("structured field parse error")

type parser struct {
	s string
	i int
}

func (p *parser) eof() bool  { return p.i >= len(p.s) }
func (p *parser) peek() byte { return p.s[p.i] }
func (p *parser) fail(msg string) error {
	return fmt.Errorf("%w at %d: %s", ErrParse, p.i, msg)
}
func (p *parser) skipSP() {
	for !p.eof() && p.peek() == ' ' {
		p.i++
	}
}
func (p *parser) skipOWS() {
	for !p.eof() && (p.peek() == ' ' || p.peek() == '\t') {
		p.i++
	}
}

// ParseDictionary parses a Dictionary field value (RFC 8941 §4.2.2). Multiple field
// lines must be joined with ", " beforehand.
func ParseDictionary(s string) (Dictionary, error) {
	p := &parser{s: s}
	p.skipSP()
	var d Dictionary
	for !p.eof() {
		key, err := p.parseKey()
		if err != nil {
			return nil, err
		}
		var m Member
		m.Key = key
		if !p.eof() && p.peek() == '=' {
			p.i++
			if err := p.parseItemOrInnerList(&m); err != nil {
				return nil, err
			}
		} else {
			params, err := p.parseParams()
			if err != nil {
				return nil, err
			}
			m.Item = &Item{Value: true, Params: params}
		}
		// Later duplicates overwrite earlier ones, keeping the first position.
		replaced := false
		for i := range d {
			if d[i].Key == key {
				d[i] = m
				replaced = true
			}
		}
		if !replaced {
			d = append(d, m)
		}
		p.skipOWS()
		if p.eof() {
			return d, nil
		}
		if p.peek() != ',' {
			return nil, p.fail("expected ','")
		}
		p.i++
		p.skipOWS()
		if p.eof() {
			return nil, p.fail("trailing comma")
		}
	}
	return d, nil
}

// ParseItem parses an Item field value (RFC 8941 §4.2.3).
func ParseItem(s string) (Item, error) {
	p := &parser{s: s}
	p.skipSP()
	it, err := p.parseItem()
	if err != nil {
		return Item{}, err
	}
	p.skipSP()
	if !p.eof() {
		return Item{}, p.fail("trailing characters")
	}
	return it, nil
}

// ParseList parses a List field value (RFC 8941 §4.2.1); members are Items or
// InnerLists (returned as Member values without keys).
func ParseList(s string) ([]Member, error) {
	p := &parser{s: s}
	p.skipSP()
	var out []Member
	for !p.eof() {
		var m Member
		if err := p.parseItemOrInnerList(&m); err != nil {
			return nil, err
		}
		out = append(out, m)
		p.skipOWS()
		if p.eof() {
			return out, nil
		}
		if p.peek() != ',' {
			return nil, p.fail("expected ','")
		}
		p.i++
		p.skipOWS()
		if p.eof() {
			return nil, p.fail("trailing comma")
		}
	}
	return out, nil
}

func (p *parser) parseItemOrInnerList(m *Member) error {
	if !p.eof() && p.peek() == '(' {
		il, err := p.parseInnerList()
		if err != nil {
			return err
		}
		m.List = &il
		return nil
	}
	it, err := p.parseItem()
	if err != nil {
		return err
	}
	m.Item = &it
	return nil
}

func (p *parser) parseInnerList() (InnerList, error) {
	var il InnerList
	if p.eof() || p.peek() != '(' {
		return il, p.fail("expected '('")
	}
	p.i++
	for !p.eof() {
		p.skipSP()
		if p.eof() {
			break
		}
		if p.peek() == ')' {
			p.i++
			params, err := p.parseParams()
			if err != nil {
				return il, err
			}
			il.Params = params
			return il, nil
		}
		it, err := p.parseItem()
		if err != nil {
			return il, err
		}
		il.Items = append(il.Items, it)
		if p.eof() || (p.peek() != ' ' && p.peek() != ')') {
			return il, p.fail("expected ' ' or ')' in inner list")
		}
	}
	return il, p.fail("unterminated inner list")
}

func (p *parser) parseItem() (Item, error) {
	v, err := p.parseBareItem()
	if err != nil {
		return Item{}, err
	}
	params, err := p.parseParams()
	if err != nil {
		return Item{}, err
	}
	return Item{Value: v, Params: params}, nil
}

func (p *parser) parseParams() (Params, error) {
	var ps Params
	for !p.eof() && p.peek() == ';' {
		p.i++
		p.skipSP()
		key, err := p.parseKey()
		if err != nil {
			return nil, err
		}
		var v any = true
		if !p.eof() && p.peek() == '=' {
			p.i++
			v, err = p.parseBareItem()
			if err != nil {
				return nil, err
			}
		}
		replaced := false
		for i := range ps {
			if ps[i].Key == key {
				ps[i].Value = v
				replaced = true
			}
		}
		if !replaced {
			ps = append(ps, Param{Key: key, Value: v})
		}
	}
	return ps, nil
}

func (p *parser) parseKey() (string, error) {
	if p.eof() {
		return "", p.fail("expected key")
	}
	c := p.peek()
	if !(c >= 'a' && c <= 'z') && c != '*' {
		return "", p.fail("key must start with lcalpha or '*'")
	}
	start := p.i
	for !p.eof() {
		c := p.peek()
		if (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '_' || c == '-' || c == '.' || c == '*' {
			p.i++
			continue
		}
		break
	}
	return p.s[start:p.i], nil
}

func (p *parser) parseBareItem() (any, error) {
	if p.eof() {
		return nil, p.fail("expected bare item")
	}
	c := p.peek()
	switch {
	case c == '-' || (c >= '0' && c <= '9'):
		return p.parseNumber()
	case c == '"':
		return p.parseString()
	case c == '*' || (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z'):
		return p.parseToken()
	case c == ':':
		return p.parseByteSeq()
	case c == '?':
		return p.parseBool()
	}
	return nil, p.fail("unrecognized bare item")
}

func (p *parser) parseNumber() (any, error) {
	start := p.i
	neg := false
	if p.peek() == '-' {
		neg = true
		p.i++
	}
	if p.eof() || p.peek() < '0' || p.peek() > '9' {
		return nil, p.fail("expected digit")
	}
	isDec := false
	numStart := p.i
	for !p.eof() {
		c := p.peek()
		if c >= '0' && c <= '9' {
			p.i++
		} else if c == '.' && !isDec {
			if p.i-numStart > 12 {
				return nil, p.fail("decimal integer part too long")
			}
			isDec = true
			p.i++
		} else {
			break
		}
		if !isDec && p.i-numStart > 15 {
			return nil, p.fail("integer too long")
		}
		if isDec && p.i-numStart > 16 {
			return nil, p.fail("decimal too long")
		}
	}
	str := p.s[start:p.i]
	if !isDec {
		n, err := strconv.ParseInt(str, 10, 64)
		if err != nil {
			return nil, p.fail("bad integer")
		}
		return n, nil
	}
	if strings.HasSuffix(str, ".") {
		return nil, p.fail("decimal ends with '.'")
	}
	if frac := str[strings.IndexByte(str, '.')+1:]; len(frac) > 3 {
		return nil, p.fail("decimal fraction too long")
	}
	_ = neg
	f, err := strconv.ParseFloat(str, 64)
	if err != nil {
		return nil, p.fail("bad decimal")
	}
	return Decimal(f), nil
}

func (p *parser) parseString() (any, error) {
	p.i++ // opening quote
	var b strings.Builder
	for !p.eof() {
		c := p.peek()
		p.i++
		switch {
		case c == '\\':
			if p.eof() {
				return nil, p.fail("dangling escape")
			}
			n := p.peek()
			if n != '"' && n != '\\' {
				return nil, p.fail("bad escape")
			}
			b.WriteByte(n)
			p.i++
		case c == '"':
			return b.String(), nil
		case c < 0x20 || c > 0x7e:
			return nil, p.fail("non-printable character in string")
		default:
			b.WriteByte(c)
		}
	}
	return nil, p.fail("unterminated string")
}

func (p *parser) parseToken() (any, error) {
	start := p.i
	p.i++
	for !p.eof() {
		c := p.peek()
		if isTChar(c) || c == ':' || c == '/' {
			p.i++
			continue
		}
		break
	}
	return Token(p.s[start:p.i]), nil
}

func isTChar(c byte) bool {
	if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') {
		return true
	}
	return strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0
}

func (p *parser) parseByteSeq() (any, error) {
	p.i++
	end := strings.IndexByte(p.s[p.i:], ':')
	if end < 0 {
		return nil, p.fail("unterminated byte sequence")
	}
	enc := p.s[p.i : p.i+end]
	for i := 0; i < len(enc); i++ {
		c := enc[i]
		if !((c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '+' || c == '/' || c == '=') {
			return nil, p.fail("invalid base64 character")
		}
	}
	p.i += end + 1
	b, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		// RFC 8941 §4.2.7: parsers SHOULD be lenient about missing padding.
		b, err = base64.RawStdEncoding.DecodeString(strings.TrimRight(enc, "="))
		if err != nil {
			return nil, p.fail("invalid base64")
		}
	}
	return b, nil
}

func (p *parser) parseBool() (any, error) {
	p.i++
	if p.eof() {
		return nil, p.fail("expected boolean")
	}
	c := p.peek()
	p.i++
	switch c {
	case '1':
		return true, nil
	case '0':
		return false, nil
	}
	return nil, p.fail("bad boolean")
}

// ---- serialization (RFC 8941 §4.1) ----

// SerializeBareItem serializes a bare item.
func SerializeBareItem(v any) (string, error) {
	switch x := v.(type) {
	case int64:
		if x > 999999999999999 || x < -999999999999999 {
			return "", fmt.Errorf("integer out of range")
		}
		return strconv.FormatInt(x, 10), nil
	case int:
		return SerializeBareItem(int64(x))
	case Decimal:
		f := math.RoundToEven(float64(x)*1000) / 1000
		s := strconv.FormatFloat(f, 'f', -1, 64)
		if !strings.Contains(s, ".") {
			s += ".0"
		}
		return s, nil
	case string:
		var b strings.Builder
		b.WriteByte('"')
		for i := 0; i < len(x); i++ {
			c := x[i]
			if c < 0x20 || c > 0x7e {
				return "", fmt.Errorf("non-printable character in string")
			}
			if c == '"' || c == '\\' {
				b.WriteByte('\\')
			}
			b.WriteByte(c)
		}
		b.WriteByte('"')
		return b.String(), nil
	case Token:
		return string(x), nil
	case []byte:
		return ":" + base64.StdEncoding.EncodeToString(x) + ":", nil
	case bool:
		if x {
			return "?1", nil
		}
		return "?0", nil
	}
	return "", fmt.Errorf("unsupported bare item %T", v)
}

// SerializeParams serializes parameters.
func SerializeParams(ps Params) (string, error) {
	var b strings.Builder
	for _, p := range ps {
		b.WriteByte(';')
		b.WriteString(p.Key)
		if v, ok := p.Value.(bool); ok && v {
			continue
		}
		s, err := SerializeBareItem(p.Value)
		if err != nil {
			return "", err
		}
		b.WriteByte('=')
		b.WriteString(s)
	}
	return b.String(), nil
}

// SerializeItem serializes an item with its parameters.
func SerializeItem(it Item) (string, error) {
	s, err := SerializeBareItem(it.Value)
	if err != nil {
		return "", err
	}
	ps, err := SerializeParams(it.Params)
	return s + ps, err
}

// SerializeInnerList serializes an inner list with its parameters.
func SerializeInnerList(il InnerList) (string, error) {
	var b strings.Builder
	b.WriteByte('(')
	for i, it := range il.Items {
		if i > 0 {
			b.WriteByte(' ')
		}
		s, err := SerializeItem(it)
		if err != nil {
			return "", err
		}
		b.WriteString(s)
	}
	b.WriteByte(')')
	ps, err := SerializeParams(il.Params)
	return b.String() + ps, err
}

// SerializeMemberValue serializes a dictionary member value (without the key). A
// bare true Item is serialized as "?1" followed by its parameters, as RFC 9421
// §2.1.2 requires for the key parameter.
func SerializeMemberValue(m Member) (string, error) {
	if m.List != nil {
		return SerializeInnerList(*m.List)
	}
	return SerializeItem(*m.Item)
}

// SerializeDictionary serializes a dictionary.
func SerializeDictionary(d Dictionary) (string, error) {
	var parts []string
	for _, m := range d {
		if m.Item != nil {
			if v, ok := m.Item.Value.(bool); ok && v {
				ps, err := SerializeParams(m.Item.Params)
				if err != nil {
					return "", err
				}
				parts = append(parts, m.Key+ps)
				continue
			}
		}
		v, err := SerializeMemberValue(m)
		if err != nil {
			return "", err
		}
		parts = append(parts, m.Key+"="+v)
	}
	return strings.Join(parts, ", "), nil
}

// SerializeList serializes a list.
func SerializeList(l []Member) (string, error) {
	var parts []string
	for _, m := range l {
		v, err := SerializeMemberValue(m)
		if err != nil {
			return "", err
		}
		parts = append(parts, v)
	}
	return strings.Join(parts, ", "), nil
}
