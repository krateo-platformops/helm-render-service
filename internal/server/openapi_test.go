package server

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"
)

func fetchSpec(t *testing.T) map[string]any {
	t.Helper()
	w := httptest.NewRecorder()
	New(Config{}).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/openapi.json", nil))
	if w.Code != http.StatusOK {
		t.Fatalf("GET /openapi.json = %d: %s", w.Code, w.Body.String())
	}
	var doc map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &doc); err != nil {
		t.Fatalf("/openapi.json is not JSON: %v", err)
	}
	return doc
}

// TestOpenAPI_OperationsMatchRegisteredRoutes fails when a route is registered and not
// described, or described and not registered. A route is a method and a path.
func TestOpenAPI_OperationsMatchRegisteredRoutes(t *testing.T) {
	doc := fetchSpec(t)
	if v, _ := doc["openapi"].(string); !strings.HasPrefix(v, "3.1.") {
		t.Fatalf("openapi = %q, want 3.1.x", v)
	}

	_, patterns := (&server{cfg: Config{}.withDefaults()}).newMux()
	registered := map[string]bool{}
	for _, p := range patterns {
		method, path, _ := strings.Cut(p, " ")
		registered[strings.ToLower(method)+" "+path] = true
	}

	described := map[string]bool{}
	paths, _ := doc["paths"].(map[string]any)
	for path, rawItem := range paths {
		item, _ := rawItem.(map[string]any)
		for method := range item {
			described[method+" "+path] = true
		}
	}

	var problems []string
	for r := range registered {
		if !described[r] {
			problems = append(problems, "registered but not in the spec: "+r)
		}
	}
	for d := range described {
		if !registered[d] {
			problems = append(problems, "in the spec but not registered: "+d)
		}
	}
	sort.Strings(problems)
	if len(problems) > 0 {
		t.Fatalf("route table and OpenAPI document differ:\n  %s", strings.Join(problems, "\n  "))
	}
}

// TestOpenAPI_DeclaresNoAuth pins the claim the document makes about security: the
// router has no authentication, so the document must not declare any.
func TestOpenAPI_DeclaresNoAuth(t *testing.T) {
	doc := fetchSpec(t)
	if sec, _ := doc["security"].([]any); len(sec) != 0 {
		t.Errorf("document declares security %v, but no route enforces any", sec)
	}
	comps, _ := doc["components"].(map[string]any)
	if _, ok := comps["securitySchemes"]; ok {
		t.Error("document declares securitySchemes, but no route enforces any")
	}
	paths, _ := doc["paths"].(map[string]any)
	for path, rawItem := range paths {
		item, _ := rawItem.(map[string]any)
		for method, rawOp := range item {
			if op, _ := rawOp.(map[string]any); op["security"] != nil {
				t.Errorf("%s %s declares security, but no route enforces any", method, path)
			}
		}
	}
}

// TestOpenAPI_RefsResolve keeps every $ref pointing at a component that exists.
func TestOpenAPI_RefsResolve(t *testing.T) {
	doc := fetchSpec(t)
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case map[string]any:
			if ref, ok := x["$ref"].(string); ok {
				var cur any = doc
				for _, part := range strings.Split(strings.TrimPrefix(ref, "#/"), "/") {
					m, _ := cur.(map[string]any)
					if cur = m[part]; cur == nil {
						t.Errorf("unresolved $ref %s", ref)
						return
					}
				}
			}
			for _, c := range x {
				walk(c)
			}
		case []any:
			for _, c := range x {
				walk(c)
			}
		}
	}
	walk(doc)
}
