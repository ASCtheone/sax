package api

import (
	"encoding/json"
	"fmt"
	"sort"
)

// parseFilters reads Docker's filters query parameter. Clients send either
// {"key":["v1","v2"]} or the older {"key":{"v1":true}}.
func parseFilters(raw string) (map[string][]string, error) {
	out := map[string][]string{}
	if raw == "" {
		return out, nil
	}
	var generic map[string]json.RawMessage
	if err := json.Unmarshal([]byte(raw), &generic); err != nil {
		return nil, fmt.Errorf("invalid filters: %w", err)
	}
	for k, v := range generic {
		var list []string
		if err := json.Unmarshal(v, &list); err == nil {
			out[k] = list
			continue
		}
		var set map[string]bool
		if err := json.Unmarshal(v, &set); err != nil {
			return nil, fmt.Errorf("invalid filter %q", k)
		}
		for val, on := range set {
			if on {
				list = append(list, val)
			}
		}
		sort.Strings(list)
		out[k] = list
	}
	return out, nil
}
