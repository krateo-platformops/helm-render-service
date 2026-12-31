package server_test

import (
	"encoding/json"
	"net/http"
	"sort"
	"strings"
	"testing"

	"github.com/krateo-platformops/helm-render-service/internal/render"
	"github.com/krateo-platformops/helm-render-service/internal/server"
)

// appWithRepo is the shape of a blueprint whose inputs belong to the tenant:
// the schema requires repository.org and repository.name and values.yaml gives
// neither a default. /render refuses it (its defaults fail the schema) before it
// can name the chart's digest; /inspect must not.
func appWithRepo(extra ...render.ChartFile) []render.ChartFile {
	files := []render.ChartFile{
		{Path: "Chart.yaml", Content: "apiVersion: v2\nname: app-with-repo\nversion: 0.1.3\nappVersion: \"2.0\"\ndescription: an app\nannotations:\n  krateo.io/x: \"v\"\n"},
		{Path: "values.yaml", Content: "repository: {}\nreplicas: 1\n"},
		{Path: "values.schema.json", Content: `{"type":"object","properties":{"repository":{"type":"object","required":["org","name"],"properties":{"org":{"type":"string"},"name":{"type":"string"}}}},"required":["repository"]}`},
		{Path: "templates/cm.yaml", Content: "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\ndata:\n  org: {{ .Values.repository.org }}\n"},
	}
	return append(files, extra...)
}

type inspectResp struct {
	Metadata struct {
		Name, Version, AppVersion, Description string
		Annotations                            map[string]string
	} `json:"metadata"`
	Values              map[string]interface{} `json:"values"`
	ValuesSchema        map[string]interface{} `json:"valuesSchema"`
	SandboxValues       map[string]interface{} `json:"sandboxValues"`
	SandboxValuesStatus string                 `json:"sandboxValuesStatus"`
	SandboxValuesDetail string                 `json:"sandboxValuesDetail"`
	Digest              string                 `json:"digest"`
	Error               string                 `json:"error"`
}

func inspectOCI(t *testing.T, files []render.ChartFile) (inspectResp, string, *fakeOCIPuller, http.Handler) {
	t.Helper()
	tgz := packageChart(t, "app-with-repo", files)
	fake := &fakeOCIPuller{charts: map[string][]byte{"ghcr.io/acme/app-with-repo:0.1.3": tgz}}
	h := newHandlerWith(t, server.Config{OCIPuller: fake})
	rec := post(t, h, "/inspect", map[string]interface{}{"chart": map[string]interface{}{"url": "oci://ghcr.io/acme/app-with-repo", "version": "0.1.3"}})
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	var resp inspectResp
	decodeBody(t, rec, &resp)
	return resp, fakeDigest(tgz), fake, h
}

// The control: the same chart through /render fails on its schema and names no
// digest; through /inspect it is named.
func TestInspectNamesAChartWhoseRequiredInputsHaveNoDefault(t *testing.T) {
	resp, digest, fake, h := inspectOCI(t, appWithRepo())
	if resp.Error != "" || resp.Digest != digest {
		t.Fatalf("digest = %q (error %q), want %q", resp.Digest, resp.Error, digest)
	}
	if resp.Metadata.Name != "app-with-repo" || resp.Metadata.Version != "0.1.3" || resp.Metadata.AppVersion != "2.0" || resp.Metadata.Annotations["krateo.io/x"] != "v" {
		t.Errorf("metadata = %+v", resp.Metadata)
	}
	if resp.Values["replicas"] == nil || resp.ValuesSchema == nil {
		t.Errorf("defaults or schema missing: %+v / %+v", resp.Values, resp.ValuesSchema)
	}
	if len(fake.pulled) != 1 {
		t.Errorf("pulled %v, want one pull", fake.pulled)
	}
	rec := post(t, h, "/render", map[string]interface{}{"chart": map[string]interface{}{"url": "oci://ghcr.io/acme/app-with-repo", "version": "0.1.3"}})
	var r struct{ Error, Digest string }
	decodeBody(t, rec, &r)
	if !strings.Contains(r.Error, "missing properties") || r.Digest != "" {
		t.Errorf("control: /render must fail on the schema with no digest, got error %q digest %q", r.Error, r.Digest)
	}
}

