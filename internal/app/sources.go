package app

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"
)

// ValidSSHSources refuses SSH sources (.env's key) the VM module refuses: each a prefix written as its masked
// form is, an IPv4 one of /8 or narrower, an IPv6 one of /16 or narrower; one at least (contract
// rule 3: never null, never empty).
func ValidSSHSources(key string, list []string) error {
	if len(list) == 0 {
		return fmt.Errorf("%s: one CIDR at least", key)
	}
	for _, c := range list {
		p, err := netip.ParsePrefix(c)
		if err != nil {
			return fmt.Errorf("%s: %s is not a CIDR (203.0.113.4/32)", key, c)
		}
		if m := p.Masked().String(); m != c {
			return fmt.Errorf("%s: %s is not written masked (%s)", key, c, m)
		}
		if min := map[bool]int{true: 8, false: 16}[p.Addr().Is4()]; p.Bits() < min {
			return fmt.Errorf("%s: %s is wider than /%d", key, c, min)
		}
	}
	return nil
}

// traceURL is where lookup asks this machine's address.
var traceURL = "https://1.1.1.1/cdn-cgi/trace"

// validPublicAddress refuses a PUBLIC_ADDRESS (.env's key) that is neither an address nor lookup.
func validPublicAddress(key, v string) error {
	if v == "" || v == "lookup" || v == "none" {
		return nil
	}
	if _, err := netip.ParseAddr(v); err != nil {
		return fmt.Errorf("%s: %q is not an address (203.0.113.4), lookup or none", key, v)
	}
	return nil
}

// PublicAddress is this machine's IPv4 as the Internet sees it, asked of Cloudflare's resolver
// (https://1.1.1.1/cdn-cgi/trace, over IPv4): "" when it cannot be read, or what it answers is no
// IPv4 address. Run only when a PUBLIC_ADDRESS of .env is lookup.
func PublicAddress(ctx context.Context) string {
	c := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, addr string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp4", addr)
		}}}
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, traceURL, nil)
	r, err := c.Do(req)
	if err != nil {
		return ""
	}
	defer r.Body.Close()
	b, _ := io.ReadAll(r.Body)
	for _, l := range strings.Split(string(b), "\n") {
		if ip, ok := strings.CutPrefix(l, "ip="); ok {
			if a, err := netip.ParseAddr(strings.TrimSpace(ip)); err == nil && a.Is4() {
				return a.String()
			}
			return ""
		}
	}
	return ""
}

// Admitted is whether address is in one of sources (CIDRs).
func Admitted(address string, sources []string) bool {
	a, err := netip.ParseAddr(address)
	if err != nil {
		return false
	}
	for _, s := range sources {
		if p, err := netip.ParsePrefix(s); err == nil && p.Contains(a) {
			return true
		}
	}
	return false
}

// privateAlone is whether sources (valid CIDRs) hold no public address: a private network's, a
// link's, or a carrier's shared ones (RFC 6598, an overlay's too) alone.
func privateAlone(sources []string) bool {
	shared := netip.MustParsePrefix("100.64.0.0/10")
	for _, s := range sources {
		p, err := netip.ParsePrefix(s)
		if err != nil {
			return false
		}
		if a := p.Addr(); !a.IsPrivate() && !a.IsLinkLocalUnicast() && !(shared.Contains(a) && p.Bits() >= shared.Bits()) {
			return false
		}
	}
	return true
}
