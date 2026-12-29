package render

import (
	"context"
	"errors"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"
)

// publicStandIn is a loader for which *.charts.test resolves to a public
// address whose connections end at a stand-in server.
func publicStandIn(names map[string]string, privateHosts ...string) *Loader {
	lookup := func(ctx context.Context, host string) ([]net.IPAddr, error) {
		if ip, ok := names[host]; ok {
			return []net.IPAddr{{IP: net.ParseIP(ip)}}, nil
		}
		return net.DefaultResolver.LookupIPAddr(ctx, host)
	}
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		_, port, _ := net.SplitHostPort(addr)
		return (&net.Dialer{}).DialContext(ctx, network, net.JoinHostPort("127.0.0.1", port))
	}
	return &Loader{PrivateHosts: privateHosts, guarded: newGuardedTransport(privateHosts, lookup, dial)}
}

func TestPublicSourcesWork(t *testing.T) {
	chart := demoArchive(t)
	names := map[string]string{
		"registry.charts.test": "203.0.113.10",
		"blobs.charts.test":    "203.0.113.11",
		"auth.charts.test":     "2001:db8::12",
	}
	blobs := newStandIn(t, true, ociRegistry{chart: chart})
	tokens := newStandIn(t, true, http.HandlerFunc(tokenHandler))
	reg := newStandIn(t, true, ociRegistry{chart: chart,
		blobsAt: "https://" + blobs.at("blobs.charts.test"),
		tokenAt: "https://" + tokens.at("auth.charts.test") + "/token"})
	files := newStandIn(t, true, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write(chart) }))

	l := publicStandIn(names)
	if err := load(t, l, ChartSpec{URL: "oci://" + reg.at("registry.charts.test") + "/demo/chart:0.1.0"}); err != nil {
		t.Errorf("oci: Load = %v, want the chart", err)
	}
	if blobs.requests.Load() == 0 || tokens.requests.Load() == 0 {
		t.Errorf("blob requests %d, token requests %d, want both used", blobs.requests.Load(), tokens.requests.Load())
	}
	if err := load(t, l, ChartSpec{URL: "https://" + files.at("registry.charts.test") + "/demo-0.1.0.tgz"}); err != nil {
		t.Errorf("https: Load = %v, want the chart", err)
	}
}

// A public registry must not lead the pull to a private address.
func TestPublicRegistryLeadingToPrivateAddressRefused(t *testing.T) {
	chart := demoArchive(t)
	names := map[string]string{"registry.charts.test": "203.0.113.10", "inside.charts.test": "10.0.0.5"}
	inside := newStandIn(t, true, ociRegistry{chart: chart})
	for _, target := range []string{inside.at("inside.charts.test"), inside.at("localhost")} {
		for kind, o := range map[string]ociRegistry{
			"redirect": {chart: chart, blobsAt: "https://" + target},
			"token":    {chart: chart, tokenAt: "https://" + target + "/token"},
		} {
			reg := newStandIn(t, true, o)
			t.Run(kind+" "+target, func(t *testing.T) {
				wantRefused(t, load(t, publicStandIn(names), ChartSpec{URL: "oci://" + reg.at("registry.charts.test") + "/demo/chart:0.1.0"}))
			})
		}
	}
	if n := inside.requests.Load(); n != 0 {
		t.Errorf("the private address received %d requests, want 0", n)
	}
}

func TestListedNameWithLinkLocalAddressRefused(t *testing.T) {
	names := map[string]string{"registry.charts.test": "169.254.169.254"}
	reg := newStandIn(t, true, ociRegistry{chart: demoArchive(t)})
	l := publicStandIn(names, "registry.charts.test")
	if err := load(t, l, ChartSpec{URL: "oci://" + reg.at("registry.charts.test") + "/demo/chart:0.1.0"}); err == nil {
		t.Error("Load = nil, want a refusal")
	}
	if n := reg.requests.Load(); n != 0 {
		t.Errorf("the registry received %d requests, want 0", n)
	}
}

