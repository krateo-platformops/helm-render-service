package server_test

import (
	"bytes"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/krateo-platformops/helm-render-service/internal/render"
	"github.com/krateo-platformops/helm-render-service/internal/server"
)

const descriptorPath = "cmp/descriptor.yaml"

// chartWithDescriptor is tinyChart plus a static file outside templates/.
func chartWithDescriptor(extra map[string]string) map[string]string {
	c := tinyChart()
	c[descriptorPath] = "kind: Service\nname: demo\n"
	for k, v := range extra {
		c[k] = v
	}
	return c
}

type filesResp struct {
	Objects []objectResp `json:"objects"`
	Digest  string       `json:"digest"`
	Files   []struct {
		Path    string `json:"path"`
		Content string `json:"content"`
	} `json:"files"`
	MissingFiles []string `json:"missingFiles"`
	Error        string   `json:"error"`
}

func postFiles(t *testing.T, h http.Handler, body map[string]interface{}) (int, filesResp, string) {
	t.Helper()
	rec := post(t, h, "/render", body)
	var resp filesResp
	if rec.Code == http.StatusOK || rec.Code == http.StatusBadRequest || rec.Code == http.StatusUnprocessableEntity {
		decodeBody(t, rec, &resp)
	}
	return rec.Code, resp, rec.Body.String()
}

func TestIncludeFilesReturnsPresentAndReportsMissing(t *testing.T) {
	h := newHandler(t)
	code, resp, raw := postFiles(t, h, map[string]interface{}{
		"rawTemplates": chartWithDescriptor(nil),
		"includeFiles": []string{descriptorPath, "cmp/absent.yaml", descriptorPath},
	})
	if code != http.StatusOK || resp.Error != "" {
		t.Fatalf("status %d body %s", code, raw)
	}
	if len(resp.Files) != 1 || resp.Files[0].Path != descriptorPath || resp.Files[0].Content != "kind: Service\nname: demo\n" {
		t.Errorf("files = %+v, want exactly the descriptor verbatim (duplicates collapsed)", resp.Files)
	}
	if len(resp.MissingFiles) != 1 || resp.MissingFiles[0] != "cmp/absent.yaml" {
		t.Errorf("missingFiles = %v, want [cmp/absent.yaml]", resp.MissingFiles)
	}
	if len(resp.Objects) == 0 {
		t.Errorf("objects were dropped when includeFiles was set")
	}
}

func TestIncludeFilesOnlyMissing(t *testing.T) {
	h := newHandler(t)
	code, resp, raw := postFiles(t, h, map[string]interface{}{
		"rawTemplates": tinyChart(),
		"includeFiles": []string{descriptorPath},
	})
	if code != http.StatusOK || len(resp.Files) != 0 || len(resp.MissingFiles) != 1 {
		t.Fatalf("status %d body %s, want 200 with only missingFiles", code, raw)
	}
}

func TestIncludeFilesRejectsBadPaths(t *testing.T) {
	h := newHandler(t)
	cases := map[string]string{
		"parent":     "../secret",
		"parent-mid": "cmp/../../secret",
		"absolute":   "/etc/passwd",
		"glob-star":  "cmp/*.yaml",
		"glob-q":     "cmp/descriptor.ya?l",
		"glob-class": "cmp/[d]escriptor.yaml",
		"empty":      "",
		"dot-prefix": "./cmp/descriptor.yaml",
		"double-sep": "cmp//descriptor.yaml",
		"trailing":   "cmp/",
		"backslash":  `cmp\descriptor.yaml`,
	}
	for name, p := range cases {
		t.Run(name, func(t *testing.T) {
			code, resp, raw := postFiles(t, h, map[string]interface{}{
				"rawTemplates": chartWithDescriptor(nil),
				"includeFiles": []string{descriptorPath, p},
			})
			if code != http.StatusBadRequest {
				t.Fatalf("status %d body %s, want 400", code, raw)
			}
			if !strings.Contains(resp.Error, "includeFiles") {
				t.Errorf("error %q does not name includeFiles", resp.Error)
			}
		})
	}
}

