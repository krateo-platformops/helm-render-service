package render

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/netip"
	neturl "net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Charts are fetched from a CALLER-SUPPLIED address, so the service decides
// which addresses it connects to. The same rules hold for every kind of source
// (https archive, helm repository, OCI registry) and for every request a
// source leads to (redirects, an archive URL named by a repository index, the
// token address named by a registry):
//   1. validateFetchURL rejects an IP-literal host in a blocked range up front.
//   2. the transport of newGuardedTransport resolves the name, refuses the
//      CONNECTION if any resolved address is blocked, and dials the exact IP it
//      checked, so a name that resolves to a private address is refused too,
//      also when the answer changes between two lookups.
//
//   3. the same transport refuses plain http, wherever it comes up: a redirect,
//      an archive URL in a repository index, a registry that offers no TLS.
//
// Hosts listed in Loader.PrivateHosts may be private and may use plain http.
// AllowHTTP (tests / trusted dev) turns all layers off.
//
// Errors reach the caller. They name the host the caller asked for, never an
// address it resolved to: a name that does not exist and a name whose address is
// refused give the same text. The details go to the log.

func prefixes(cidrs ...string) []netip.Prefix {
	out := make([]netip.Prefix, len(cidrs))
	for i, c := range cidrs {
		out[i] = netip.MustParsePrefix(c)
	}
	return out
}

var (
	// neverFetched is refused for every host, listed or not.
	neverFetched = prefixes(
		"0.0.0.0/8",      // "this network"; 0.0.0.0 reaches the local host
		"169.254.0.0/16", // link-local, incl. the cloud metadata address
		"224.0.0.0/4",    // multicast
		"240.0.0.0/4",    // reserved, incl. broadcast
		"::/128",         // unspecified
		"fe80::/10",      // link-local
		"ff00::/8",       // multicast
		// platform and metadata addresses of clouds outside the link-local ranges
		"168.63.129.16/32", "100.100.100.200/32", "192.0.0.192/32", "fd00:ec2::254/128",
	)
	// privateRanges is refused unless the host is listed as private.
	privateRanges = prefixes(
		"10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", // RFC 1918
		"127.0.0.0/8", "::1/128", // loopback
		"100.64.0.0/10",  // shared address space (carrier NAT, some pod networks)
		"192.0.0.0/24",   // IETF protocol assignments
		"198.18.0.0/15",  // benchmarking
		"fc00::/7",       // unique local
		"fec0::/10",      // site-local (deprecated)
		"64:ff9b:1::/48", // local-use NAT64
		"2001::/32",      // Teredo
	)
	// embeddedIPv4 lists the IPv6 ranges that carry an IPv4 address, with the
	// offset of its four bytes. Such an address is judged by the IPv4 address.
	embeddedIPv4 = []struct {
		prefix netip.Prefix
		offset int
	}{
		{netip.MustParsePrefix("64:ff9b::/96"), 12},    // NAT64
		{netip.MustParsePrefix("::ffff:0:0:0/96"), 12}, // IPv4-translated
		{netip.MustParsePrefix("::/96"), 12},           // IPv4-compatible (deprecated)
		{netip.MustParsePrefix("2002::/16"), 2},        // 6to4
	}
)

func inAny(addr netip.Addr, ranges []netip.Prefix) bool {
	return slices.ContainsFunc(ranges, func(p netip.Prefix) bool { return p.Contains(addr) })
}

// addressRefused reports whether ip must not be connected to. mayBePrivate is
// true for a host listed in Loader.PrivateHosts.
func addressRefused(ip net.IP, mayBePrivate bool) bool {
	addr, ok := netip.AddrFromSlice(ip)
	if !ok {
		return true
	}
	addr = addr.Unmap() // IPv4-mapped IPv6 is the IPv4 address
	if inAny(addr, neverFetched) {
		return true
	}
	if inAny(addr, privateRanges) {
		return !mayBePrivate
	}
	for _, e := range embeddedIPv4 {
		if e.prefix.Contains(addr) {
			b := addr.As16()
			return addressRefused(net.IP(b[e.offset:e.offset+4]), mayBePrivate)
		}
	}
	return false
}

// isBlockedIP reports whether ip is refused for a host that is not listed.
func isBlockedIP(ip net.IP) bool { return addressRefused(ip, false) }

var hostNamePattern = regexp.MustCompile(`^[a-z0-9_]([a-z0-9._-]*[a-z0-9])?$`)

// ParsePrivateHosts reads a comma-separated list of hosts for
// Loader.PrivateHosts. An entry is a host name or IP address, optionally with
// a port ("registry.internal", "registry.internal:5000", "[fd00::1]:5000");
// URLs, paths and patterns are errors.
func ParsePrivateHosts(list string) ([]string, error) {
	var out []string
	for _, raw := range strings.Split(list, ",") {
		entry := strings.TrimSpace(raw)
		if entry == "" {
			continue
		}
		host, port := entry, ""
		if _, err := netip.ParseAddr(entry); err != nil && strings.Contains(entry, ":") {
			if host, port, err = net.SplitHostPort(entry); err != nil {
				return nil, fmt.Errorf("%q is not a host or host:port", entry)
			}
			if n, err := strconv.ParseUint(port, 10, 16); err != nil || n == 0 {
				return nil, fmt.Errorf("%q has an invalid port", entry)
			}
		}
		host = canonicalHost(host)
		if _, err := netip.ParseAddr(host); err != nil && !hostNamePattern.MatchString(host) {
			return nil, fmt.Errorf("%q is not a host or host:port", entry)
		}
		if port != "" {
			host = net.JoinHostPort(host, port)
		}
		out = append(out, host)
	}
	return out, nil
}

