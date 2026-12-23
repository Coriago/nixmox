package catalog

import (
	"encoding/json"

	"nixmox/internal/records"
)

// clone copies a configuration, so that editing collected values never touches
// the version it came from.
func clone(in records.Configuration) records.Configuration {
	raw, _ := json.Marshal(in)
	var out records.Configuration
	_ = json.Unmarshal(raw, &out)
	return out
}
