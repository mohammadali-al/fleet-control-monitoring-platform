package panel

import (
	"sort"

	"github.com/mohammadali-al/fleet-control-monitoring-platform/internal/fleet"
)

func init() { registerLiveStream(machineLiveStream) }

func machineLiveStream(s *server) liveStream {
	return liveStream{
		name: "machines",
		dirty: func(_ string, kind, key string) (string, bool) {
			return key, kind == fleet.EventMachine || kind == fleet.EventMachineRemoved
		},
		load: func(_ string, keys []string) (map[string]any, error) {
			rows := make(map[string]any)
			if keys == nil {
				for _, row := range s.be.Machines() {
					rows[row.ID] = row
				}
			} else {
				for _, key := range keys {
					if row, ok := s.be.Machine(key); ok {
						rows[key] = row
					}
				}
			}
			return rows, nil
		},
		metadata: func(rows map[string]liveItem) (any, error) {
			items := make([]fleet.MachineInfo, 0, len(rows))
			for _, row := range rows {
				items = append(items, row.model.(fleet.MachineInfo))
			}
			sort.Slice(items, func(i, j int) bool { return items[i].ID < items[j].ID })
			return machinesMeta{Summary: fleet.Summarize(items), ServerVersion: s.serverVersion()}, nil
		},
	}
}
