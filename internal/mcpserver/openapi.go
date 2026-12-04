package mcpserver

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"

	"github.com/pb33f/libopenapi"
	"github.com/pb33f/libopenapi/datamodel/high/base"
	v3 "github.com/pb33f/libopenapi/datamodel/high/v3"
	"gopkg.in/yaml.v3"

	"github.com/ronskii2/agentgate/internal/store"
)

// Safety classes and auth modes of the operations table (SPEC §4.3, §5.4).
const (
	SafetyRead        = "read"
	SafetyWrite       = "write"
	SafetyDestructive = "destructive"

	AuthNone        = "none"
	AuthStaticKey   = "static_key"
	AuthPassthrough = "passthrough_bearer"
)

// Param is an OpenAPI parameter mapped to a tool argument.
type Param struct {
	Name     string // OpenAPI name
	In       string // path | query | header
	Arg      string // tool argument name
	Required bool
}

// Operation is an OpenAPI operation that may be exposed as an MCP tool.
type Operation struct {
	ID           string // tool name
	OperationID  string // original operationId ("" if generated)
	Method       string
	Path         string // upstream path template including the server base path
	Summary      string
	Description  string
	InputSchema  map[string]any
	OutputSchema map[string]any
	Safety       string
	HasSecurity  bool
	HasBody      bool
	Params       []Param
	// Set by Policy.
	Exposed  bool
	AuthMode string
	RuleID   string
}

var toolNameRe = regexp.MustCompile(`[^A-Za-z0-9_-]+`)

// ParseOpenAPI parses an OpenAPI 3.0/3.1 document into operations.
func ParseOpenAPI(spec []byte) ([]*Operation, error) {
	doc, err := libopenapi.NewDocument(spec)
	if err != nil {
		return nil, fmt.Errorf("openapi: %w", err)
	}
	model, err := doc.BuildV3Model()
	if err != nil {
		return nil, fmt.Errorf("openapi: %w", err)
	}
	if model == nil {
		return nil, fmt.Errorf("openapi: not an OpenAPI 3 document")
	}
	d := model.Model
	prefix := ""
	if len(d.Servers) > 0 {
		if u, err := url.Parse(d.Servers[0].URL); err == nil {
			prefix = strings.TrimRight(u.Path, "/")
		}
	}
	globalSecurity := len(d.Security) > 0
	var ops []*Operation
	used := map[string]int{}
	if d.Paths == nil || d.Paths.PathItems == nil {
		return nil, nil
	}
	for path, item := range d.Paths.PathItems.FromOldest() {
		for _, mo := range []struct {
			m  string
			op *v3.Operation
		}{{"GET", item.Get}, {"HEAD", item.Head}, {"POST", item.Post}, {"PUT", item.Put}, {"PATCH", item.Patch}, {"DELETE", item.Delete}} {
			if mo.op == nil {
				continue
			}
			op := buildOperation(mo.m, prefix+path, item, mo.op, globalSecurity)
			// Unique, MCP-compatible tool names.
			n := op.ID
			if used[n] > 0 {
				op.ID = fmt.Sprintf("%s_%d", n, used[n]+1)
			}
			used[n]++
			ops = append(ops, op)
		}
	}
	return ops, nil
}

