package render

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"path"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"helm.sh/helm/v3/pkg/chart"
	"helm.sh/helm/v3/pkg/chart/loader"
	"helm.sh/helm/v3/pkg/registry"
	"helm.sh/helm/v3/pkg/repo"
	"sigs.k8s.io/yaml"
)

const (
	defaultMaxChartBytes = 20 << 20 // 20 MiB
	// ociMetadataBytes is what one OCI pull may download besides the chart
	// archive: manifest, chart config and token answers.
	ociMetadataBytes = 4 << 20 // 4 MiB
)

// OCIPuller fetches a packaged chart archive from an OCI registry. ref is a
// helm OCI reference without the oci:// prefix ("host/path:tag"). It returns
// the archive bytes and the OCI manifest digest ("sha256:...") the reference
// resolved to. It exists as an interface so the network path can be faked in
// tests.
type OCIPuller interface {
	Pull(ctx context.Context, ref string) (data []byte, digest string, err error)
}

// registryPuller is the production OCIPuller (anonymous pulls, helm SDK
// registry client). The helm client does not take a context, so the pull runs
// in a goroutine, and boundedTransport ends its requests when ctx expires.
type registryPuller struct {
	// transport makes the connections of every request of a pull: manifest,
	// blobs, redirects and the registry's token address. nil is the helm SDK's
	// default transport (trusted dev mode).
	transport http.RoundTripper
	// maxBytes caps the chart archive.
	maxBytes int64
}

// httpClient is the one HTTP client of a pull. Its transport chain is the helm
// SDK's own (retries, and plain http for a registry that answers https with
// http) on top of p.transport, bounded by ctx and p.maxBytes as a whole.
func (p registryPuller) httpClient(ctx context.Context) *http.Client {
	retrying := registry.NewTransport(false)
	if p.transport != nil {
		retrying.Base = p.transport
	}
	bounded := &boundedTransport{base: plainHTTPFallback{base: retrying}, ctx: ctx, maxBytes: p.maxBytes}
	bounded.remaining.Store(p.maxBytes + ociMetadataBytes)
	return &http.Client{Transport: bounded}
}

// boundedTransport bounds all requests of one pull together: they end with ctx,
// and reading fails once the response bodies exceed the remaining bytes, before
// more of them is held in memory.
type boundedTransport struct {
	base      http.RoundTripper
	ctx       context.Context
	maxBytes  int64
	remaining atomic.Int64
}

func (t *boundedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	ctx, cancel := context.WithCancel(req.Context())
	stop := context.AfterFunc(t.ctx, cancel)
	end := func() { stop(); cancel() }
	resp, err := t.base.RoundTrip(req.WithContext(ctx))
	if err != nil {
		end()
		return nil, err
	}
	resp.Body = &boundedBody{ReadCloser: resp.Body, transport: t, end: end}
	return resp, nil
}

type boundedBody struct {
	io.ReadCloser
	transport *boundedTransport
	end       func()
}

func (b *boundedBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if b.transport.remaining.Add(-int64(n)) < 0 {
		return 0, fmt.Errorf("download exceeds the %d byte limit", b.transport.maxBytes)
	}
	return n, err
}

func (b *boundedBody) Close() error {
	defer b.end()
	return b.ReadCloser.Close()
}

// plainHTTPFallback repeats a request over plain http when the server answered
// the TLS handshake in plain http. The helm SDK does this only inside its
// default client, which a caller-supplied client replaces. Whether the host may
// use plain http is decided by the transport underneath (guardedTransport).
type plainHTTPFallback struct{ base http.RoundTripper }

func (f plainHTTPFallback) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := f.base.RoundTrip(req)
	var notTLS tls.RecordHeaderError
	if req.URL.Scheme == "https" && errors.As(err, &notTLS) && string(notTLS.RecordHeader[:]) == "HTTP/" {
		plain := req.Clone(req.Context())
		plain.URL.Scheme = "http"
		return f.base.RoundTrip(plain)
	}
	return resp, err
}

