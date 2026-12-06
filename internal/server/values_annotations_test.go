package server_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
)

type valuesAnnotationsResp struct {
	Values      map[string]interface{} `json:"values"`
	Annotations map[string]string      `json:"annotations"`
	Error       string                 `json:"error"`
}

func renderValuesAnnotations(t *testing.T, body map[string]interface{}) (valuesAnnotationsResp, map[string]json.RawMessage) {
	t.Helper()
	rec := post(t, newHandler(t), "/render", body)
	if rec.Code != http.StatusOK {
		t.Fatalf("POST /render = %d, body %s", rec.Code, rec.Body.String())
	}
	var resp valuesAnnotationsResp
	decodeBody(t, rec, &resp)
	if resp.Error != "" {
		t.Fatalf("render error: %s", resp.Error)
	}
	var raw map[string]json.RawMessage
	decodeBody(t, rec, &raw)
	return resp, raw
}

func chartWithValuesAndAnnotations() map[string]string {
	c := tinyChart()
	c["Chart.yaml"] = "apiVersion: v2\nname: tiny\nversion: 0.1.0\nannotations:\n" +
		"  krateo.io/metering: \"[{\\\"name\\\":\\\"x\\\"}]\"\n  other: v\n"
	c["values.yaml"] = "who: world\nblueprintContract:\n  usage:\n    metrics:\n      - name: seats\n"
	return c
}

func TestRenderReturnsChartValuesAndAnnotations(t *testing.T) {
	resp, _ := renderValuesAnnotations(t, map[string]interface{}{"rawTemplates": chartWithValuesAndAnnotations()})
	want := map[string]interface{}{
		"who": "world",
		"blueprintContract": map[string]interface{}{
			"usage": map[string]interface{}{"metrics": []interface{}{map[string]interface{}{"name": "seats"}}},
		},
	}
	if !reflect.DeepEqual(resp.Values, want) {
		t.Errorf("values = %#v, want %#v", resp.Values, want)
	}
	wantAnn := map[string]string{"krateo.io/metering": `[{"name":"x"}]`, "other": "v"}
	if !reflect.DeepEqual(resp.Annotations, wantAnn) {
		t.Errorf("annotations = %#v, want %#v", resp.Annotations, wantAnn)
	}
}

// A chart with no values.yaml and no annotations still carries both fields, as
// empty objects, never null or absent.
func TestRenderValuesAndAnnotationsAreEmptyObjectsWhenAbsent(t *testing.T) {
	c := tinyChart()
	delete(c, "values.yaml")
	c["templates/cm.yaml"] = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n"
	_, raw := renderValuesAnnotations(t, map[string]interface{}{"rawTemplates": c})
	for _, k := range []string{"values", "annotations"} {
		if string(raw[k]) != "{}" {
			t.Errorf("%s = %s, want {}", k, raw[k])
		}
	}
}

// The response's values are the chart's DEFAULTS even when the request overrides them.
func TestRenderValuesAreDefaultsNotMergedWithRequestValues(t *testing.T) {
	resp, _ := renderValuesAnnotations(t, map[string]interface{}{
		"rawTemplates": chartWithValuesAndAnnotations(),
		"values":       map[string]interface{}{"who": "override", "extra": "x"},
	})
	if resp.Values["who"] != "world" {
		t.Errorf("values.who = %v, want the chart default \"world\", not the request override", resp.Values["who"])
	}
	if _, ok := resp.Values["extra"]; ok {
		t.Errorf("values carries request-only key extra: %#v", resp.Values)
	}
}
