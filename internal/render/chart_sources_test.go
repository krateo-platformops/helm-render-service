//go:debug x509usefallbackroots=1

package render

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// These tests load charts in production mode (AllowHTTP=false) from stand-in
// servers on the loopback interface. "localhost" is the name that resolves to a
// private address; nothing here needs the internet.

const refusal = "is not allowed: it has no public address"

// standInCert is trusted by every client of this test binary (TestMain).
var standInCert tls.Certificate

func TestMain(m *testing.M) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		panic(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "stand-in"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(24 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames:              []string{"localhost", "*.charts.test"},
		IPAddresses:           []net.IP{net.IPv4(127, 0, 0, 1)},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, key.Public(), key)
	if err != nil {
		panic(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		panic(err)
	}
	standInCert = tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key, Leaf: leaf}
	roots := x509.NewCertPool()
	roots.AddCert(leaf)
	x509.SetFallbackRoots(roots)
	os.Exit(m.Run())
}

// standIn is a server that counts its requests.
type standIn struct {
	*httptest.Server
	requests atomic.Int64
}

func newStandIn(t *testing.T, useTLS bool, h http.Handler) *standIn {
	t.Helper()
	s := &standIn{}
	s.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		s.requests.Add(1)
		h.ServeHTTP(w, r)
	}))
	if useTLS {
		s.TLS = &tls.Config{Certificates: []tls.Certificate{standInCert}}
		s.StartTLS()
	} else {
		s.Start()
	}
	t.Cleanup(s.Close)
	return s
}

// at returns host:port of the stand-in under another host name.
func (s *standIn) at(host string) string {
	_, port, _ := net.SplitHostPort(s.Listener.Addr().String())
	return net.JoinHostPort(host, port)
}

