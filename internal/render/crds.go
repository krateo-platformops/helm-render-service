package render

import (
	"fmt"
	"regexp"
	"strings"

	"helm.sh/helm/v3/pkg/chart"
	"sigs.k8s.io/yaml"
)

// Limits on what an inspect reads and answers about a chart's CRDs. What is
// left out because of one is named in Inspection.CRDsErrors.
const (
	// MaxCRDBytes bounds the CRD files read, all together. It is the default
	// output limit of a render, which contains the same files.
	MaxCRDBytes = 5 << 20
	// MaxCRDs bounds the CRDs listed.
	MaxCRDs = 1000
	// MaxCRDErrors bounds the problems listed.
	MaxCRDErrors = 100
	// maxCRDErrorText bounds one problem's text.
	maxCRDErrorText = 500
)

// CRD is a CustomResourceDefinition the chart ships in a crds/ directory.
type CRD struct {
	Group  string `json:"group"`
	Plural string `json:"plural"`
	Kind   string `json:"kind"`
	Scope  string `json:"scope"`
	// Versions are the versions it serves.
	Versions []string `json:"versions"`
	// File is the file's path from the chart's name on, with the subchart's
	// directory when a subchart ships it.
	File string `json:"file"`
}

// CRDError is a file in a crds/ directory, or a part of one, that is not in the
// list, and why.
type CRDError struct {
	File    string `json:"file"`
	Message string `json:"message"`
}

// crdDocument is what is read of one YAML document. Items is set for a List.
type crdDocument struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Metadata   struct {
		Name string `json:"name"`
	} `json:"metadata"`
	Spec struct {
		Group string `json:"group"`
		Names struct {
			Plural string `json:"plural"`
			Kind   string `json:"kind"`
		} `json:"names"`
		Scope    string `json:"scope"`
		Versions []struct {
			Name   string `json:"name"`
			Served bool   `json:"served"`
		} `json:"versions"`
	} `json:"spec"`
	Items []crdDocument `json:"items"`
}

// documentSeparator cuts a file where the decoder Helm installs it with does:
// at a line that starts with ---, whatever else is on that line.
var documentSeparator = regexp.MustCompile(`\n---[^\n]*`)

// shippedCRDs reads the CRDs of ch and of every subchart packaged in it: the
// files Helm takes for CRDs (chart.CRDObjects), in the order Helm installs them.
// The list is never nil. A CRD shipped twice is listed once, the first, as Helm
// keeps the first it creates. Templates are not rendered here, so a CRD that is
// a template is not found.
func shippedCRDs(ch *chart.Chart) ([]CRD, []CRDError) {
	list := []CRD{}
	var problems []CRDError
	report := func(file, format string, args ...interface{}) {
		text := fmt.Sprintf(format, args...)
		if len(text) > maxCRDErrorText {
			text = strings.ToValidUTF8(text[:maxCRDErrorText], "") + "..."
		}
		switch {
		case len(problems) < MaxCRDErrors:
			problems = append(problems, CRDError{File: file, Message: text})
		case len(problems) == MaxCRDErrors:
			problems = append(problems, CRDError{File: file, Message: fmt.Sprintf("more than %d problems; the rest are not listed", MaxCRDErrors)})
		}
	}

	seen := map[string]bool{}
	full := false
	add := func(file, where string, d crdDocument) {
		names := d.Spec.Names
		switch {
		case d.APIVersion != "" && d.Kind != "" && d.Kind != "CustomResourceDefinition" && !strings.HasPrefix(d.APIVersion, "apiextensions.k8s.io/"):
			// Another object, which Helm creates along with the CRDs: nothing is missing from the list.
		case d.Kind != "CustomResourceDefinition" || !strings.HasPrefix(d.APIVersion, "apiextensions.k8s.io/"):
			report(file, "%s is not a CustomResourceDefinition (apiVersion %q, kind %q)", where, d.APIVersion, d.Kind)
		case d.APIVersion != "apiextensions.k8s.io/v1":
			report(file, "%s: Kubernetes no longer serves %s", where, d.APIVersion)
		case d.Spec.Group == "" || names.Plural == "" || names.Kind == "":
			report(file, "%s: spec.group, spec.names.plural and spec.names.kind are required", where)
		case d.Metadata.Name != names.Plural+"."+d.Spec.Group:
			report(file, "%s: metadata.name is %q and must be %q", where, d.Metadata.Name, names.Plural+"."+d.Spec.Group)
		case seen[d.Metadata.Name]:
		case len(list) >= MaxCRDs:
			if !full {
				full = true
				report(file, "the chart ships more than %d CRDs; the list ends before %s", MaxCRDs, d.Metadata.Name)
			}
		default:
			seen[d.Metadata.Name] = true
			versions := []string{}
			for _, v := range d.Spec.Versions {
				if v.Served {
					versions = append(versions, v.Name)
				}
			}
			list = append(list, CRD{Group: d.Spec.Group, Plural: names.Plural, Kind: names.Kind, Scope: d.Spec.Scope, Versions: versions, File: file})
		}
	}

	read := 0
	for _, obj := range ch.CRDObjects() {
		file, data := obj.Filename, obj.File.Data
		if read+len(data) > MaxCRDBytes {
			report(file, "not read: the chart's CRD files are over the %d byte limit together", MaxCRDBytes)
			continue
		}
		read += len(data)
		for i, text := range documentSeparator.Split(string(data), -1) {
			where := fmt.Sprintf("document %d", i+1)
			var d *crdDocument
			if err := yaml.Unmarshal([]byte(text), &d); err != nil {
				report(file, "%s: %v", where, err)
				continue
			}
			if d == nil { // empty, or comments only
				continue
			}
			if strings.HasSuffix(d.Kind, "List") && d.Items != nil {
				for j, item := range d.Items {
					add(file, fmt.Sprintf("%s, item %d", where, j+1), item)
				}
				continue
			}
			add(file, where, *d)
		}
	}
	return list, problems
}
