package provider

import (
	"fmt"
	"net"

	"github.com/norvexlabs/stowage-deploy/internal/env"
)

func ipv4(s string) bool {
	ip := net.ParseIP(s)
	return ip != nil && ip.To4() != nil && ip.String() == s
}

// ipv4Key is key's value, an IPv4 address.
func ipv4Key(v env.Values, key string) (string, error) {
	g := v.Get(key)
	if !ipv4(g) {
		return "", fmt.Errorf("%s=%s: an IPv4 address", key, g)
	}
	return g, nil
}

// dnsList is key's value, IPv4 addresses, comma-separated, one at least.
func dnsList(v env.Values, key string) ([]string, error) {
	dns := env.List(v.Get(key))
	if len(dns) == 0 {
		return nil, fmt.Errorf("%s: one IPv4 address at least, comma-separated", key)
	}
	for _, d := range dns {
		if !ipv4(d) {
			return nil, fmt.Errorf("%s: %s is not an IPv4 address", key, d)
		}
	}
	return dns, nil
}

// anyList is l as a variable's list value.
func anyList(l []string) []any {
	out := make([]any, len(l))
	for i, s := range l {
		out[i] = s
	}
	return out
}
