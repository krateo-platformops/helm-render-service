package render

import (
	"encoding/json"
	"fmt"

	"helm.sh/helm/v3/pkg/chart"
	"sigs.k8s.io/yaml"
)

// SandboxValuesFile is the chart's root file holding the values its sandbox
// test installs with, and MaxSandboxValuesBytes bounds it. Both are the
// blueprint sandbox runner's own (blueprint-sandbox-runner internal/chart):
// the same name and the same cap, so an inspect answers what the runner will
// read.
const (
	SandboxValuesFile     = "sandbox-values.yaml"
	MaxSandboxValuesBytes = 64 << 10
)

// SandboxValuesStatus says what the chart's sandbox file is. The words for the
// refusals are the runner's own preflight reasons.
const (
	SandboxValuesPresent  = "present"   // a YAML map (an empty file counts: no overrides)
	SandboxValuesNone     = "none"      // the chart ships no such file
	SandboxValuesOversize = "oversize"  // over MaxSandboxValuesBytes
	SandboxValuesNotYAML  = "not-yaml"  // does not parse
	SandboxValuesNotMap   = "not-a-map" // parses, but is not a map
)

// Metadata is the chart's identity as Chart.yaml declares it.
type Metadata struct {
	Name        string            `json:"name"`
	Version     string            `json:"version"`
	AppVersion  string            `json:"appVersion,omitempty"`
	Description string            `json:"description,omitempty"`
	Annotations map[string]string `json:"annotations"`
}

// Inspection is what a loaded chart declares, without rendering it and without
// checking any values against its schema. It is the 200 body of POST /inspect
// (the source's digests are added by the caller, as for a render).
type Inspection struct {
	Metadata     Metadata               `json:"metadata"`
	Values       map[string]interface{} `json:"values"`
	ValuesSchema json.RawMessage        `json:"valuesSchema,omitempty"`
	// SandboxValues is the chart's sandbox-values.yaml, only when its status is
	// "present"; otherwise absent, and SandboxValuesStatus says why.
	SandboxValues       map[string]interface{} `json:"sandboxValues,omitempty"`
	SandboxValuesStatus string                 `json:"sandboxValuesStatus"`
	// SandboxValuesDetail is the parser's or the size's words for a refusal.
	SandboxValuesDetail string `json:"sandboxValuesDetail,omitempty"`
	Digest              string `json:"digest,omitempty"`
	ArchiveDigest       string `json:"archiveDigest,omitempty"`
	IndexDigest         string `json:"indexDigest,omitempty"`
	// Plural is the resource core-provider serves for this chart under
	// composition.krateo.io. "" when it serves none.
	Plural string `json:"plural"`
	// PluralDetail says why Plural is "".
	PluralDetail string `json:"pluralDetail,omitempty"`
	// CRDs are the CustomResourceDefinitions in the chart's crds/ directory and
	// in those of its packaged subcharts. Never nil: [] when there are none.
	CRDs []CRD `json:"crds"`
	// CRDsErrors names what is in a crds/ directory and not in CRDs, and why.
	CRDsErrors []CRDError `json:"crdsErrors,omitempty"`
}

// Inspect reads what ch declares. It never renders a template and never
// validates values, so a chart whose inputs have no default is inspected like
// any other.
func Inspect(ch *chart.Chart) *Inspection {
	in := &Inspection{Values: defaultValues(ch), SandboxValuesStatus: SandboxValuesNone}
	in.Metadata.Annotations = map[string]string{}
	if ch.Metadata != nil {
		m := ch.Metadata
		in.Metadata.Name, in.Metadata.Version = m.Name, m.Version
		in.Metadata.AppVersion, in.Metadata.Description = m.AppVersion, m.Description
		for k, v := range m.Annotations {
			in.Metadata.Annotations[k] = v
		}
	}
	in.Plural, in.PluralDetail = blueprintResource(ch)
	in.CRDs, in.CRDsErrors = shippedCRDs(ch)
	if len(ch.Schema) > 0 && json.Valid(ch.Schema) {
		in.ValuesSchema = json.RawMessage(ch.Schema)
	}
	for _, f := range ch.Files {
		if f.Name != SandboxValuesFile {
			continue
		}
		if len(f.Data) > MaxSandboxValuesBytes {
			in.SandboxValuesStatus, in.SandboxValuesDetail = SandboxValuesOversize, fmt.Sprintf("%d bytes, over the %d byte limit", len(f.Data), MaxSandboxValuesBytes)
			break
		}
		var doc interface{}
		if err := yaml.Unmarshal(f.Data, &doc); err != nil {
			in.SandboxValuesStatus, in.SandboxValuesDetail = SandboxValuesNotYAML, err.Error()
			break
		}
		switch v := doc.(type) {
		case nil: // an empty file or only comments: no overrides, as the runner reads it
			in.SandboxValuesStatus = SandboxValuesPresent
		case map[string]interface{}:
			in.SandboxValuesStatus, in.SandboxValues = SandboxValuesPresent, v
		default:
			in.SandboxValuesStatus, in.SandboxValuesDetail = SandboxValuesNotMap, fmt.Sprintf("the document is a %T", doc)
		}
		break
	}
	return in
}