func (p registryPuller) Pull(ctx context.Context, ref string) ([]byte, string, error) {
	type outcome struct {
		data   []byte
		digest string
		err    error
	}
	done := make(chan outcome, 1)
	go func() {
		client, err := registry.NewClient(registry.ClientOptHTTPClient(p.httpClient(ctx)))
		if err != nil {
			done <- outcome{err: fmt.Errorf("create registry client: %w", err)}
			return
		}
		res, err := client.Pull(ref, registry.PullOptWithChart(true))
		if err != nil {
			done <- outcome{err: err}
			return
		}
		// Manifest.Digest is the digest of the OCI manifest the reference
		// resolved to: the chart's identity in the registry (Chart.Digest, by
		// contrast, is the digest of the chart layer blob).
		done <- outcome{data: res.Chart.Data, digest: res.Manifest.Digest}
	}()
	select {
	case <-ctx.Done():
		return nil, "", ctx.Err()
	case o := <-done:
		if o.err != nil && ctx.Err() != nil {
			return nil, "", ctx.Err()
		}
		return o.data, o.digest, o.err
	}
}

// Loader resolves a ChartSpec into a loaded *chart.Chart without ever
// touching a Kubernetes cluster. Remote fetches are bounded by MaxChartBytes
// and by the deadline of the context passed to Load.
type Loader struct {
	// HTTPClient used for tgz and repo-index downloads. Defaults to a plain
	// http.Client (timeouts come from the request context).
	HTTPClient *http.Client
	// OCI overrides the OCI pull path (tests). Defaults to the helm SDK
	// registry client with anonymous pulls.
	OCI OCIPuller
	// MaxChartBytes caps downloaded chart archives and repo indexes.
	// Defaults to 20 MiB.
	MaxChartBytes int64
	// AllowHTTP permits plain http:// chart URLs (tests / trusted dev
	// environments only). file:// and local paths are always rejected. It also
	// opts OUT of the address rules (private/loopback/link-local targets become
	// reachable) — same "trusted" boundary — so it must stay false in production.
	AllowHTTP bool
	// PrivateHosts lists the hosts that may have a private address, for every
	// kind of chart source, as returned by ParsePrivateHosts. A match is exact:
	// "host" for every port, "host:port" for that port. A listed host may also
	// use plain http behind an oci:// or https:// source. Link-local and cloud
	// metadata addresses stay refused for a listed host.
	PrivateHosts []string

	guardedOnce sync.Once
	guarded     *guardedTransport
}

// Provenance is what a load can prove about the bytes it loaded, for a caller
// that pins a chart by content rather than by name and version.
type Provenance struct {
	// Digest is the OCI manifest digest ("sha256:...") of an oci:// chart; ""
	// for every other source.
	Digest string
	// ArchiveDigest is the sha256 ("sha256:<hex>") of the .tgz bytes downloaded
	// from a helm repository; "" for every other source.
	ArchiveDigest string
	// IndexDigest is the repository index.yaml entry's own `digest`
	// ("sha256:<hex>"), when the entry carries one. A load that has both
	// refuses unless they agree.
	IndexDigest string
}

// Load resolves and loads the chart designated by spec. The returned digest
// is the OCI manifest digest of the pulled chart; it is "" for every non-OCI
// source (inline files, .tgz URL, helm repository), whose identity is the
// chart version. LoadWithProvenance also returns a helm repository's .tgz
// sha256.
func (l *Loader) Load(ctx context.Context, spec ChartSpec) (*chart.Chart, string, error) {
	ch, prov, err := l.LoadWithProvenance(ctx, spec)
	if err != nil {
		return nil, "", err
	}
	return ch, prov.Digest, nil
}

// LoadWithProvenance is Load, plus the content pins of the source: the OCI
// manifest digest, or for a helm repository the sha256 of the downloaded .tgz
// and the index entry's digest.
func (l *Loader) LoadWithProvenance(ctx context.Context, spec ChartSpec) (*chart.Chart, Provenance, error) {
	if err := spec.Validate(l.AllowHTTP); err != nil {
		return nil, Provenance{}, err
	}
	var (
		ch   *chart.Chart
		prov Provenance
		err  error
	)
	switch {
	case len(spec.Files) > 0:
		ch, err = loadInline(spec.Files)
	case strings.HasPrefix(spec.URL, "oci://"):
		ch, prov.Digest, err = l.loadOCI(ctx, spec)
	case spec.Repo != "":
		ch, prov, err = l.loadFromRepo(ctx, spec)
	default:
		ch, err = l.loadTgzURL(ctx, spec.URL)
	}
	if err != nil {
		return nil, Provenance{}, err
	}
	return ch, prov, nil
}

