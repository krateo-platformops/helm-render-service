package server_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/krateo-platformops/helm-render-service/internal/server"
)

// fakeRepo serves a helm repository with one chart, demo 0.1.0: an index.yaml whose
// entry carries indexDigest (omitted when empty) and the tgz the entry points at.
func fakeRepo(t *testing.T, tgz []byte, indexDigest string) *httptest.Server {
	t.Helper()
	digestLine := ""
	if indexDigest != "" {
		// Quoted, as helm writes a hex digest that could read as a number.
		digestLine = "      digest: \"" + indexDigest + "\"\n"
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /index.yaml", func(w http.ResponseWriter, _ *http.Request) {
		fmt.Fprintf(w, `apiVersion: v1
entries:
  demo:
    - apiVersion: v2
      name: demo
      version: 0.1.0
%s      urls:
        - charts/demo-0.1.0.tgz
`, digestLine)
	})
	mux.HandleFunc("GET /charts/demo-0.1.0.tgz", func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(tgz) })
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func sha256Hex(b []byte) string {
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}

func repoBody(url string) map[string]interface{} {
	return map[string]interface{}{
		"chart":  map[string]interface{}{"url": url, "repo": "demo", "version": "0.1.0"},
		"values": map[string]interface{}{"message": "pin"},
	}
}

type pinResp struct {
	ArchiveDigest string `json:"archiveDigest"`
	IndexDigest   string `json:"indexDigest"`
	Digest        string `json:"digest"`
	Error         string `json:"error"`
}

func renderPins(t *testing.T, url string) (pinResp, string) {
	t.Helper()
	h := newHandlerWith(t, server.Config{AllowHTTP: true})
	rec := post(t, h, "/render", repoBody(url))
	if rec.Code != http.StatusOK {
		t.Fatalf("status %d body %s", rec.Code, rec.Body.String())
	}
	var resp pinResp
	decodeBody(t, rec, &resp)
	return resp, rec.Body.String()
}

func TestRepoRenderReturnsArchiveDigestAndTheIndexDigest(t *testing.T) {
	tgz := packageChart(t, "demo", chartFiles(t, "demo-v1"))
	want := "sha256:" + sha256Hex(tgz)

	// The index's digest is bare hex (helm's own spelling), or carries the prefix: both agree.
	for _, indexDigest := range []string{sha256Hex(tgz), "sha256:" + sha256Hex(tgz), strings.ToUpper(sha256Hex(tgz))} {
		resp, body := renderPins(t, fakeRepo(t, tgz, indexDigest).URL)
		if resp.Error != "" || resp.ArchiveDigest != want || resp.IndexDigest != want {
			t.Errorf("index digest %q: archiveDigest %q, indexDigest %q, error %q; want both %q\n%s", indexDigest, resp.ArchiveDigest, resp.IndexDigest, resp.Error, want, body)
		}
		if resp.Digest != "" {
			t.Errorf("a repository chart has no OCI digest, got %q", resp.Digest)
		}
	}
}

// The pin is of the DOWNLOADED BYTES: the same bytes, the same sha256; other bytes, another one.
func TestRepoArchiveDigestIsOfTheDownloadedBytes(t *testing.T) {
	a := packageChart(t, "demo", chartFiles(t, "demo-v1"))
	b := append(append([]byte{}, a...), 0) // trailing byte: still a readable archive, different bytes
	respA, _ := renderPins(t, fakeRepo(t, a, "").URL)
	respB, _ := renderPins(t, fakeRepo(t, b, "").URL)
	if respA.ArchiveDigest != "sha256:"+sha256Hex(a) || respB.ArchiveDigest != "sha256:"+sha256Hex(b) || respA.ArchiveDigest == respB.ArchiveDigest {
		t.Errorf("archiveDigest a=%q b=%q, want the hash of each download", respA.ArchiveDigest, respB.ArchiveDigest)
	}
}

// An index entry with no digest is not a mismatch: the tgz pin is still returned, indexDigest is omitted.
func TestRepoWithoutAnIndexDigestStillReturnsTheTgzPin(t *testing.T) {
	tgz := packageChart(t, "demo", chartFiles(t, "demo-v1"))
	resp, body := renderPins(t, fakeRepo(t, tgz, "").URL)
	if resp.Error != "" || resp.ArchiveDigest != "sha256:"+sha256Hex(tgz) {
		t.Fatalf("archiveDigest %q, error %q\n%s", resp.ArchiveDigest, resp.Error, body)
	}
	if strings.Contains(body, `"indexDigest"`) {
		t.Errorf("indexDigest present with no digest in the index: %s", body)
	}
}

// The index names one digest and the download hashes to another: refuse, naming both, with no render.
func TestRepoRefusesWhenTheIndexDigestAndTheDownloadDiffer(t *testing.T) {
	tgz := packageChart(t, "demo", chartFiles(t, "demo-v1"))
	other := strings.Repeat("0", 64)
	resp, body := renderPins(t, fakeRepo(t, tgz, other).URL)
	if resp.Error == "" {
		t.Fatalf("a mismatching index digest was accepted: %s", body)
	}
	for _, part := range []string{"sha256:" + sha256Hex(tgz), "sha256:" + other, "do not match"} {
		if !strings.Contains(resp.Error, part) {
			t.Errorf("error %q does not say %q", resp.Error, part)
		}
	}
	if resp.ArchiveDigest != "" || strings.Contains(body, `"objects"`) {
		t.Errorf("a refused chart still returned a pin or objects: %s", body)
	}
}

// http:// is never accepted in production (no AllowHTTP): not for a repository either.
func TestRepoOverPlainHTTPIsRefusedByDefault(t *testing.T) {
	tgz := packageChart(t, "demo", chartFiles(t, "demo-v1"))
	srv := fakeRepo(t, tgz, "")
	rec := post(t, newHandler(t), "/render", repoBody(srv.URL)) // http://127.0.0.1:port, production policy
	if rec.Code != http.StatusBadRequest || !strings.Contains(rec.Body.String(), "http://") {
		t.Errorf("status %d body %s, want 400 naming http://", rec.Code, rec.Body.String())
	}
}

// Only a repository chart carries the pins; an inline chart and a bare .tgz url do not.
func TestOtherSourcesCarryNoTgzPin(t *testing.T) {
	tgz := packageChart(t, "demo", chartFiles(t, "demo-v1"))
	srv := fakeRepo(t, tgz, "")
	h := newHandlerWith(t, server.Config{AllowHTTP: true})
	rec := post(t, h, "/render", map[string]interface{}{"chart": map[string]interface{}{"url": srv.URL + "/charts/demo-0.1.0.tgz"}})
	if strings.Contains(rec.Body.String(), "archiveDigest") || strings.Contains(rec.Body.String(), "indexDigest") {
		t.Errorf("a bare .tgz url returned a repository pin: %.200s", rec.Body.String())
	}
}
