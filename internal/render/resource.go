package render

import (
	"fmt"
	"strings"
	"unicode"

	"github.com/gobuffalo/flect"
	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chartutil"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/yaml"
)

// blueprintResource is the resource plural core-provider generates for ch under
// composition.krateo.io, or "" and why there is none.
//
// The rule is core-provider's, in its two steps: the Kind from the chart's name
// (internal/tools/chart/chartfs, GroupVersionKind) and the plural from the Kind
// (plumbing/crdgen, assembleCRD). flect does the work in both, so its version in
// go.mod must be core-provider's; testdata/plurals.json, written by
// core-provider's own functions, fails the tests when the two part.
func blueprintResource(ch *chart.Chart) (plural, detail string) {
	name, err := servedChartName(ch)
	if err != nil {
		return "", err.Error()
	}
	kind := flect.Pascalize(toGolangName(name))
	plural = strings.ToLower(flect.Pluralize(kind))
	// What Kubernetes requires of a CRD's names (the singular is the Kind in
	// lower case). core-provider generates no CRD that fails it.
	for _, n := range []string{plural, strings.ToLower(kind), strings.ToLower(kind) + "list"} {
		if errs := validation.IsDNS1035Label(n); len(errs) > 0 {
			return "", fmt.Sprintf("the chart name %q gives the resource name %q, which Kubernetes refuses: %s", name, n, strings.Join(errs, "; "))
		}
	}
	return plural, ""
}

// servedChartName is the chart's name as core-provider reads it: from the
// Chart.yaml itself, where name and version must be strings. Helm is more
// lenient (an unquoted `name: on` loads as "true"), but core-provider refuses
// such a chart, so no resource is ever served for it.
func servedChartName(ch *chart.Chart) (string, error) {
	for _, f := range ch.Raw {
		if f.Name != chartutil.ChartfileName {
			continue
		}
		var doc map[string]interface{}
		if err := yaml.Unmarshal(f.Data, &doc); err != nil {
			return "", fmt.Errorf("Chart.yaml: %w", err)
		}
		for _, field := range []string{"version", "name"} {
			if s, ok := doc[field].(string); !ok || s == "" {
				return "", fmt.Errorf("Chart.yaml: %s must be a string and is %v; quote it", field, doc[field])
			}
		}
		return doc["name"].(string), nil
	}
	if ch.Metadata == nil || ch.Metadata.Name == "" {
		return "", fmt.Errorf("the chart has no name")
	}
	return ch.Metadata.Name, nil
}

// toGolangName is core-provider's strutil.ToGolangName, unchanged in behaviour:
// it cuts at every character that is neither a letter nor a digit, starts each
// part with a capital, and puts "_" before a name that begins with a digit.
func toGolangName(s string) string {
	var out strings.Builder
	for i, part := range splitName(s) {
		if part == "" {
			continue
		}
		if i == 0 && part[0] >= '0' && part[0] <= '9' {
			out.WriteByte('_')
		}
		out.WriteString(strings.ToUpper(part[:1]) + part[1:])
	}
	return out.String()
}

// splitName keeps the empty part before a leading separator, which decides
// whether a digit is the name's first character.
func splitName(s string) []string {
	parts, start := []string{}, 0
	for i, r := range s {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			parts = append(parts, s[start:i])
			start = i + len(string(r))
		}
	}
	return append(parts, s[start:])
}
