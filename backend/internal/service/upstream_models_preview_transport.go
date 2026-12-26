package service

import (
	"context"
	"crypto/tls"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/util/urlvalidator"
)

// Keep lookup and dispatch local to one preview. The pooled account transport
// cannot pin both a proxy dial and the destination of its CONNECT/SOCKS tunnel.
type modelPreviewNetwork struct {
	lookup    func(context.Context, string) ([]net.IPAddr, error)
	roundTrip func(*http.Transport, *http.Request) (*http.Response, error)
}

func validModelPreviewURL(u *url.URL) bool {
	if u == nil || u.Scheme != "https" || u.User != nil || u.ForceQuery || u.RawQuery != "" || u.Fragment != "" ||
		strings.HasSuffix(u.Host, ":") || strings.ContainsAny(u.Host, "[]") || !modelPreviewHostname(u.Hostname()) {
		return false
	}
	_, err := urlvalidator.ValidateHTTPSURL(u.String(), urlvalidator.ValidationOptions{})
	return err == nil
}

func modelPreviewHostname(host string) bool {
	host = strings.ToLower(host)
	if isBlockedHostname(host) || strings.HasSuffix(host, ".localhost") || strings.HasSuffix(host, ".internal") ||
		net.ParseIP(host) != nil || len(host) > 253 || !strings.Contains(host, ".") {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if label == "" || len(label) > 63 || label[0] == '-' || label[len(label)-1] == '-' {
			return false
		}
		for _, ch := range label {
			if !(ch >= 'a' && ch <= 'z' || ch >= '0' && ch <= '9' || ch == '-') {
				return false
			}
		}
	}
	return strings.ContainsAny(host[strings.LastIndexByte(host, '.')+1:], "abcdefghijklmnopqrstuvwxyz")
}

// Reserved, transition and special service addresses in addition to the shared
// monitor guard's private, loopback, link-local and CGNAT ranges.
var modelPreviewReserved = mustParseCIDRs([]string{
	"168.63.129.16/32", "192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15",
	"198.51.100.0/24", "203.0.113.0/24", "240.0.0.0/4", "::/96", "64:ff9b::/96", "64:ff9b:1::/48",
	"100::/64", "2001::/32", "2001:db8::/32", "2002::/16", "fec0::/10",
})

func (n modelPreviewNetwork) resolve(ctx context.Context, host string) (string, error) {
	var addresses []net.IPAddr
	var err error
	if ip := net.ParseIP(host); ip != nil { // Only saved proxies may use IP literals.
		addresses = []net.IPAddr{{IP: ip}}
	} else {
		addresses, err = n.lookup(ctx, host)
	}
	if err != nil || len(addresses) == 0 {
		return "", newUpstreamModelSyncUpstreamError("Model preview DNS lookup failed", nil)
	}
	for _, addr := range addresses {
		if !addr.IP.IsGlobalUnicast() || isPrivateIP(addr.IP) || addr.Zone != "" {
			return "", newUpstreamModelSyncConfigError("Model preview requires public addresses", nil)
		}
		for _, block := range modelPreviewReserved {
			if block.Contains(addr.IP) {
				return "", newUpstreamModelSyncConfigError("Model preview requires public addresses", nil)
			}
		}
	}
	return addresses[0].IP.String(), nil
}

func (n modelPreviewNetwork) configureProxy(ctx context.Context, tr *http.Transport, p *Proxy) error {
	if (p.Protocol != "http" && p.Protocol != "https" && p.Protocol != "socks5" && p.Protocol != "socks5h") ||
		p.Port <= 0 || p.Port > 65535 || (net.ParseIP(p.Host) == nil && !modelPreviewHostname(p.Host)) ||
		(p.Username == "") != (p.Password == "") {
		return newUpstreamModelSyncConfigError("Invalid preview proxy", nil)
	}
	ip, err := n.resolve(ctx, p.Host)
	if err != nil {
		return err
	}
	u := &url.URL{Scheme: p.Protocol, Host: net.JoinHostPort(ip, strconv.Itoa(p.Port))}
	if p.Username != "" {
		u.User = url.UserPassword(p.Username, p.Password)
	}
	if p.Protocol == "https" {
		// Terminate proxy TLS separately: the transport's TLSClientConfig is
		// pinned to the upstream hostname, not the proxy's certificate name.
		u.Scheme = "http"
		dial := tr.DialContext
		tr.DialContext = func(dialCtx context.Context, network, address string) (net.Conn, error) {
			conn, err := dial(dialCtx, network, address)
			if err != nil {
				return nil, err
			}
			secure := tls.Client(conn, &tls.Config{ServerName: p.Host, MinVersion: tls.VersionTLS12})
			if err := secure.HandshakeContext(ctx); err != nil {
				_ = conn.Close()
				return nil, err
			}
			return secure, nil
		}
	}
	tr.Proxy = http.ProxyURL(u)
	return nil
}

func (n modelPreviewNetwork) get(req *http.Request, proxy *Proxy, gateway bool) (*http.Response, error) {
	ctx := req.Context()
	tr := &http.Transport{
		// net/http may detach a dial from its request context. This transport
		// belongs to one preview, so also bound CONNECT and TLS by its deadline.
		DialContext: func(_ context.Context, network, address string) (net.Conn, error) {
			conn, err := safeDialContext(ctx, network, address)
			if err != nil {
				return nil, err
			}
			if deadline, ok := ctx.Deadline(); ok {
				if err := conn.SetDeadline(deadline); err != nil {
					_ = conn.Close()
					return nil, err
				}
			}
			return conn, nil
		},
		TLSClientConfig:        &tls.Config{ServerName: req.URL.Hostname(), MinVersion: tls.VersionTLS12},
		DisableKeepAlives:      true,
		MaxResponseHeaderBytes: 64 << 10,
	}
	if proxy != nil {
		if err := n.configureProxy(ctx, tr, proxy); err != nil {
			return nil, err
		}
	}
	ip, err := n.resolve(ctx, req.URL.Hostname())
	if err != nil {
		return nil, err
	}
	port := req.URL.Port()
	if port == "" {
		port = "443"
	}
	current := req.URL
	for redirects := 0; ; redirects++ {
		// Pin the wire authority even for CONNECT/SOCKS. Host and TLS SNI
		// remain the original name; no second resolution by client or proxy.
		wire := req.Clone(ctx)
		*wire.URL = *current
		wire.Host = req.URL.Host
		wire.URL.Host = net.JoinHostPort(ip, port)
		resp, err := n.roundTrip(tr, wire)
		if err != nil {
			return nil, newUpstreamModelSyncUpstreamError("Failed to request upstream model list", nil)
		}
		switch resp.StatusCode {
		case http.StatusMovedPermanently, http.StatusFound, http.StatusSeeOther, http.StatusTemporaryRedirect, http.StatusPermanentRedirect:
			_ = resp.Body.Close()
		default:
			return resp, nil
		}
		location := resp.Header.Get("Location")
		next, err := current.Parse(location)
		if redirects >= 3 || location == "" || strings.Contains(location, "#") || err != nil || !validModelPreviewURL(next) ||
			!strings.EqualFold(next.Host, req.URL.Host) || (gateway && next.EscapedPath() != req.URL.EscapedPath()) {
			return nil, newUpstreamModelSyncConfigError("Model preview redirect is not allowed", nil)
		}
		current = next
	}
}
