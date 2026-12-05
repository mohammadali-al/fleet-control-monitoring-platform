package config

import "testing"

func TestNativeConfigValidationAndSelectors(t *testing.T) {
	good := CaptureConfig{StorageConfig: StorageConfig{StorageFormat: "fev1"}}
	if e := good.Validate(); e != nil {
		t.Fatal(e)
	}
	s := good.StorageConfig.Defaults()
	if s.CompressionLevel != 1 || s.BlockTargetBytes != 1048576 || s.PacketQueuePackets != 256 || s.MemoryBudgetBytes != 1<<30 {
		t.Fatal(s)
	}
	tests := []CaptureConfig{{StorageConfig: StorageConfig{StorageFormat: "unknown"}}, {StorageConfig: StorageConfig{CompressionLevel: 4}}, {StorageConfig: StorageConfig{BlockTargetBytes: 65535}}, {StorageConfig: StorageConfig{PacketQueuePackets: 4097}}, {StorageConfig: StorageConfig{MemoryBudgetBytes: 1}}, {StorageConfig: StorageConfig{ScratchBudgetBytes: 1}}, {StorageConfig: StorageConfig{MaxActiveSessions: 17}}, {StorageConfig: StorageConfig{StorageFormat: "fev1"}, SegmentMaxBytes: 1 << 20}, {StorageConfig: StorageConfig{Reset: true, Disabled: true}}, {NFLOGGroup: 65535}, {DiskWarnPercent: 95, DiskPausePercent: 90}}
	for _, c := range tests {
		if c.Validate() == nil {
			t.Errorf("invalid config accepted %+v", c)
		}
	}
	if e := (CaptureConfig{SegmentMaxBytes: 1 << 20}).Validate(); e != nil {
		t.Fatal("legacy budget changed", e)
	}
	for _, c := range []CaptureConfig{{StorageConfig: StorageConfig{StorageFormat: "legacy"}}, {StorageConfig: StorageConfig{Disabled: true}}, {StorageConfig: StorageConfig{Reset: true}}, {StorageConfig: StorageConfig{CompressionLevel: 1}}, {StorageConfig: StorageConfig{PacketQueuePackets: 1}}, {StorageConfig: StorageConfig{ScratchBudgetBytes: 16 << 20}}} {
		if c.IsZero() {
			t.Fatal("explicit storage setting lost")
		}
	}
}
