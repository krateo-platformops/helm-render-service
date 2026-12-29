package server_test

import (
	"net"
	"net/http"
	"strings"
	"testing"

	"github.com/krateo-platformops/helm-render-service/internal/server"
)

// The answer of /render names the host the caller sent and no address, and it is
// the same for a private name and for one that does not exist.
func TestRenderAnswerNamesNoAddress(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	ln.Close() // a closed port

	answer := func(cfg server.Config, url string) string {
		t.Helper()
		rec := post(t, newHandlerWith(t, cfg), "/render", map[string]interface{}{"chart": map[string]interface{}{"url": url}})
		var resp errorResp
		decodeBody(t, rec, &resp)
		if rec.Code != http.StatusOK || resp.Error == "" {
			t.Fatalf("POST /render %s = %d %s, want 200 with an error", url, rec.Code, rec.Body.String())
		}
		for _, address := range []string{"127.0.0.", "::1", "dial tcp", "lookup"} {
			if strings.Contains(resp.Error, address) {
				t.Errorf("answer for %s contains %q: %s", url, address, resp.Error)
			}
		}
		return resp.Error
	}
	for _, format := range []string{"oci://HOST/demo/chart:0.1.0", "https://HOST/demo-0.1.0.tgz"} {
		at := func(host string) string { return strings.ReplaceAll(format, "HOST", net.JoinHostPort(host, port)) }
		private := answer(server.Config{}, at("localhost"))
		missing := answer(server.Config{}, at("missing.invalid"))
		if got := strings.ReplaceAll(missing, "missing.invalid", "localhost"); got != private {
			t.Errorf("private name: %s\nmissing name: %s\nwant the same text", private, missing)
		}
		answer(server.Config{PrivateChartHosts: []string{"localhost"}}, at("localhost"))
	}
}
