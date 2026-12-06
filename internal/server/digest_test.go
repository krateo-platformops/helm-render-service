package server_test

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/krateo-platformops/helm-render-service/internal/server"
)

func readGolden(t *testing.T, name string) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "testdata", "golden", name))
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func ociRenderBody() map[string]interface{} {
	return map[string]interface{}{
		"chart":  map[string]interface{}{"url": "oci://ghcr.io/acme/demo", "version": "0.1.0"},
		"values": map[string]interface{}{"message": "g"},
	}
}

func TestOCIRenderReturnsManifestDigest(t *testing.T) {
	tgz := packageChart(t, "demo", chartFiles(t, "demo-v1"))
	fake := &fakeOCIPuller{charts: map[string][]byte{"ghcr.io/acme/demo:0.1.0": tgz}}
	h := newHandlerWith(t, server.Config{OCIPuller: fake})

	rec := post(t, h, "/render", ociRenderBody())
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	var resp struct {
		Digest string `json:"digest"`
		Error  string `json:"error"`
	}
	decodeBody(t, rec, &resp)
	if want := fakeDigest(tgz); resp.Digest != want || resp.Error != "" {
		t.Errorf("digest = %q (error %q), want the puller's manifest digest %q", resp.Digest, resp.Error, want)
	}
}

// Non-OCI sources have no digest: their identity is the chart version.
func TestDigestOmittedForNonOCISources(t *testing.T) {
	rec := post(t, newHandler(t), "/render", map[string]interface{}{"rawTemplates": tinyChart()})
	if strings.Contains(rec.Body.String(), `"digest"`) {
		t.Errorf("inline source returned a digest: %s", rec.Body.String())
	}

	tgz := packageChart(t, "demo", chartFiles(t, "demo-v1"))
	mux := http.NewServeMux()
	mux.HandleFunc("GET /demo.tgz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(tgz) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	h := newHandlerWith(t, server.Config{AllowHTTP: true})
	rec = post(t, h, "/render", map[string]interface{}{"chart": map[string]interface{}{"url": srv.URL + "/demo.tgz"}})
	if rec.Code != http.StatusOK || strings.Contains(rec.Body.String(), `"digest"`) {
		t.Errorf("tgz source: status %d body %.200s, want 200 without digest", rec.Code, rec.Body.String())
	}
}

// digest, values and annotations are the only additions to a /render body: the
// goldens are what unmodified origin/main returned plus the "values" and
// "annotations" members appended after the existing ones.
func TestRenderResponseOtherwiseByteIdentical(t *testing.T) {
	rec := post(t, newHandler(t), "/render", map[string]interface{}{
		"rawTemplates": tinyChart(), "values": map[string]interface{}{"who": "golden"},
	})
	if want := readGolden(t, "render-inline.json"); !bytes.Equal(rec.Body.Bytes(), want) {
		t.Errorf("inline response changed:\n got %s\nwant %s", rec.Body.String(), want)
	}

	fake := &fakeOCIPuller{charts: map[string][]byte{
		"ghcr.io/acme/demo:0.1.0": packageChart(t, "demo", chartFiles(t, "demo-v1")),
	}}
	rec = post(t, newHandlerWith(t, server.Config{OCIPuller: fake}), "/render", ociRenderBody())
	stripped := regexp.MustCompile(`,"digest":"sha256:[0-9a-f]{64}"`).ReplaceAll(rec.Body.Bytes(), nil)
	if want := readGolden(t, "render-oci.json"); !bytes.Equal(stripped, want) {
		t.Errorf("oci response changed beyond digest/values/annotations:\n got %s\nwant %s", stripped, want)
	}
}