func sha(b []byte) string {
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

func demoArchive(t *testing.T) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	content := []byte("apiVersion: v2\nname: demo\nversion: 0.1.0\n")
	if err := tw.WriteHeader(&tar.Header{Name: "demo/Chart.yaml", Mode: 0o644, Size: int64(len(content))}); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

// ociRegistry serves one chart as demo/chart:0.1.0.
type ociRegistry struct {
	chart []byte
	// blobsAt, when set, redirects every blob to this base URL.
	blobsAt string
	// tokenAt, when set, requires a token and names this URL as its source.
	tokenAt string
	// serveChart overrides the answer for the chart blob.
	serveChart http.HandlerFunc
}

func (o ociRegistry) manifest() []byte {
	config := []byte(`{"name":"demo","version":"0.1.0"}`)
	m, _ := json.Marshal(map[string]interface{}{
		"schemaVersion": 2,
		"mediaType":     "application/vnd.oci.image.manifest.v1+json",
		"config": map[string]interface{}{
			"mediaType": "application/vnd.cncf.helm.config.v1+json", "digest": sha(config), "size": len(config)},
		"layers": []interface{}{map[string]interface{}{
			"mediaType": "application/vnd.cncf.helm.chart.content.v1.tar+gzip", "digest": sha(o.chart), "size": len(o.chart)}},
	})
	return m
}

func (o ociRegistry) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if o.tokenAt != "" && r.Header.Get("Authorization") != "Bearer stand-in" {
		w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer realm=%q,service="stand-in"`, o.tokenAt))
		w.WriteHeader(http.StatusUnauthorized)
		return
	}
	manifest, config := o.manifest(), []byte(`{"name":"demo","version":"0.1.0"}`)
	serve := func(mediaType string, body []byte) {
		w.Header().Set("Content-Type", mediaType)
		w.Header().Set("Docker-Content-Digest", sha(body))
		w.Header().Set("Content-Length", fmt.Sprint(len(body)))
		if r.Method != http.MethodHead {
			_, _ = w.Write(body)
		}
	}
	blobs := "/v2/demo/chart/blobs/"
	switch p := r.URL.Path; {
	case p == "/v2/demo/chart/manifests/0.1.0" || p == "/v2/demo/chart/manifests/"+sha(manifest):
		serve("application/vnd.oci.image.manifest.v1+json", manifest)
	case strings.HasPrefix(p, blobs) && o.blobsAt != "":
		http.Redirect(w, r, o.blobsAt+p, http.StatusTemporaryRedirect)
	case p == blobs+sha(config):
		serve("application/octet-stream", config)
	case p == blobs+sha(o.chart) && o.serveChart != nil:
		o.serveChart(w, r)
	case p == blobs+sha(o.chart):
		serve("application/octet-stream", o.chart)
	default:
		http.NotFound(w, r)
	}
}

func tokenHandler(w http.ResponseWriter, _ *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprint(w, `{"token":"stand-in"}`)
}

func load(t *testing.T, l *Loader, spec ChartSpec) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ch, _, err := l.Load(ctx, spec)
	if err == nil && ch.Name() != "demo" {
		t.Fatalf("loaded chart %q, want demo", ch.Name())
	}
	return err
}

func wantRefused(t *testing.T, err error) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), refusal) {
		t.Errorf("Load = %v, want an error containing %q", err, refusal)
	}
}

func TestOCILiteralPrivateAddressRefusedUpFront(t *testing.T) {
	reg := newStandIn(t, true, ociRegistry{chart: demoArchive(t)})
	hostPort := reg.at("127.0.0.1")
	digest := sha(ociRegistry{chart: demoArchive(t)}.manifest())
	for _, u := range []string{
		"oci://" + hostPort + "/demo/chart:0.1.0",
		"oci://" + hostPort + "/demo/chart@" + digest,
		"oci://" + hostPort + "/demo/chart:0.1.0@" + digest,
		"oci://127.0.0.1/demo/chart:0.1.0",
		"oci://10.0.0.5:5000/demo/chart:0.1.0",
		"oci://169.254.169.254/demo/chart:0.1.0",
		"oci://[::1]/demo/chart:0.1.0",
		"oci://[::1]:5000/demo/chart:0.1.0",
		"oci://[fe80::1]:5000/demo/chart@" + digest,
		"oci://[::ffff:127.0.0.1]:5000/demo/chart:0.1.0",
	} {
		err := load(t, &Loader{}, ChartSpec{URL: u})
		if err == nil || !strings.Contains(err.Error(), refusal) {
			t.Errorf("Load(%s) = %v, want an up-front refusal", u, err)
		}
	}
	if n := reg.requests.Load(); n != 0 {
		t.Errorf("the registry received %d requests, want 0", n)
	}
}

func TestOCINameWithPrivateAddressRefused(t *testing.T) {
	for _, useTLS := range []bool{true, false} {
		reg := newStandIn(t, useTLS, ociRegistry{chart: demoArchive(t)})
		wantRefused(t, load(t, &Loader{}, ChartSpec{URL: "oci://" + reg.at("localhost") + "/demo/chart", Version: "0.1.0"}))
		if n := reg.requests.Load(); n != 0 {
			t.Errorf("tls=%t: the registry received %d requests, want 0", useTLS, n)
		}
	}
}

func TestOCIRedirectToPrivateAddressRefused(t *testing.T) {
	for _, host := range []string{"localhost", "127.0.0.1"} {
		chart := demoArchive(t)
		blobs := newStandIn(t, true, ociRegistry{chart: chart})
		reg := newStandIn(t, true, ociRegistry{chart: chart, blobsAt: "https://" + blobs.at(host)})
		l := &Loader{PrivateHosts: []string{reg.at("localhost")}}
		wantRefused(t, load(t, l, ChartSpec{URL: "oci://" + reg.at("localhost") + "/demo/chart:0.1.0"}))
		if reg.requests.Load() == 0 {
			t.Errorf("%s: the listed registry received no request", host)
		}
		if n := blobs.requests.Load(); n != 0 {
			t.Errorf("%s: the redirect target received %d requests, want 0", host, n)
		}
	}
}

func TestOCITokenAddressPrivateRefused(t *testing.T) {
	tokens := newStandIn(t, true, http.HandlerFunc(tokenHandler))
	reg := newStandIn(t, true, ociRegistry{chart: demoArchive(t), tokenAt: "https://" + tokens.at("localhost") + "/token"})
	l := &Loader{PrivateHosts: []string{reg.at("localhost")}}
	wantRefused(t, load(t, l, ChartSpec{URL: "oci://" + reg.at("localhost") + "/demo/chart:0.1.0"}))
	if reg.requests.Load() == 0 {
		t.Error("the listed registry received no request")
	}
	if n := tokens.requests.Load(); n != 0 {
		t.Errorf("the token address received %d requests, want 0", n)
	}
}

func TestListedHostsMayBePrivate(t *testing.T) {
	chart := demoArchive(t)
	blobs := newStandIn(t, true, ociRegistry{chart: chart})
	tokens := newStandIn(t, true, http.HandlerFunc(tokenHandler))
	reg := newStandIn(t, true, ociRegistry{
		chart: chart, blobsAt: "https://" + blobs.at("localhost"), tokenAt: "https://" + tokens.at("localhost") + "/token"})
	plain := newStandIn(t, false, ociRegistry{chart: chart})
	files := newStandIn(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/index.yaml" {
			fmt.Fprint(w, "apiVersion: v1\nentries:\n  demo:\n  - {name: demo, version: 0.1.0, apiVersion: v2, urls: [demo-0.1.0.tgz]}\n")
			return
		}
		_, _ = w.Write(chart)
	}))
	for name, tc := range map[string]struct {
		hosts []string
		spec  ChartSpec
	}{
		"oci, every request on a listed host:port": {
			[]string{reg.at("localhost"), blobs.at("localhost"), tokens.at("localhost")},
			ChartSpec{URL: "oci://" + reg.at("localhost") + "/demo/chart:0.1.0"}},
		"oci, listed without port": {
			[]string{"localhost"}, ChartSpec{URL: "oci://" + reg.at("localhost") + "/demo/chart:0.1.0"}},
		"oci, listed ip": {
			[]string{"127.0.0.1", "localhost"}, ChartSpec{URL: "oci://" + reg.at("127.0.0.1") + "/demo/chart:0.1.0"}},
		"oci, registry without tls": {
			[]string{plain.at("localhost")}, ChartSpec{URL: "oci://" + plain.at("localhost") + "/demo/chart:0.1.0"}},
		"https archive": {
			[]string{files.at("localhost")}, ChartSpec{URL: "https://" + files.at("localhost") + "/demo-0.1.0.tgz"}},
		"https repository, listed ip": {
			[]string{files.at("127.0.0.1")}, ChartSpec{URL: "https://" + files.at("127.0.0.1"), Repo: "demo"}},
	} {
		t.Run(name, func(t *testing.T) {
			if err := load(t, &Loader{PrivateHosts: tc.hosts}, tc.spec); err != nil {
				t.Errorf("Load = %v, want the chart", err)
			}
		})
	}
	t.Run("another port of a listed host:port", func(t *testing.T) {
		wantRefused(t, load(t, &Loader{PrivateHosts: []string{plain.at("localhost")}},
			ChartSpec{URL: "https://" + files.at("localhost") + "/demo-0.1.0.tgz"}))
	})
}

func TestListedLinkLocalAndMetadataStayRefused(t *testing.T) {
	l := &Loader{PrivateHosts: []string{"169.254.169.254", "fe80::1", "168.63.129.16", "100.100.100.200", "192.0.0.192", "fd00:ec2::254"}}
	for _, u := range []string{
		"oci://169.254.169.254/demo/chart:0.1.0",
		"oci://[fe80::1]/demo/chart:0.1.0",
		"https://169.254.169.254/demo-0.1.0.tgz",
		"https://[fe80::1]/demo-0.1.0.tgz",
		"oci://168.63.129.16/demo/chart:0.1.0",
		"oci://100.100.100.200/demo/chart:0.1.0",
		"oci://192.0.0.192/demo/chart:0.1.0",
		"oci://[fd00:ec2::254]/demo/chart:0.1.0",
	} {
		if err := load(t, l, ChartSpec{URL: u}); err == nil || !strings.Contains(err.Error(), "no address that a listed host may have") {
			t.Errorf("Load(%s) = %v, want a refusal", u, err)
		}
	}
}

// AllowHTTP (trusted dev) keeps private addresses reachable for every kind.
func TestAllowHTTPReachesPrivateAddresses(t *testing.T) {
	for _, useTLS := range []bool{true, false} {
		reg := newStandIn(t, useTLS, ociRegistry{chart: demoArchive(t)})
		if err := load(t, &Loader{AllowHTTP: true}, ChartSpec{URL: "oci://" + reg.at("127.0.0.1") + "/demo/chart:0.1.0"}); err != nil {
			t.Errorf("tls=%t: Load = %v, want the chart", useTLS, err)
		}
	}
}

func TestBlockedAddressRanges(t *testing.T) {
	for _, s := range []string{
		"0.0.0.0", "0.1.2.3", "10.1.2.3", "100.64.0.1", "100.127.255.254", "127.0.0.1", "169.254.169.254",
		"172.31.0.1", "192.0.0.1", "192.168.1.1", "198.18.0.1", "198.19.255.254", "224.0.0.1", "239.1.1.1",
		"240.0.0.1", "255.255.255.255",
		"100.100.100.200", "168.63.129.16", "192.0.0.192",
		"::", "::1", "fc00::1", "fd00:ec2::254", "fe80::1", "fec0::1", "ff02::1",
		// IPv4-mapped, IPv4-compatible, IPv4-translated
		"::ffff:10.0.0.1", "::ffff:100.64.0.1", "::ffff:169.254.169.254",
		"::127.0.0.1",
		"::ffff:0:10.0.0.1",
		// NAT64, 6to4
		"64:ff9b::10.0.0.1", "64:ff9b::169.254.169.254", "64:ff9b:1::1",
		"2002:a00:1::1", "2002:7f00:1::",
		"2001::1", // Teredo
	} {
		if !isBlockedIP(net.ParseIP(s)) {
			t.Errorf("isBlockedIP(%s) = false, want true", s)
		}
	}
	if !isBlockedIP(nil) {
		t.Error("isBlockedIP(nil) = false, want true")
	}
	for _, s := range []string{
		"8.8.8.8", "100.63.255.255", "100.128.0.1", "172.32.0.1", "192.0.1.1", "198.17.0.1", "198.20.0.1", "223.255.255.254",
		"2606:4700::1111", "::ffff:8.8.8.8", "64:ff9b::8.8.8.8", "2002:808:808::1",
	} {
		if isBlockedIP(net.ParseIP(s)) {
			t.Errorf("isBlockedIP(%s) = true, want false", s)
		}
	}
}
