package render

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
)

func chartNamed(t *testing.T, chartYAML string) *chart.Chart {
	t.Helper()
	ch, err := loader.LoadFiles([]*loader.BufferedFile{{Name: "Chart.yaml", Data: []byte(chartYAML)}})
	if err != nil {
		t.Fatalf("load %q: %v", chartYAML, err)
	}
	return ch
}

// The rule is core-provider's, so the expected values are too: testdata/plurals.json
// was written by its own functions (the file says which). A change of flect here
// that core-provider has not made fails this test.
func TestPluralIsTheOneCoreProviderServes(t *testing.T) {
	raw, err := os.ReadFile("../../testdata/plurals.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Rows []struct{ Name, Kind, Plural string } `json:"rows"`
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	if len(table.Rows) < 100 {
		t.Fatalf("only %d rows", len(table.Rows))
	}
	for _, r := range table.Rows {
		got, detail := blueprintResource(chartNamed(t, fmt.Sprintf("apiVersion: v2\nname: %s\nversion: 1.2.3\n", r.Name)))
		if got != r.Plural {
			t.Errorf("chart %q: plural %q, core-provider's is %q (kind %s)", r.Name, got, r.Plural, r.Kind)
		}
		if got == "" && detail == "" {
			t.Errorf("chart %q: no plural and no reason", r.Name)
		}
	}
}

func TestPluralDetail(t *testing.T) {
	for _, c := range []struct{ name, chartYAML, plural, detail string }{
		{"a usual name", "apiVersion: v2\nname: web-app\nversion: 1.2.3\n", "webapps", ""},
		{"a quoted name", "apiVersion: v2\nname: \"on\"\nversion: 1.2.3\n", "ons", ""},
		{"a name YAML reads as a boolean", "apiVersion: v2\nname: on\nversion: 1.2.3\n", "", "name must be a string"},
		{"a version YAML reads as a number", "apiVersion: v2\nname: web-app\nversion: 1.0\n", "", "version must be a string"},
		{"too long for a list kind", "apiVersion: v2\nname: " + strings.Repeat("b", 60) + "\nversion: 1.2.3\n", "", "63 characters"},
		{"a digit first", "apiVersion: v2\nname: 3scale\nversion: 1.2.3\n", "", `"3scales", which Kubernetes refuses`},
	} {
		plural, detail := blueprintResource(chartNamed(t, c.chartYAML))
		if plural != c.plural || !strings.Contains(detail, c.detail) || (c.detail == "") != (detail == "") {
			t.Errorf("%s: %q, %q; want %q, %q", c.name, plural, detail, c.plural, c.detail)
		}
	}
	if plural, detail := blueprintResource(&chart.Chart{}); plural != "" || detail == "" {
		t.Errorf("no metadata: %q, %q", plural, detail)
	}
}
