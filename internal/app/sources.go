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

// ValidSSHSources refuses SSH sources the VM module refuses: each a prefix written as its masked
// form is, an IPv4 one of /8 or narrower, an IPv6 one of /16 or narrower; one at least (contract
// rule 3: never null, never empty).
func ValidSSHSources(list []string) error {
	if len(list) == 0 {
		return fmt.Errorf("SSH_SOURCES: one CIDR at least")
	}
	for _, c := range list {
		p, err := netip.ParsePrefix(c)
		if err != nil {
			return fmt.Errorf("SSH_SOURCES: %s is not a CIDR (203.0.113.4/32)", c)
		}
		if m := p.Masked().String(); m != c {
			return fmt.Errorf("SSH_SOURCES: %s is not written masked (%s)", c, m)
		}
		if min := map[bool]int{true: 8, false: 16}[p.Addr().Is4()]; p.Bits() < min {
			return fmt.Errorf("SSH_SOURCES: %s is wider than /%d", c, min)
		}
	}
	return nil
}

// traceURL is where lookup asks this machine's address.
var traceURL = "https://1.1.1.1/cdn-cgi/trace"

// validPublicAddress refuses a PUBLIC_ADDRESS that is neither an address nor lookup.
func validPublicAddress(v string) error {
	if v == "" || v == "lookup" || v == "none" {
		return nil
	}
	if _, err := netip.ParseAddr(v); err != nil {
		return fmt.Errorf("PUBLIC_ADDRESS: %q is not an address (203.0.113.4), lookup or none", v)
	}
	return nil
}

// PublicAddress is this machine's IPv4 as the Internet sees it, asked of Cloudflare's resolver
// (https://1.1.1.1/cdn-cgi/trace, over IPv4): "" when it cannot be read, or what it answers is no
// IPv4 address. Run only when .env's PUBLIC_ADDRESS is lookup.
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

// SSHPreflight refuses an untargeted apply from here, an address, when sources does not admit it: every apply
// keeps them on the boxes and the cloud's firewall, so it would shut this machine out.
func SSHPreflight(here string, sources []string) error {
	if !Admitted(here, sources) {
		host := here
		if a, err := netip.ParseAddr(here); err == nil {
			host = netip.PrefixFrom(a, a.BitLen()).String()
		}
		return fmt.Errorf("this machine is at %s, which SSH_SOURCES (%s) does not admit: an apply from here would shut this machine out of the boxes. Add %s to SSH_SOURCES in .env (beside the address the boxes admit now: stowage-deploy reconfigure <slug> from a machine they admit gives it them)",
			here, strings.Join(sources, ", "), host)
	}
	return nil
}