// canonicalHost gives a host name or IP address the one spelling that
// ParsePrivateHosts stores.
func canonicalHost(host string) string {
	if addr, err := netip.ParseAddr(host); err == nil {
		return addr.Unmap().String()
	}
	return strings.ToLower(host)
}

// isListed reports whether host, or host with this port, is in privateHosts.
func isListed(privateHosts []string, host, port string) bool {
	host = canonicalHost(host)
	return slices.Contains(privateHosts, host) || slices.Contains(privateHosts, net.JoinHostPort(host, port))
}

// validateFetchURL rejects an https:// or oci:// URL whose host is an IP
// literal the service does not connect to.
func validateFetchURL(rawURL string, privateHosts []string) error {
	u, err := neturl.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("parse url %q: %w", rawURL, err)
	}
	host, port := u.Hostname(), u.Port()
	if host == "" {
		return fmt.Errorf("url %q has no host", rawURL)
	}
	if port == "" {
		port = "443"
	}
	if ip := net.ParseIP(host); ip != nil && addressRefused(ip, isListed(privateHosts, host, port)) {
		return errNotAllowed(host, isListed(privateHosts, host, port))
	}
	return nil
}

// errNotAllowed is the one answer for a host without an address the service
// connects to, whether the name does not exist or its address is refused.
func errNotAllowed(host string, listed bool) error {
	if listed {
		return fmt.Errorf("chart host %s has no address that a listed host may have", host)
	}
	return fmt.Errorf("chart host %s is not allowed: it has no public address and is not listed as a private chart host", host)
}

type (
	lookupFunc func(ctx context.Context, host string) ([]net.IPAddr, error)
	dialFunc   func(ctx context.Context, network, addr string) (net.Conn, error)
)

// guardedTransport is the production transport for every chart download:
// standard behaviour plus the plain-http rule and the dial-time address check.
type guardedTransport struct {
	privateHosts []string
	base         *http.Transport
}

// newGuardedTransport uses no proxy: behind one, the address check would see the
// proxy's address instead of the target's. Request-level timeouts come from the
// caller's context.
func newGuardedTransport(privateHosts []string, lookup lookupFunc, dial dialFunc) *guardedTransport {
	return &guardedTransport{privateHosts: privateHosts, base: &http.Transport{
		DialContext:           guardedDialContext(privateHosts, lookup, dial),
		ForceAttemptHTTP2:     true,
		MaxIdleConns:          10,
		IdleConnTimeout:       90 * time.Second,
		TLSHandshakeTimeout:   10 * time.Second,
		ExpectContinueTimeout: 1 * time.Second,
	}}
}

func (t *guardedTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if req.URL.Scheme == "http" {
		host, port := req.URL.Hostname(), req.URL.Port()
		if port == "" {
			port = "80"
		}
		if !isListed(t.privateHosts, host, port) {
			return nil, fmt.Errorf("chart host %s would be read over plain http, which is only allowed for a listed private chart host", host)
		}
	}
	return t.base.RoundTrip(req)
}

// guardedDialContext resolves the host, refuses the dial if ANY resolved IP is
// refused, then dials the exact IP it checked (no second lookup).
func guardedDialContext(privateHosts []string, lookup lookupFunc, dial dialFunc) dialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		mayBePrivate := isListed(privateHosts, host, port)
		refuse := func(reason any) error {
			log.Printf("chart host %q refused: %v", addr, reason)
			return errNotAllowed(host, mayBePrivate)
		}
		ips, err := lookup(ctx, host)
		if ctx.Err() != nil {
			log.Printf("chart host %q: the lookup did not finish in time: %v", addr, err)
			return nil, ctx.Err()
		}
		if err != nil {
			return nil, refuse(err)
		}
		if len(ips) == 0 {
			return nil, refuse("no addresses")
		}
		for _, ipa := range ips {
			if addressRefused(ipa.IP, mayBePrivate) {
				return nil, refuse(fmt.Sprintf("%s is not a public address", ipa.IP))
			}
		}
		for _, ipa := range ips {
			conn, derr := dial(ctx, network, net.JoinHostPort(ipa.IP.String(), port))
			if derr == nil {
				return quietConn{conn}, nil
			}
			log.Printf("chart host %q: %v", addr, derr)
		}
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, fmt.Errorf("chart host %s does not accept the connection", host)
	}
}

// withoutAddresses removes the local and remote address from a network error
// ("read tcp 10.0.0.7:41000->10.0.0.5:443: connection reset by peer").
func withoutAddresses(err error) error {
	var op *net.OpError
	if errors.As(err, &op) {
		return &net.OpError{Op: op.Op, Net: op.Net, Err: op.Err}
	}
	return err
}

// quietConn is a connection whose errors carry no addresses.
type quietConn struct{ net.Conn }

func (c quietConn) Read(p []byte) (int, error) {
	n, err := c.Conn.Read(p)
	return n, withoutAddresses(err)
}

func (c quietConn) Write(p []byte) (int, error) {
	n, err := c.Conn.Write(p)
	return n, withoutAddresses(err)
}
