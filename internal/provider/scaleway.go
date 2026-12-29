package provider

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/norvexlabs/stowage-deploy/internal/env"
	"github.com/norvexlabs/stowage-deploy/internal/store"
)

func init() { Register("scaleway", func() Provider { return &Scaleway{} }) }

// Scaleway is a zone of one region: the units' disks in that region's Object Storage.
type Scaleway struct {
	access, secret, project string
	zone, region            string
	diskBucket              string
	disks                   *store.S3
}

var zoneRe = regexp.MustCompile(`^[a-z]{2}-[a-z]{3}-[0-9]$`)

func (s *Scaleway) Name() string { return "scaleway" }

func (s *Scaleway) RequiredEnv() []string {
	return []string{"SCW_ACCESS_KEY", "SCW_SECRET_KEY", "SCW_DEFAULT_PROJECT_ID", "DISK_BUCKET"}
}

func (s *Scaleway) Configure(v env.Values) error {
	s.access, s.secret, s.project = v.Get("SCW_ACCESS_KEY"), v.Get("SCW_SECRET_KEY"), v.Get("SCW_DEFAULT_PROJECT_ID")
	s.zone = v.Or("SCW_ZONE", "nl-ams-1")
	if !zoneRe.MatchString(s.zone) {
		return fmt.Errorf("SCW_ZONE=%s is not a Scaleway zone (nl-ams-1)", s.zone)
	}
	s.region = s.zone[:strings.LastIndex(s.zone, "-")]
	s.diskBucket = v.Get("DISK_BUCKET")
	var err error
	s.disks, err = store.NewS3(s.endpoint(), s.region, s.diskBucket, s.access, s.secret)
	return err
}

func (s *Scaleway) endpoint() string { return "https://s3." + s.region + ".scw.cloud" }

func (s *Scaleway) OnPremise() bool { return false }

func (s *Scaleway) DefaultLocation() string { return s.zone }

// CheckLocation: a zone of the disk bucket's region (a disk is imported from the region's storage).
func (s *Scaleway) CheckLocation(loc string) error {
	if !zoneRe.MatchString(loc) || loc[:strings.LastIndex(loc, "-")] != s.region {
		return fmt.Errorf("location %s: a zone of %s, the disk bucket's region (e.g. %s-2)", loc, s.region, s.region)
	}
	return nil
}

func (s *Scaleway) TFVars() map[string]any {
	return map[string]any{"project": s.project, "bucket": s.diskBucket}
}

// TFEnv: the provider's key, which also signs a disk's upload.
func (s *Scaleway) TFEnv() []string {
	return []string{"SCW_ACCESS_KEY=" + s.access, "SCW_SECRET_KEY=" + s.secret}
}

// TFSettings: the provider's configuration file read as empty. The operator's own
// (~/.config/scw/config.yaml) would give what the environment does not: another API's address, a
// certificate unchecked. The file must be there: the provider refuses a path that names none.
func (s *Scaleway) TFSettings(empty string) []string { return []string{"SCW_CONFIG_PATH=" + empty} }

// DropEnv: the provider reads its API's address (SCW_API_URL), its object storage's, a profile and
// whether certificates are checked there; the zone and the project are the root's variables (the
// unit's zone, the account's project), and the provider given them twice warns. SCALEWAY_* is the
// older name of the same settings, which it still reads (a region, an organization).
func (s *Scaleway) DropEnv() []string { return []string{"SCW_*", "SCALEWAY_*"} }

// DiskKey is whether key is one of a unit's disks as the VM module names them
// (stowage/<name>-<12 hex>-<8 hex>.qcow2, <name> the unit's resource name: contract rule 10): never
// another unit's whose name starts the same.
func DiskKey(slug, key string) bool {
	rest, ok := strings.CutPrefix(key, "stowage/"+slug+"-")
	return ok && diskSuffix.MatchString(rest)
}

var diskSuffix = regexp.MustCompile(`^[0-9a-f]{12}-[0-9a-f]{8}\.qcow2$`)

// Cleanup aborts the multipart uploads a stopped run left of a unit's own disk (slug: the unit's
// resource name): kept, and billed, until aborted.
func (s *Scaleway) Cleanup(ctx context.Context, slug string) (string, error) {
	n, err := s.disks.AbortUploads(ctx, "stowage/"+slug+"-", func(k string) bool { return DiskKey(slug, k) })
	if err != nil || n == 0 {
		return "", err
	}
	return fmt.Sprintf("%d incomplete disk upload(s) aborted", n), nil
}
