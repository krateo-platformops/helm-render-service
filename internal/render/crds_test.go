package render

import (
	"bytes"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/chart/loader"
)

func crdYAML(group, plural string) string {
	return fmt.Sprintf(`apiVersion: apiextensions.k8s.io/v1
kind: CustomResourceDefinition
metadata:
  name: %[2]s.%[1]s
spec:
  group: %[1]s
  names: {plural: %[2]s, kind: Kind%[2]s}
  scope: Namespaced
  versions:
    - {name: v1alpha1, served: false, storage: false}
    - {name: v1, served: true, storage: true}
`, group, plural)
}

func inspectFiles(t *testing.T, files map[string]string) *Inspection {
	t.Helper()
	in := []*loader.BufferedFile{{Name: "Chart.yaml", Data: []byte("apiVersion: v2\nname: web-app\nversion: 1.2.3\n")}}
	for name, data := range files {
		in = append(in, &loader.BufferedFile{Name: name, Data: []byte(data)})
	}
	ch, err := loader.LoadFiles(in)
	if err != nil {
		t.Fatal(err)
	}
	return Inspect(ch)
}

func names(crds []CRD) map[string]string {
	out := map[string]string{}
	for _, c := range crds {
		out[c.Group+"/"+c.Plural] = c.File
	}
	return out
}

func TestShippedCRDs(t *testing.T) {
	in := inspectFiles(t, map[string]string{
		"crds/one.yaml":                 crdYAML("a.example.com", "ones"),
		"crds/more/two.yml":             "# a comment\n---\n" + crdYAML("a.example.com", "twos") + "--- # next\n" + crdYAML("a.example.com", "threes") + "---\n",
		"crds/four.json":                `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"fours.a.example.com"},"spec":{"group":"a.example.com","names":{"plural":"fours","kind":"Four"},"scope":"Cluster","versions":[]}}`,
		"crds/list.yaml":                "apiVersion: v1\nkind: List\nitems:\n  - " + strings.ReplaceAll(strings.TrimSpace(crdYAML("a.example.com", "fives")), "\n", "\n    ") + "\n",
		"crds/namespace.yaml":           "apiVersion: v1\nkind: Namespace\nmetadata: {name: x}\n",
		"crds/README.md":                "not a manifest, and Helm does not take it for one",
		"templates/crd.yaml":            crdYAML("a.example.com", "templated"),
		"charts/sub/Chart.yaml":         "apiVersion: v2\nname: sub\nversion: 0.1.0\n",
		"charts/sub/crds/six.yaml":      crdYAML("b.example.com", "sixes"),
		"charts/sub/crds/one-more.yaml": crdYAML("a.example.com", "ones"),
	})
	want := map[string]string{
		"a.example.com/ones":   "web-app/crds/one.yaml",
		"a.example.com/twos":   "web-app/crds/more/two.yml",
		"a.example.com/threes": "web-app/crds/more/two.yml",
		"a.example.com/fours":  "web-app/crds/four.json",
		"a.example.com/fives":  "web-app/crds/list.yaml",
		"b.example.com/sixes":  "web-app/charts/sub/crds/six.yaml",
	}
	if got := names(in.CRDs); !reflect.DeepEqual(got, want) || len(in.CRDs) != len(want) {
		t.Errorf("crds = %v\nwant %v", got, want)
	}
	if len(in.CRDsErrors) != 0 {
		t.Errorf("errors = %+v", in.CRDsErrors)
	}
	for _, c := range in.CRDs {
		if c.Plural == "ones" && !reflect.DeepEqual(c, CRD{Group: "a.example.com", Plural: "ones", Kind: "Kindones", Scope: "Namespaced", Versions: []string{"v1"}, File: "web-app/crds/one.yaml"}) {
			t.Errorf("one entry = %+v", c)
		}
		if c.Versions == nil {
			t.Errorf("%s: versions is nil", c.Plural)
		}
	}
}

func TestNoCRDsIsAnEmptyList(t *testing.T) {
	in := inspectFiles(t, map[string]string{"templates/crd.yaml": crdYAML("a.example.com", "templated")})
	if in.CRDs == nil || len(in.CRDs) != 0 || in.CRDsErrors != nil {
		t.Errorf("crds = %#v, errors = %+v", in.CRDs, in.CRDsErrors)
	}
}

