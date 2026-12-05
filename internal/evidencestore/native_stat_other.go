//go:build !linux && !darwin

package evidencestore

import (
	f "github.com/mohammadali-al/fleet-control-monitoring-platform/internal/evidenceformat"
	"os"
)

func workerNativeStat(info os.FileInfo) (f.Fields, error) { return nil, f.UnsupportedFeature }
