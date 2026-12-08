package provider

import (
	"context"
	"fmt"
	"net"
	"regexp"
	"strconv"
	"strings"
	"unicode"

	"github.com/norvexlabs/stowage-deploy/internal/env"
)

func init() { Register("vsphere", func() Provider { return &VSphere{} }) }

// VSphere is one vCenter: a unit's VM made through one of its ESXi hosts, on one of its datastores
// (the location), the deployments' states and objects in an S3-compatible store of the operator's
// choosing.
type VSphere struct {
	server, user, password string
	datacenter, cluster    string
	esxiHost, folder       string
	datastore, network     string
	gateway                string
	dns                    []string
	allowUnverified        string
	s3State
}

// hostLabelRe is one label of a DNS name.
var hostLabelRe = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9-]{0,61}[A-Za-z0-9])?$`)

func (s *VSphere) Name() string { return "vsphere" }

func (s *VSphere) RequiredEnv() []string {
	return []string{
		"VSPHERE_SERVER", "VSPHERE_USER", "VSPHERE_PASSWORD", "VSPHERE_DATACENTER",
		"VSPHERE_ESXI_HOST", "VSPHERE_DATASTORE", "VSPHERE_NETWORK", "VSPHERE_GATEWAY", "VSPHERE_DNS",
	}
}

func (s *VSphere) Configure(v env.Values) error {
	s.server, s.user, s.password = v.Get("VSPHERE_SERVER"), v.Get("VSPHERE_USER"), v.Get("VSPHERE_PASSWORD")
	// The value is not shown: written as a URL, it may carry the login.
	if !serverAddress(s.server) {
		return fmt.Errorf("VSPHERE_SERVER: vCenter's host name or address and its port if not 443, <host>[:<port>] (vc.example.com, 192.0.2.10:8443, [2001:db8::10]), no scheme, path or user")
	}
	s.datacenter, s.cluster, s.esxiHost = v.Get("VSPHERE_DATACENTER"), v.Get("VSPHERE_CLUSTER"), v.Get("VSPHERE_ESXI_HOST")
	s.folder, s.datastore, s.network = v.Get("VSPHERE_FOLDER"), v.Get("VSPHERE_DATASTORE"), v.Get("VSPHERE_NETWORK")
	if err := checkDatastore(s.datastore); err != nil {
		return fmt.Errorf("VSPHERE_DATASTORE: %w", err)
	}
	var err error
	if s.gateway, err = ipv4Key(v, "VSPHERE_GATEWAY"); err != nil {
		return err
	}
	if s.dns, err = dnsList(v, "VSPHERE_DNS"); err != nil {
		return err
	}
	if s.allowUnverified, err = flag(v, "VSPHERE_ALLOW_UNVERIFIED_SSL", "false"); err != nil {
		return err
	}
	return s.configureState(v)
}

// serverAddress is vCenter's address as the vsphere provider takes VSPHERE_SERVER: a DNS name, an
// IPv4 address or a bracketed IPv6 address, then a port (1 to 65535) or none; nothing else.
func serverAddress(s string) bool {
	if strings.HasPrefix(s, "[") && strings.HasSuffix(s, "]") {
		return ipv6(s[1 : len(s)-1])
	}
	host := s
	if h, p, err := net.SplitHostPort(s); err == nil {
		n, err := strconv.Atoi(p)
		if err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != p {
			return false
		}
		if strings.HasPrefix(s, "[") {
			return ipv6(h)
		}
		host = h
	}
	if ipv4(host) {
		return true
	}
	if len(host) > 253 {
		return false
	}
	labels := strings.Split(host, ".")
	for _, l := range labels {
		if !hostLabelRe.MatchString(l) {
			return false
		}
	}
	// A name of digits and dots alone is an IPv4 address written wrong, never a host.
	_, err := strconv.Atoi(labels[len(labels)-1])
	return err != nil
}

// ipv6 is an IPv6 address (an IPv4 one written as IPv6 included), never an IPv4 one.
func ipv6(s string) bool { return strings.Contains(s, ":") && net.ParseIP(s) != nil }

// checkDatastore refuses what is never a datastore's name in vCenter: an empty name, a `/` (a
// path's separator) or a control character. Whether vCenter has it, OpenTofu's plan says.
func checkDatastore(d string) error {
	if d == "" {
		return fmt.Errorf("a datastore's name, not empty")
	}
	for _, r := range d {
		if r == '/' || unicode.IsControl(r) {
			return fmt.Errorf("%q is not a datastore's name (no /, no control character)", d)
		}
	}
	return nil
}

func (s *VSphere) DefaultLocation() string { return s.datastore }

// CheckLocation: a datastore's name, by its form alone.
func (s *VSphere) CheckLocation(loc string) error {
	if err := checkDatastore(loc); err != nil {
		return fmt.Errorf("location: %w", err)
	}
	return nil
}

// TFVars: vCenter's inventory the module reads; the cluster and the folder null when unset (the
// ESXi host's own resource pool, the datacenter's root folder).
func (s *VSphere) TFVars() map[string]any {
	return map[string]any{
		"datacenter": s.datacenter, "cluster": orNil(s.cluster), "esxi_host": s.esxiHost,
		"folder": orNil(s.folder), "network": s.network, "gateway": s.gateway, "dns": anyList(s.dns),
	}
}

// orNil is s, nil when empty (the variable left at its default, null).
func orNil(s string) any {
	if s == "" {
		return nil
	}
	return s
}

// TFEnv: vCenter's address and password, which the vsphere provider reads; the store's key for
// the S3 backend.
func (s *VSphere) TFEnv() []string {
	return append([]string{"VSPHERE_SERVER=" + s.server, "VSPHERE_PASSWORD=" + s.password}, s.stateTFEnv()...)
}

// TFSettings: vCenter's user, no secret (redacted, a name such as root would blank every match of
// it in a log), and whether the vsphere provider accepts the certificates unverified.
func (s *VSphere) TFSettings() []string {
	return []string{"VSPHERE_USER=" + s.user, "VSPHERE_ALLOW_UNVERIFIED_SSL=" + s.allowUnverified}
}

// vsphereEnv is the vsphere provider's other settings the operator's shell may hold: another
// address (VSPHERE_VCENTER), a session kept on disk past the .env's login, a keep-alive or a
// timeout of its own, and the client's debug log, which writes the login.
var vsphereEnv = []string{
	"VSPHERE_VCENTER", "VSPHERE_PERSIST_SESSION", "VSPHERE_VIM_SESSION_PATH",
	"VSPHERE_REST_SESSION_PATH", "VSPHERE_VIM_KEEP_ALIVE", "VSPHERE_API_TIMEOUT",
	"VSPHERE_CLIENT_DEBUG", "VSPHERE_CLIENT_DEBUG_PATH", "VSPHERE_CLIENT_DEBUG_PATH_RUN",
}

// DropEnv: the vsphere provider's settings beside the .env's (vsphereEnv) and the shell's AWS
// settings (awsEnv).
func (s *VSphere) DropEnv() []string {
	return append(append([]string{}, vsphereEnv...), awsEnv...)
}

// Cleanup: nothing is cleaned by the tool. A cut create may leave a VM named as the unit and its
// seed ISO under the datastore's stowage/ (docs/operations.md, "Clouds"); neither is billed.
func (s *VSphere) Cleanup(context.Context, string) (string, error) { return "", nil }
