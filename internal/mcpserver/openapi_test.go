package mcpserver

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/ronskii2/agentgate/internal/config"
)

const spec30 = `{
  "openapi": "3.0.3",
  "info": {"title": "t", "version": "1"},
  "servers": [{"url": "https://api.example/v2/"}],
  "security": [{"key": []}],
  "components": {
    "securitySchemes": {"key": {"type": "apiKey", "in": "header", "name": "X-Key"}},
    "schemas": {"Pet": {"type": "object", "properties": {"name": {"type": "string"}}, "required": ["name"]}}
  },
  "paths": {
    "/pets/{petId}": {
      "parameters": [{"name": "petId", "in": "path", "required": true, "schema": {"type": "integer"}}],
      "get": {"operationId": "showPet", "security": [],
        "parameters": [{"name": "Authorization", "in": "header", "schema": {"type": "string"}},
                       {"name": "fields", "in": "query", "required": true, "schema": {"type": "array", "items": {"type": "string"}}}],
        "responses": {"200": {"description": "ok", "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Pet"}}}}}},
      "put": {"requestBody": {"required": true, "content": {"application/json": {"schema": {"$ref": "#/components/schemas/Pet"}}}},
        "responses": {"200": {"description": "ok"}}}
    },
    "/users/me": {"get": {"operationId": "who am i!", "responses": {"200": {"description": "ok"}}}}
  }
}`

func TestParseOpenAPI30(t *testing.T) {
	ops, err := ParseOpenAPI([]byte(spec30))
	if err != nil {
		t.Fatal(err)
	}
	by := map[string]*Operation{}
	for _, o := range ops {
		by[o.ID] = o
	}
	show := by["showPet"]
	if show == nil || show.Path != "/v2/pets/{petId}" || show.Safety != SafetyRead || show.HasSecurity {
		t.Fatalf("showPet: %+v", show)
	}
	if len(show.Params) != 2 {
		t.Errorf("reserved Authorization header must be skipped: %+v", show.Params)
	}
	req, _ := show.InputSchema["required"].([]string)
	if strings.Join(req, ",") != "fields,petId" {
		t.Errorf("required: %v", show.InputSchema["required"])
	}
	if show.OutputSchema == nil || show.OutputSchema["type"] != "object" {
		t.Errorf("output schema with inlined $ref: %v", show.OutputSchema)
	}
	put := by["put_v2_pets_petId"]
	if put == nil || put.Safety != SafetyWrite || !put.HasSecurity || !put.HasBody {
		t.Fatalf("generated put name / safety: %+v", ops)
	}
	body, _ := put.InputSchema["properties"].(map[string]any)["body"].(map[string]any)
	if body["type"] != "object" {
		t.Errorf("body schema: %v", body)
	}
	if by["who_am_i"] == nil {
		t.Errorf("operationId must be sanitized: %v", ops)
	}

	Policy{RuleFor: func(n string) string {
		if n == "who_am_i" {
			return "r1"
		}
		return ""
	}}.Apply(ops)
	if !show.Exposed || show.AuthMode != AuthNone {
		t.Errorf("showPet policy: %+v", show)
	}
	if put.Exposed || put.AuthMode != AuthPassthrough {
		t.Errorf("write op must be hidden by default: %+v", put)
	}
	if w := by["who_am_i"]; w.AuthMode != AuthStaticKey || w.RuleID != "r1" {
		t.Errorf("paid op: %+v", w)
	}
}

func TestParseOpenAPIRejectsGarbage(t *testing.T) {
	if _, err := ParseOpenAPI([]byte("swagger: '2.0'\ninfo: {title: x, version: '1'}\npaths: {}\n")); err == nil {
		t.Error("Swagger 2.0 accepted")
	}
}

func TestStaticKeySensitivePathWarning(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "openapi.json")
	os.WriteFile(p, []byte(spec30), 0o600)
	c := &config.Config{Sites: []config.Site{{ID: "s1"}}}
	s := &c.Sites[0]
	s.MCP.Enabled = true
	s.MCP.OpenAPISpec = p
	s.MCP.AllowWriteOps = []string{"nope"}
	s.X402.Enabled = true
	s.X402.Rules = []config.X402Rule{{ID: "r1", MatchMCPTool: "who_am_i"}}
	var is config.Issues
	validateOpenAPI(c, &is)
	all := strings.Join(is.Warnings, "\n")
	for _, want := range []string{"static_key) on GET /v2/users/me", "mcp.static_auth_env is empty", `"nope" matches no OpenAPI operation`} {
		if !strings.Contains(all, want) {
			t.Errorf("missing warning %q in:\n%s", want, all)
		}
	}
	for _, p := range []string{"/me", "/v1/users/{id}", "/account/settings", "/my"} {
		if !SensitivePathRe.MatchString(p) {
			t.Errorf("%s not flagged", p)
		}
	}
	for _, p := range []string{"/reports/emea", "/menu", "/usersettings"} {
		if SensitivePathRe.MatchString(p) {
			t.Errorf("%s wrongly flagged", p)
		}
	}
}

func TestFTSQueryIsSafe(t *testing.T) {
	if got := ftsQuery(`zebra" OR fish*) NEAR(`); got != `"zebra"* "OR"* "fish"* "NEAR"*` {
		t.Errorf("ftsQuery: %s", got)
	}
	if ftsQuery(`"()*`) != "" {
		t.Error("punctuation-only query must be empty")
	}
}