func TestOneBlockedAddressRefusesTheName(t *testing.T) {
	lookup := func(context.Context, string) ([]net.IPAddr, error) {
		return []net.IPAddr{{IP: net.ParseIP("203.0.113.10")}, {IP: net.ParseIP("10.0.0.5")}}, nil
	}
	dial := func(_ context.Context, _, addr string) (net.Conn, error) {
		t.Errorf("connected to %s", addr)
		return nil, net.ErrClosed
	}
	_, err := guardedDialContext(nil, lookup, dial)(context.Background(), "tcp", "registry.charts.test:443")
	wantRefused(t, err)
}

func TestParsePrivateHosts(t *testing.T) {
	got, err := ParsePrivateHosts(" Registry.Internal:5000, charts.internal ,,10.0.0.5,10.0.0.5:5000,FD00::1,[fd00::1]:5000")
	want := []string{"registry.internal:5000", "charts.internal", "10.0.0.5", "10.0.0.5:5000", "fd00::1", "[fd00::1]:5000"}
	if err != nil || !slices.Equal(got, want) {
		t.Errorf("ParsePrivateHosts = %q, %v, want %q", got, err, want)
	}
	if got, err := ParsePrivateHosts(""); err != nil || len(got) != 0 {
		t.Errorf("ParsePrivateHosts(\"\") = %q, %v, want none", got, err)
	}
	for _, bad := range []string{
		"*", "*.internal", "https://registry.internal", "registry.internal/charts", "10.0.0.0/8",
		"registry.internal:", "registry.internal:0", "registry.internal:70000", "registry internal", ":5000", "[fd00::1]",
	} {
		if got, err := ParsePrivateHosts(bad); err == nil {
			t.Errorf("ParsePrivateHosts(%q) = %q, want an error", bad, got)
		}
	}
}

func TestListedHostMatchIsExact(t *testing.T) {
	hosts := []string{"registry.internal:5000", "charts.internal"}
	for _, tc := range []struct {
		host, port string
		want       bool
	}{
		{"registry.internal", "5000", true},
		{"REGISTRY.internal", "5000", true},
		{"registry.internal", "443", false},
		{"charts.internal", "443", true},
		{"charts.internal", "8443", true},
		{"a.charts.internal", "443", false},
		{"charts.internal.example.com", "443", false},
	} {
		if got := isListed(hosts, tc.host, tc.port); got != tc.want {
			t.Errorf("isListed(%s, %s) = %t, want %t", tc.host, tc.port, got, tc.want)
		}
	}
}

// The caller sees the same text for a refused address and for a name that does
// not exist, and never an address it did not send.
func TestErrorsNameNoAddress(t *testing.T) {
	lookup := func(_ context.Context, host string) ([]net.IPAddr, error) {
		switch host {
		case "inside.charts.test":
			return []net.IPAddr{{IP: net.ParseIP("10.0.0.5")}}, nil
		case "public.charts.test":
			return []net.IPAddr{{IP: net.ParseIP("203.0.113.10")}}, nil
		}
		return nil, &net.DNSError{Err: "no such host", Name: host, Server: "10.96.0.10:53", IsNotFound: true}
	}
	dial := func(context.Context, string, string) (net.Conn, error) {
		return nil, &net.OpError{Op: "dial", Net: "tcp",
			Source: &net.TCPAddr{IP: net.ParseIP("10.0.0.7"), Port: 41000},
			Addr:   &net.TCPAddr{IP: net.ParseIP("10.0.0.5"), Port: 443}, Err: errors.New("connection refused")}
	}
	message := func(privateHosts []string, host string) string {
		t.Helper()
		l := &Loader{PrivateHosts: privateHosts, guarded: newGuardedTransport(privateHosts, lookup, dial)}
		err := load(t, l, ChartSpec{URL: "https://" + host + "/demo-0.1.0.tgz"})
		if err == nil {
			t.Fatalf("Load(%s) = nil, want an error", host)
		}
		if strings.Contains(err.Error(), "10.") || strings.Contains(err.Error(), "203.") {
			t.Errorf("Load(%s) = %q, want no address in the text", host, err)
		}
		return strings.ReplaceAll(err.Error(), host, "HOST")
	}
	if refused, missing := message(nil, "inside.charts.test"), message(nil, "missing.charts.test"); refused != missing {
		t.Errorf("refused: %q, missing: %q, want the same text", refused, missing)
	}
	for _, host := range []string{"inside.charts.test", "public.charts.test"} {
		if m := message([]string{"inside.charts.test"}, host); !strings.Contains(m, "does not accept the connection") {
			t.Errorf("%s: %q, want the connection error", host, m)
		}
	}
}

