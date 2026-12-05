package config

import (
	"fmt"
	"reflect"
)

// StorageConfig is the gated native storage policy. Zero retains legacy capture.
type StorageConfig struct {
	StorageFormat      string `json:"storage_format,omitempty"`
	Disabled           bool   `json:"disabled,omitempty"`
	Reset              bool   `json:"reset,omitempty"`
	CompressionLevel   int    `json:"compression_level,omitempty"`
	BlockTargetBytes   int    `json:"block_target_bytes,omitempty"`
	MaxActiveSessions  int    `json:"max_active_sessions,omitempty"`
	PacketQueuePackets int    `json:"packet_queue_packets,omitempty"`
	MemoryBudgetBytes  int64  `json:"memory_budget_bytes,omitempty"`
	ScratchBudgetBytes int64  `json:"scratch_budget_bytes,omitempty"`
}

func (s StorageConfig) IsZero() bool { return s == (StorageConfig{}) }
func (s StorageConfig) Native() bool { return s.StorageFormat == "fev1" }
func (s StorageConfig) Defaults() StorageConfig {
	if s.CompressionLevel == 0 {
		s.CompressionLevel = 1
	}
	if s.BlockTargetBytes == 0 {
		s.BlockTargetBytes = 1 << 20
	}
	if s.MaxActiveSessions == 0 {
		s.MaxActiveSessions = 4
	}
	if s.PacketQueuePackets == 0 {
		s.PacketQueuePackets = 4096
		if s.Native() {
			s.PacketQueuePackets = 256
		}
	}
	if s.MemoryBudgetBytes == 0 {
		s.MemoryBudgetBytes = 1 << 30
	}
	if s.ScratchBudgetBytes == 0 {
		s.ScratchBudgetBytes = 256 << 20
	}
	return s
}
func (s StorageConfig) Reservation() int64 {
	s = s.Defaults()
	return 192<<20 + 4*int64(s.BlockTargetBytes) + 65536*int64(s.PacketQueuePackets)
}
func (c CaptureConfig) Validate() error {
	s := c.StorageConfig.Defaults()
	if c.Reset {
		q := c
		q.Reset = false
		if !reflect.DeepEqual(q, CaptureConfig{}) {
			return fmt.Errorf("capture reset must be the only setting")
		}
		return nil
	}
	if s.StorageFormat != "" && s.StorageFormat != "legacy" && s.StorageFormat != "fev1" {
		return fmt.Errorf("capture storage_format must be legacy or fev1")
	}
	if s.CompressionLevel < 1 || s.CompressionLevel > 3 || s.BlockTargetBytes < 65536 || s.BlockTargetBytes > 4<<20 || s.MaxActiveSessions < 1 || s.MaxActiveSessions > 16 || s.PacketQueuePackets < 1 || s.PacketQueuePackets > 4096 || s.MemoryBudgetBytes < 256<<20 || s.MemoryBudgetBytes > 8<<30 || s.ScratchBudgetBytes < 16<<20 || s.ScratchBudgetBytes > 2<<30 {
		return fmt.Errorf("capture storage setting outside documented bounds")
	}
	min := int64(1 << 20)
	if s.Native() {
		min = 16 << 20
	}
	if c.SegmentMaxBytes != 0 && (c.SegmentMaxBytes < min || c.SegmentMaxBytes > 1<<30) || c.SegmentMaxAgeSeconds < 0 || c.SegmentMaxAgeSeconds > 86400 || c.TrimThresholdBytes < 0 || c.TrimThresholdBytes > 4096 || c.NFLOGGroup < 0 || c.NFLOGGroup > 65535-1023 {
		return fmt.Errorf("capture segment/trim/NFLOG setting outside bounds")
	}
	warn, pause := c.DiskWarnPercent, c.DiskPausePercent
	if warn == 0 {
		warn = 80
	}
	if pause == 0 {
		pause = 90
	}
	if warn < 1 || warn >= pause || pause > 100 {
		return fmt.Errorf("capture disk thresholds require 1 <= warn < pause <= 100")
	}
	if s.Native() && s.Reservation() > s.MemoryBudgetBytes {
		return fmt.Errorf("capture memory budget cannot admit one configured writer")
	}
	return nil
}