// loadInline builds a chart from an inline file tree.
func loadInline(files []ChartFile) (*chart.Chart, error) {
	names := make([]string, len(files))
	for i, f := range files {
		names[i] = path.Clean(strings.TrimPrefix(f.Path, "/"))
	}

	// If Chart.yaml is not at the root but every file shares a single
	// top-level directory (a tgz-extracted tree), strip that directory.
	rootChart := false
	for _, n := range names {
		if n == "Chart.yaml" {
			rootChart = true
			break
		}
	}
	if !rootChart {
		top, uniform := "", true
		for _, n := range names {
			i := strings.Index(n, "/")
			if i < 0 {
				uniform = false
				break
			}
			switch {
			case top == "":
				top = n[:i+1]
			case n[:i+1] != top:
				uniform = false
			}
			if !uniform {
				break
			}
		}
		if uniform && top != "" {
			for i := range names {
				names[i] = strings.TrimPrefix(names[i], top)
			}
		}
	}

	buffered := make([]*loader.BufferedFile, len(files))
	for i, f := range files {
		buffered[i] = &loader.BufferedFile{Name: names[i], Data: []byte(f.Content)}
	}
	ch, err := loader.LoadFiles(buffered)
	if err != nil {
		return nil, fmt.Errorf("load inline chart: %w", err)
	}
	return ch, nil
}

// loadOCI pulls a chart from an OCI registry (anonymous in v0).
func (l *Loader) loadOCI(ctx context.Context, spec ChartSpec) (*chart.Chart, string, error) {
	if !l.AllowHTTP {
		if err := validateFetchURL(spec.URL, l.PrivateHosts); err != nil {
			return nil, "", err
		}
	}
	ref := strings.TrimPrefix(spec.URL, "oci://")
	if spec.Version != "" && !lastSegmentHasTag(ref) {
		ref += ":" + spec.Version
	}

	data, digest, err := l.oci().Pull(ctx, ref)
	if err != nil {
		return nil, "", fmt.Errorf("pull %s: %w", spec.URL, err)
	}
	if int64(len(data)) > l.maxBytes() {
		return nil, "", fmt.Errorf("chart %s exceeds the %d byte limit", spec.URL, l.maxBytes())
	}
	ch, err := loader.LoadArchive(bytes.NewReader(data))
	if err != nil {
		return nil, "", fmt.Errorf("load chart archive from %s: %w", spec.URL, err)
	}
	return ch, digest, nil
}

// lastSegmentHasTag reports whether the final path segment of an OCI
// reference already carries a ":tag" (host ports live in earlier segments).
func lastSegmentHasTag(ref string) bool {
	last := ref
	if i := strings.LastIndex(ref, "/"); i >= 0 {
		last = ref[i+1:]
	}
	return strings.Contains(last, ":")
}