func buildOperation(method, path string, item *v3.PathItem, o *v3.Operation, globalSecurity bool) *Operation {
	name := o.OperationId
	if name == "" {
		name = strings.ToLower(method) + "_" + strings.Trim(path, "/")
	}
	name = strings.Trim(toolNameRe.ReplaceAllString(name, "_"), "_")
	if len(name) > 64 {
		name = name[:64]
	}
	if name == "" {
		name = strings.ToLower(method) + "_root"
	}
	op := &Operation{ID: name, OperationID: o.OperationId, Method: method, Path: path, Summary: o.Summary, Description: o.Description}
	switch method {
	case "GET", "HEAD":
		op.Safety = SafetyRead
	case "DELETE":
		op.Safety = SafetyDestructive
	default:
		op.Safety = SafetyWrite
	}
	// Operation-level security overrides the global one; an explicit empty list
	// means "no security".
	if o.Security != nil {
		op.HasSecurity = len(o.Security) > 0 && !onlyEmpty(o.Security)
	} else {
		op.HasSecurity = globalSecurity
	}
	props := map[string]any{}
	var required []string
	seen := map[string]bool{}
	params := append([]*v3.Parameter{}, item.Parameters...)
	params = append(params, o.Parameters...)
	// Operation parameters override path-item parameters with the same name+in.
	byKey := map[string]*v3.Parameter{}
	var order []string
	for _, p := range params {
		if p == nil || (p.In != "path" && p.In != "query" && p.In != "header") {
			continue
		}
		k := p.In + ":" + p.Name
		if _, ok := byKey[k]; !ok {
			order = append(order, k)
		}
		byKey[k] = p
	}
	for _, k := range order {
		p := byKey[k]
		if p.In == "header" && isReservedHeader(p.Name) {
			continue
		}
		arg := p.Name
		if seen[arg] {
			arg = p.In + "_" + p.Name
		}
		seen[arg] = true
		req := p.In == "path" || (p.Required != nil && *p.Required)
		op.Params = append(op.Params, Param{Name: p.Name, In: p.In, Arg: arg, Required: req})
		sch := schemaJSON(p.Schema)
		if sch == nil {
			sch = map[string]any{"type": "string"}
		}
		if p.Description != "" {
			sch["description"] = p.Description
		}
		props[arg] = sch
		if req {
			required = append(required, arg)
		}
	}
	if o.RequestBody != nil && o.RequestBody.Content != nil {
		for mt, media := range o.RequestBody.Content.FromOldest() {
			if !strings.Contains(mt, "json") {
				continue
			}
			sch := schemaJSON(media.Schema)
			if sch == nil {
				sch = map[string]any{}
			}
			if o.RequestBody.Description != "" {
				sch["description"] = o.RequestBody.Description
			}
			props["body"] = sch
			op.HasBody = true
			if o.RequestBody.Required != nil && *o.RequestBody.Required {
				required = append(required, "body")
			}
			break
		}
	}
	sort.Strings(required)
	in := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		in["required"] = required
	}
	op.InputSchema = in
	if o.Responses != nil && o.Responses.Codes != nil {
		for code, resp := range o.Responses.Codes.FromOldest() {
			if !strings.HasPrefix(code, "2") || resp == nil || resp.Content == nil {
				continue
			}
			for mt, media := range resp.Content.FromOldest() {
				if strings.Contains(mt, "json") {
					if s := schemaJSON(media.Schema); s != nil && s["type"] == "object" {
						op.OutputSchema = s
					}
					break
				}
			}
			break
		}
	}
	return op
}

func onlyEmpty(reqs any) bool {
	b, _ := json.Marshal(reqs)
	var arr []map[string]any
	if json.Unmarshal(b, &arr) != nil {
		return false
	}
	for _, r := range arr {
		if len(r) > 0 {
			return false
		}
	}
	return true
}

func isReservedHeader(name string) bool {
	switch strings.ToLower(name) {
	case "authorization", "cookie", "host", "content-length", "content-type", "accept", "idempotency-key", "connection", "transfer-encoding":
		return true
	}
	return strings.HasPrefix(strings.ToLower(name), "x-agentgate-")
}

// schemaJSON renders a schema with $refs inlined as a JSON-compatible map. Circular
// or unrenderable schemas yield nil (the argument is then unconstrained).
func schemaJSON(sp *base.SchemaProxy) (out map[string]any) {
	if sp == nil {
		return nil
	}
	defer func() {
		if recover() != nil {
			out = nil
		}
	}()
	sch := sp.Schema()
	if sch == nil {
		return nil
	}
	y, err := sch.RenderInline()
	if err != nil {
		return nil
	}
	var v any
	if yaml.Unmarshal(y, &v) != nil {
		return nil
	}
	m, ok := sanitizeJSONValue(v).(map[string]any)
	if !ok {
		return nil
	}
	if _, err := json.Marshal(m); err != nil {
		return nil
	}
	return m
}