func TestIncludeFilesSizeCaps(t *testing.T) {
	h := newHandler(t)

	big := strings.Repeat("a", render.MaxIncludedFileBytes+1)
	code, resp, raw := postFiles(t, h, map[string]interface{}{
		"rawTemplates": chartWithDescriptor(map[string]string{"cmp/big.yaml": big}),
		"includeFiles": []string{"cmp/big.yaml"},
	})
	if code != http.StatusUnprocessableEntity || !strings.Contains(resp.Error, "per-file limit") {
		t.Fatalf("oversize file: status %d body %.200s, want 422 per-file", code, raw)
	}

	atCap := strings.Repeat("a", render.MaxIncludedFileBytes)
	code, resp, raw = postFiles(t, h, map[string]interface{}{
		"rawTemplates": chartWithDescriptor(map[string]string{"cmp/cap.yaml": atCap}),
		"includeFiles": []string{"cmp/cap.yaml"},
	})
	if code != http.StatusOK || len(resp.Files) != 1 {
		t.Fatalf("file exactly at the cap: status %d body %.200s, want 200", code, raw)
	}

	// five files at the per-file cap = 1.25 MiB > 1 MiB total; the request body
	// (2 MiB default) still fits.
	extra := map[string]string{}
	var paths []string
	for _, n := range []string{"a", "b", "c", "d", "e"} {
		extra["cmp/"+n+".yaml"] = atCap
		paths = append(paths, "cmp/"+n+".yaml")
	}
	code, resp, raw = postFiles(t, h, map[string]interface{}{
		"rawTemplates": chartWithDescriptor(extra),
		"includeFiles": paths,
	})
	if code != http.StatusUnprocessableEntity || !strings.Contains(resp.Error, "total") {
		t.Fatalf("oversize total: status %d body %.200s, want 422 total", code, raw)
	}
}

func TestOCIDigestReturnedOnOptIn(t *testing.T) {
	tgz := packageChart(t, "demo", append(chartFiles(t, "demo-v1"),
		render.ChartFile{Path: descriptorPath, Content: "kind: Service\n"}))
	fake := &fakeOCIPuller{charts: map[string][]byte{"ghcr.io/acme/demo:0.1.0": tgz}}
	h := newHandlerWith(t, server.Config{OCIPuller: fake})

	code, resp, raw := postFiles(t, h, map[string]interface{}{
		"chart":        map[string]interface{}{"url": "oci://ghcr.io/acme/demo", "version": "0.1.0"},
		"values":       map[string]interface{}{"message": "x"},
		"includeFiles": []string{descriptorPath},
	})
	if code != http.StatusOK || resp.Error != "" {
		t.Fatalf("status %d body %s", code, raw)
	}
	if want := fakeDigest(tgz); resp.Digest != want {
		t.Errorf("digest = %q, want the puller's manifest digest %q", resp.Digest, want)
	}
	if len(resp.Files) != 1 || resp.Files[0].Content != "kind: Service\n" {
		t.Errorf("files = %+v, want the descriptor from the OCI chart", resp.Files)
	}
}

func TestDigestEmptyForNonOCISources(t *testing.T) {
	h := newHandler(t)
	_, resp, raw := postFiles(t, h, map[string]interface{}{
		"rawTemplates": chartWithDescriptor(nil),
		"includeFiles": []string{descriptorPath},
	})
	if resp.Digest != "" || strings.Contains(raw, `"digest"`) {
		t.Errorf("inline source returned a digest: %s", raw)
	}
}

// Without includeFiles the response must be byte-identical to what the service
// returned before this extension. The goldens were captured from unmodified
// origin/main.
func TestNoIncludeFilesResponseByteIdentical(t *testing.T) {
	golden := func(name string) []byte {
		b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", name))
		if err != nil {
			t.Fatal(err)
		}
		return b
	}

	rec := post(t, newHandler(t), "/render", map[string]interface{}{
		"rawTemplates": tinyChart(), "values": map[string]interface{}{"who": "golden"},
	})
	if !bytes.Equal(rec.Body.Bytes(), golden("render-inline.json")) {
		t.Errorf("inline response changed:\n got %s\nwant %s", rec.Body.String(), golden("render-inline.json"))
	}

	// OCI is the case that would grow a digest if it were not opt-in.
	fake := &fakeOCIPuller{charts: map[string][]byte{
		"ghcr.io/acme/demo:0.1.0": packageChart(t, "demo", chartFiles(t, "demo-v1")),
	}}
	rec = post(t, newHandlerWith(t, server.Config{OCIPuller: fake}), "/render", map[string]interface{}{
		"chart":  map[string]interface{}{"url": "oci://ghcr.io/acme/demo", "version": "0.1.0"},
		"values": map[string]interface{}{"message": "g"},
	})
	if !bytes.Equal(rec.Body.Bytes(), golden("render-oci.json")) {
		t.Errorf("oci response changed:\n got %s\nwant %s", rec.Body.String(), golden("render-oci.json"))
	}
}
