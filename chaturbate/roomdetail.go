package chaturbate

import (
	"encoding/json"
	"fmt"
	"regexp"
	"sort"
	"strings"
)

// secretish keys are never shown: the answer of a logged-in session can carry the viewer's own data.
var secretish = regexp.MustCompile(`(?i)token|auth|csrf|session|cookie|password|viewer|balance|email|hash|signature|secret|key|user`)

// roomDetail is a short one-line view of what the room API answered (the plain values only, no
// addresses and nothing that looks private), so that a channel that counts as private or offline
// while it can be watched in the browser can be explained from the log. It never fails: an answer
// that is not JSON is shown as its first characters.
func roomDetail(body string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(body), &m); err != nil {
		s := strings.Join(strings.Fields(body), " ")
		if len(s) > 80 {
			s = s[:80] + "…"
		}
		return fmt.Sprintf("the answer was not JSON: %q", s)
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		if k == "room_status" || strings.HasPrefix(k, "num_") || !secretish.MatchString(k) {
			switch v := m[k].(type) {
			case string:
				if strings.Contains(v, "://") {
					v = "<url>"
				} else if len(v) > 30 {
					v = v[:30] + "…"
				}
				if v != "" {
					parts = append(parts, fmt.Sprintf("%s=%q", k, v))
				} else {
					parts = append(parts, k+`=""`)
				}
			case float64, bool:
				parts = append(parts, fmt.Sprintf("%s=%v", k, v))
			}
		}
	}
	s := strings.Join(parts, " ")
	if len(s) > 400 {
		s = s[:400] + "…"
	}
	return s
}