// sanitizeJSONValue converts YAML-decoded values (which may contain map[any]any
// from non-string YAML keys) into JSON-marshalable types so mcp.Server.AddTool
// cannot panic.
func sanitizeJSONValue(v any) any {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[k] = sanitizeJSONValue(val)
		}
		return out
	case map[any]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			out[fmt.Sprint(k)] = sanitizeJSONValue(val)
		}
		return out
	case []any:
		out := make([]any, len(x))
		for i, val := range x {
			out[i] = sanitizeJSONValue(val)
		}
		return out
	default:
		return v
	}
}

// Policy decides exposure and authorization of operations (SPEC §5.4):
//   - only read operations are exposed by default; write and destructive ones
//     must be listed in allow_write_ops / allow_destructive_ops (by tool name or
//     operationId);
//   - an operation with an x402 rule (match_mcp_tool or matching HTTP match_path)
//     uses static_key;
//   - a free operation with an OpenAPI security block uses passthrough_bearer;
//   - otherwise none.
type Policy struct {
	AllowWrite       []string
	AllowDestructive []string
	// RuleFor returns the x402 rule id for a tool name ("" when free).
	RuleFor func(tool string) string
	// RuleForOp returns the x402 rule id for an operation (tool name or HTTP route).
	RuleForOp func(op *Operation) string
}

// Apply sets Exposed, AuthMode and RuleID on every operation.
func (p Policy) Apply(ops []*Operation) {
	in := func(list []string, op *Operation) bool {
		for _, x := range list {
			if x == op.ID || (op.OperationID != "" && x == op.OperationID) {
				return true
			}
		}
		return false
	}
	for _, op := range ops {
		switch op.Safety {
		case SafetyRead:
			op.Exposed = true
		case SafetyWrite:
			op.Exposed = in(p.AllowWrite, op)
		case SafetyDestructive:
			op.Exposed = in(p.AllowDestructive, op)
		}
		if p.RuleForOp != nil {
			op.RuleID = p.RuleForOp(op)
		} else if p.RuleFor != nil {
			op.RuleID = p.RuleFor(op.ID)
		}
		switch {
		case op.RuleID != "":
			op.AuthMode = AuthStaticKey
		case op.HasSecurity:
			op.AuthMode = AuthPassthrough
		default:
			op.AuthMode = AuthNone
		}
	}
}

// SensitivePathRe matches upstream paths that usually return data of the calling
// user; injecting a shared service key there leaks one account to every payer.
var SensitivePathRe = regexp.MustCompile(`(?i)/(me|my|self|user|users|account|accounts|profile|session)(/|$|\{)`)

// Save replaces the operations table with ops.
func Save(ctx context.Context, db *store.DB, ops []*Operation) error {
	return db.Tx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `DELETE FROM operations`); err != nil {
			return err
		}
		now := store.Now()
		for _, op := range ops {
			in, _ := json.Marshal(op.InputSchema)
			var out any
			if op.OutputSchema != nil {
				b, _ := json.Marshal(op.OutputSchema)
				out = string(b)
			}
			exposed := 0
			if op.Exposed {
				exposed = 1
			}
			var rule any
			if op.RuleID != "" {
				rule = op.RuleID
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO operations (op_id, http_method, upstream_path, summary, description, input_schema_json,
				output_schema_json, safety_class, mcp_exposed, auth_mode, x402_rule_id, updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,?,?)`,
				op.ID, op.Method, op.Path, op.Summary, op.Description, string(in), out, op.Safety, exposed, op.AuthMode, rule, now); err != nil {
				return err
			}
		}
		return nil
	})
}