func TestBrokenConnectionNamesNoAddress(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		conn, err := ln.Accept()
		if err != nil {
			return
		}
		_ = conn.(*net.TCPConn).SetLinger(0) // close with a reset
		_, _ = conn.Read(make([]byte, 1))
		conn.Close()
	}()
	dial := guardedDialContext([]string{"localhost"}, net.DefaultResolver.LookupIPAddr, (&net.Dialer{}).DialContext)
	_, port, _ := net.SplitHostPort(ln.Addr().String())
	conn, err := dial(context.Background(), "tcp", net.JoinHostPort("localhost", port))
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	_ = conn.SetDeadline(time.Now().Add(5 * time.Second))
	_, _ = conn.Write([]byte("xx"))
	_, err = conn.Read(make([]byte, 1))
	if err == nil || strings.Contains(err.Error(), "127.0.0.1") {
		t.Errorf("Read = %v, want an error without an address", err)
	}
}

// Plain http needs a listed host, however the pull or download gets there.
func TestPlainHTTPOnlyForListedHosts(t *testing.T) {
	chart := demoArchive(t)
	names := map[string]string{"registry.charts.test": "203.0.113.10", "plain.charts.test": "203.0.113.11"}
	plain := newStandIn(t, false, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/v2/") {
			ociRegistry{chart: chart}.ServeHTTP(w, r)
			return
		}
		_, _ = w.Write(chart)
	}))
	plainAt := plain.at("plain.charts.test")
	blobs := newStandIn(t, true, ociRegistry{chart: chart, blobsAt: "http://" + plainAt})
	files := newStandIn(t, true, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/index.yaml", "/moved/index.yaml":
			target := "http://" + plainAt + "/demo-0.1.0.tgz"
			if r.URL.Path == "/moved/index.yaml" {
				target = "demo-0.1.0.tgz"
			}
			_, _ = w.Write([]byte("apiVersion: v1\nentries:\n  demo:\n  - {name: demo, version: 0.1.0, apiVersion: v2, urls: [\"" + target + "\"]}\n"))
		default:
			http.Redirect(w, r, "http://"+plainAt+"/demo-0.1.0.tgz", http.StatusFound)
		}
	}))
	base := "https://" + files.at("registry.charts.test")
	for name, spec := range map[string]ChartSpec{
		"oci registry without tls":         {URL: "oci://" + plainAt + "/demo/chart:0.1.0"},
		"oci blob redirect":                {URL: "oci://" + blobs.at("registry.charts.test") + "/demo/chart:0.1.0"},
		"https archive redirect":           {URL: base + "/demo-0.1.0.tgz"},
		"repository names an http archive": {URL: base, Repo: "demo"},
		"repository archive redirects":     {URL: base + "/moved", Repo: "demo"},
	} {
		t.Run(name, func(t *testing.T) {
			before := plain.requests.Load()
			err := load(t, publicStandIn(names), spec)
			if err == nil || !strings.Contains(err.Error(), "over plain http, which is only allowed for a listed") {
				t.Errorf("not listed: Load = %v, want a refusal", err)
			}
			if n := plain.requests.Load() - before; n != 0 {
				t.Errorf("not listed: %d requests over plain http, want 0", n)
			}
			if err := load(t, publicStandIn(names, plainAt), spec); err != nil {
				t.Errorf("listed: Load = %v, want the chart", err)
			}
		})
	}
}
