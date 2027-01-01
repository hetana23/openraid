package config

import (
	"errors"
	"fmt"
	"slices"
	"strings"
)

// CacheConfig is the SSD cache pool (storage.snapraid.cache) —
// docs/ko/design-cache-pool.md. It holds data that changes often (app
// data, VM disks, OpenRAID's own system data) outside SnapRAID parity.
type CacheConfig struct {
	// Devices are whole-disk by-id names: one SSD, or two for a mirror.
	Devices []string `yaml:"devices"`
	// Filesystem: xfs (default for one SSD), ext4, or btrfs-raid1 (two SSDs).
	Filesystem string `yaml:"filesystem,omitempty"`
}

// CacheMount is where the cache pool is mounted.
const CacheMount = "/mnt/cache"

// DrivesRoot holds the cloud drives' folders (internal/drives).
const DrivesRoot = "/mnt/drives"

// StorageDrive marks a cloud drive among the SMB shares. Never in the config
// file: internal/drives keeps those.
const StorageDrive = "drive"

// FS returns the filesystem with the default applied.
func (c CacheConfig) FS() string {
	if c.Filesystem == "" {
		if len(c.Devices) == 2 {
			return "btrfs-raid1"
		}
		return "xfs"
	}
	return c.Filesystem
}

// Validate checks the cache section against the array's disks.
func (c CacheConfig) Validate(arrayIDs []string) error {
	var errs []error
	switch n := len(c.Devices); {
	case n == 0 || n > 2:
		errs = append(errs, fmt.Errorf("cache: 1 or 2 devices, got %d", n))
	}
	fs := c.FS()
	switch {
	case len(c.Devices) == 2 && fs != "btrfs-raid1":
		errs = append(errs, errors.New("cache: two devices are a btrfs-raid1 mirror"))
	case len(c.Devices) == 1 && !slices.Contains([]string{"xfs", "ext4", "btrfs"}, fs):
		errs = append(errs, fmt.Errorf("cache: filesystem %q is not one of xfs, ext4, btrfs", fs))
	}
	seen := map[string]bool{}
	for _, id := range c.Devices {
		switch {
		case !byIDRE.MatchString(id) || strings.Contains(id, "-part"):
			errs = append(errs, fmt.Errorf("cache: %q is not a whole-disk /dev/disk/by-id name", id))
		case slices.Contains(arrayIDs, id):
			errs = append(errs, fmt.Errorf("cache: disk %s is already in the array", id))
		case seen[id]:
			errs = append(errs, fmt.Errorf("cache: disk %s is listed twice", id))
		}
		seen[id] = true
	}
	return errors.Join(errs...)
}