func TestInspectSandboxValues(t *testing.T) {
	cases := []struct {
		name   string
		file   string // "" = no file
		status string
		want   map[string]interface{}
		detail string
	}{
		{"no sandbox file", "", "none", nil, ""},
		{"a map", "repository:\n  org: acme\n  name: demo\n", "present", map[string]interface{}{"repository": map[string]interface{}{"org": "acme", "name": "demo"}}, ""},
		{"only comments is a present file with no overrides", "# nothing\n", "present", nil, ""},
		{"over 64 KiB", "a: " + strings.Repeat("x", 64<<10) + "\n", "oversize", nil, "bytes"},
		{"not a map", "- a\n- b\n", "not-a-map", nil, "the document is a"},
		{"not yaml", "a: [unclosed\n", "not-yaml", nil, ""},
	}
	for _, c := range cases {
		var extra []render.ChartFile
		if c.name != "no sandbox file" {
			extra = []render.ChartFile{{Path: "sandbox-values.yaml", Content: c.file}}
		}
		resp, _, _, _ := inspectOCI(t, appWithRepo(extra...))
		if resp.Error != "" || resp.Digest == "" {
			t.Errorf("%s: error %q digest %q: a refused sandbox file must not refuse the chart", c.name, resp.Error, resp.Digest)
		}
		if resp.SandboxValuesStatus != c.status {
			t.Errorf("%s: status %q, want %q", c.name, resp.SandboxValuesStatus, c.status)
		}
		if c.want == nil && resp.SandboxValues != nil && len(resp.SandboxValues) > 0 {
			t.Errorf("%s: sandboxValues %v, want absent", c.name, resp.SandboxValues)
		}
		if c.want != nil && !jsonEqual(resp.SandboxValues, c.want) {
			t.Errorf("%s: sandboxValues %v, want %v", c.name, resp.SandboxValues, c.want)
		}
		if !strings.Contains(resp.SandboxValuesDetail, c.detail) || (c.detail == "" && c.status != "not-yaml" && resp.SandboxValuesDetail != "") {
			t.Errorf("%s: detail %q, want it to hold %q", c.name, resp.SandboxValuesDetail, c.detail)
		}
	}
}

// A chart that cannot be fetched is data (200 with error), as for /render; a
// bad request is 400.
func TestInspectErrors(t *testing.T) {
	h := newHandlerWith(t, server.Config{OCIPuller: &fakeOCIPuller{charts: map[string][]byte{}}})
	rec := post(t, h, "/inspect", map[string]interface{}{"chart": map[string]interface{}{"url": "oci://ghcr.io/acme/missing", "version": "9.9.9"}})
	var resp inspectResp
	decodeBody(t, rec, &resp)
	if rec.Code != http.StatusOK || !strings.Contains(resp.Error, "oci://ghcr.io/acme/missing") {
		t.Errorf("missing chart: status %d error %q", rec.Code, resp.Error)
	}
	if rec := post(t, h, "/inspect", map[string]interface{}{}); rec.Code != http.StatusBadRequest {
		t.Errorf("no chart: status %d, want 400", rec.Code)
	}
}

// A reader tells "ships no CRDs" from "a service that does not say" by the
// field being there, so both fields are looked for in the bytes sent.
func TestInspectNamesTheResourceAndTheCRDs(t *testing.T) {
	crd := render.ChartFile{Path: "crds/things.yaml", Content: "apiVersion: apiextensions.k8s.io/v1\nkind: CustomResourceDefinition\nmetadata: {name: things.example.com}\nspec:\n  group: example.com\n  scope: Namespaced\n  names: {plural: things, kind: Thing}\n  versions: [{name: v1, served: true, storage: true}]\n"}
	broken := render.ChartFile{Path: "crds/broken.yaml", Content: "a: [unclosed\n"}
	for _, c := range []struct {
		name  string
		extra []render.ChartFile
		want  []string
	}{
		{"none", nil, []string{`"plural":"appwithrepoes"`, `"crds":[]`}},
		{"one", []render.ChartFile{crd}, []string{`"crds":[{"group":"example.com","plural":"things","kind":"Thing","scope":"Namespaced","versions":["v1"],"file":"app-with-repo/crds/things.yaml"}]`}},
		{"only a broken one", []render.ChartFile{broken}, []string{`"plural":"appwithrepoes"`, `"crds":[]`, `"crdsErrors":[{"file":"app-with-repo/crds/broken.yaml"`}},
	} {
		tgz := packageChart(t, "app-with-repo", appWithRepo(c.extra...))
		h := newHandlerWith(t, server.Config{OCIPuller: &fakeOCIPuller{charts: map[string][]byte{"ghcr.io/acme/app-with-repo:0.1.3": tgz}}})
		rec := post(t, h, "/inspect", map[string]interface{}{"chart": map[string]interface{}{"url": "oci://ghcr.io/acme/app-with-repo", "version": "0.1.3"}})
		body := rec.Body.String()
		for _, w := range append(c.want, `"digest":"`+fakeDigest(tgz)+`"`, `"sandboxValuesStatus":"none"`) {
			if rec.Code != http.StatusOK || !strings.Contains(body, w) {
				t.Errorf("%s: status %d, no %s in %s", c.name, rec.Code, w, body)
			}
		}
		if len(c.extra) > 0 {
			continue
		}
		var answer map[string]json.RawMessage
		if err := json.Unmarshal(rec.Body.Bytes(), &answer); err != nil {
			t.Fatal(err)
		}
		keys := []string{}
		for k := range answer {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		if got := strings.Join(keys, " "); got != "crds digest metadata plural sandboxValuesStatus values valuesSchema" {
			t.Errorf("%s: the answer's fields are %s", c.name, got)
		}
	}
}

func jsonEqual(a, b map[string]interface{}) bool {
	x, _ := json.Marshal(a)
	y, _ := json.Marshal(b)
	return string(x) == string(y)
}
