//go:build darwin

package evidencestore

import (
	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	"os"
	"syscall"
)

func workerNativeStat(info os.FileInfo) (f.Fields, error) {
	s, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil, f.UnsupportedFeature
	}
	return workerStatFields(info, uint64(s.Dev), uint64(s.Ino), s.Ctimespec.Sec, s.Ctimespec.Nsec)
}