// What cannot be listed is named, and neither the rest of its file nor the rest
// of the answer is lost.
func TestBrokenCRDsAreNamed(t *testing.T) {
	good := crdYAML("a.example.com", "goods")
	for _, c := range []struct{ name, file, message string }{
		{"not YAML", "a: [unclosed\n", "document 1"},
		{"a template", "{{ if .Values.x }}\na: b\n{{ end }}\n", "document 1"},
		{"no kind", "metadata: {name: x}\n", `not a CustomResourceDefinition (apiVersion "", kind "")`},
		{"a misspelt kind", strings.Replace(crdYAML("a.example.com", "bads"), "kind: CustomResourceDefinition", "kind: CustomResourceDefinitions", 1), "is not a CustomResourceDefinition"},
		{"not a map", "- a\n", "document 1"},
		{"a wrong type", strings.Replace(crdYAML("a.example.com", "bads"), "names: {plural: bads, kind: Kindbads}", "names: bads", 1), "document 1"},
		{"no group", strings.Replace(crdYAML("a.example.com", "bads"), "  group: a.example.com\n", "", 1), "are required"},
		{"another name", strings.Replace(crdYAML("a.example.com", "bads"), "name: bads.a.example.com", "name: bads", 1), `must be "bads.a.example.com"`},
		{"v1beta1", strings.Replace(crdYAML("a.example.com", "bads"), "apiextensions.k8s.io/v1", "apiextensions.k8s.io/v1beta1", 1), "no longer serves"},
	} {
		in := inspectFiles(t, map[string]string{"crds/x.yaml": c.file + "---\n" + good})
		if got := names(in.CRDs); len(got) != 1 || got["a.example.com/goods"] == "" {
			t.Errorf("%s: crds = %v, want the good one", c.name, got)
		}
		if len(in.CRDsErrors) != 1 || in.CRDsErrors[0].File != "web-app/crds/x.yaml" || !strings.Contains(in.CRDsErrors[0].Message, c.message) {
			t.Errorf("%s: errors = %+v, want %q", c.name, in.CRDsErrors, c.message)
		}
		if in.Plural != "webapps" || in.Metadata.Name != "web-app" {
			t.Errorf("%s: the rest of the answer is lost: %+v", c.name, in)
		}
	}
}

func TestCRDLimits(t *testing.T) {
	var many bytes.Buffer
	for i := 0; i < MaxCRDs+5; i++ {
		many.WriteString("---\n" + crdYAML("a.example.com", fmt.Sprintf("k%d", i)))
	}
	in := inspectFiles(t, map[string]string{"crds/x.yaml": many.String()})
	if len(in.CRDs) != MaxCRDs || len(in.CRDsErrors) != 1 || !strings.Contains(in.CRDsErrors[0].Message, "more than 1000 CRDs") {
		t.Errorf("count: %d listed, errors %+v", len(in.CRDs), in.CRDsErrors)
	}

	in = inspectFiles(t, map[string]string{"crds/x.yaml": strings.Repeat("---\nkind: Wrong\n", MaxCRDErrors+50)})
	if len(in.CRDsErrors) != MaxCRDErrors+1 || !strings.Contains(in.CRDsErrors[MaxCRDErrors].Message, "the rest are not listed") {
		t.Errorf("problems: %d", len(in.CRDsErrors))
	}

	// The file over the limit is left out, not the one after it.
	ch, err := loader.LoadFiles([]*loader.BufferedFile{
		{Name: "Chart.yaml", Data: []byte("apiVersion: v2\nname: web-app\nversion: 1.2.3\n")},
		{Name: "crds/a.yaml", Data: []byte("#" + strings.Repeat("x", MaxCRDBytes) + "\n" + crdYAML("a.example.com", "bigs"))},
		{Name: "crds/b.yaml", Data: []byte(crdYAML("a.example.com", "smalls"))},
	})
	if err != nil {
		t.Fatal(err)
	}
	in = Inspect(ch)
	if len(in.CRDs) != 1 || in.CRDs[0].Plural != "smalls" || len(in.CRDsErrors) != 1 || !strings.Contains(in.CRDsErrors[0].Message, "byte limit") {
		t.Errorf("size: %+v, errors %+v", in.CRDs, in.CRDsErrors)
	}

	in = inspectFiles(t, map[string]string{"crds/x.yaml": "kind: " + strings.Repeat("é", 5000) + "\n"})
	if len(in.CRDsErrors) != 1 || len(in.CRDsErrors[0].Message) > maxCRDErrorText+3 {
		t.Errorf("text: %+v", in.CRDsErrors)
	}
}