// loadFromRepo resolves a chart from a classic helm repository index. It
// returns the sha256 of the downloaded .tgz bytes and the index entry's digest,
// and refuses a repository whose entry names a digest the bytes do not match:
// either the archive was swapped or the index is stale, and neither is a chart
// to render or to pin.
func (l *Loader) loadFromRepo(ctx context.Context, spec ChartSpec) (*chart.Chart, Provenance, error) {
	base := strings.TrimSuffix(spec.URL, "/")
	data, err := l.fetch(ctx, base+"/index.yaml")
	if err != nil {
		return nil, Provenance{}, fmt.Errorf("fetch repo index: %w", err)
	}
	var idx repo.IndexFile
	if err := yaml.Unmarshal(data, &idx); err != nil {
		return nil, Provenance{}, fmt.Errorf("parse repo index from %s: %w", base, err)
	}
	idx.SortEntries()
	cv, err := idx.Get(spec.Repo, spec.Version)
	if err != nil {
		return nil, Provenance{}, fmt.Errorf("chart %q version %q not found in repository %s: %w", spec.Repo, spec.Version, base, err)
	}
	if len(cv.URLs) == 0 {
		return nil, Provenance{}, fmt.Errorf("chart %q version %q has no download URL in repository %s", spec.Repo, spec.Version, base)
	}
	chartURL, err := repo.ResolveReferenceURL(base, cv.URLs[0])
	if err != nil {
		return nil, Provenance{}, fmt.Errorf("resolve chart URL: %w", err)
	}
	archive, err := l.fetch(ctx, chartURL)
	if err != nil {
		return nil, Provenance{}, err
	}
	sum := sha256.Sum256(archive)
	prov := Provenance{ArchiveDigest: "sha256:" + hex.EncodeToString(sum[:])}
	if cv.Digest != "" {
		prov.IndexDigest = "sha256:" + strings.TrimPrefix(strings.ToLower(strings.TrimSpace(cv.Digest)), "sha256:")
		if prov.IndexDigest != prov.ArchiveDigest {
			return nil, Provenance{}, fmt.Errorf("chart %q version %q in repository %s: the downloaded archive's sha256 is %s but the index.yaml entry's digest is %s; refusing a chart whose bytes do not match its index",
				spec.Repo, spec.Version, base, prov.ArchiveDigest, prov.IndexDigest)
		}
	}
	ch, err := loader.LoadArchive(bytes.NewReader(archive))
	if err != nil {
		return nil, Provenance{}, fmt.Errorf("load chart archive from %s: %w", chartURL, err)
	}
	return ch, prov, nil
}

// loadTgzURL downloads and loads a packaged chart archive.
func (l *Loader) loadTgzURL(ctx context.Context, url string) (*chart.Chart, error) {
	data, err := l.fetch(ctx, url)
	if err != nil {
		return nil, err
	}
	ch, err := loader.LoadArchive(bytes.NewReader(data))
	if err != nil {
		return nil, fmt.Errorf("load chart archive from %s: %w", url, err)
	}
	return ch, nil
}

func (l *Loader) fetch(ctx context.Context, url string) ([]byte, error) {
	// The chart URL is caller-supplied: reject a blocked IP literal up front.
	// Names that RESOLVE to a blocked address are caught by the transport (see
	// address.go). AllowHTTP (tests / trusted dev) targets loopback httptest
	// servers, so it opts out.
	if !l.AllowHTTP {
		if err := validateFetchURL(url, l.PrivateHosts); err != nil {
			return nil, err
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("build request for %s: %w", url, err)
	}
	resp, err := l.httpClient().Do(req)
	if err != nil {
		return nil, fmt.Errorf("GET %s: %w", url, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("GET %s: unexpected status %s", url, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, l.maxBytes()+1))
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", url, err)
	}
	if int64(len(data)) > l.maxBytes() {
		return nil, fmt.Errorf("download from %s exceeds the %d byte limit", url, l.maxBytes())
	}
	return data, nil
}

func (l *Loader) httpClient() *http.Client {
	if l.HTTPClient != nil {
		return l.HTTPClient
	}
	if l.AllowHTTP {
		// Trusted dev/test mode: plain client, no address rules (loopback
		// httptest targets are expected here).
		return http.DefaultClient
	}
	return &http.Client{Transport: l.guardedTransport()}
}

// guardedTransport is the transport shared by all production downloads.
func (l *Loader) guardedTransport() *guardedTransport {
	l.guardedOnce.Do(func() {
		if l.guarded == nil {
			dialer := &net.Dialer{KeepAlive: 30 * time.Second}
			l.guarded = newGuardedTransport(l.PrivateHosts, net.DefaultResolver.LookupIPAddr, dialer.DialContext)
		}
	})
	return l.guarded
}

func (l *Loader) oci() OCIPuller {
	if l.OCI != nil {
		return l.OCI
	}
	if l.AllowHTTP {
		return registryPuller{maxBytes: l.maxBytes()}
	}
	return registryPuller{transport: l.guardedTransport(), maxBytes: l.maxBytes()}
}

func (l *Loader) maxBytes() int64 {
	if l.MaxChartBytes > 0 {
		return l.MaxChartBytes
	}
	return defaultMaxChartBytes
}
