package chaturbate

import (
	"encoding/json"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
)

// secretish keys are never shown: the answer of a logged-in session can carry the viewer's own data.
var secretish = regexp.MustCompile(`(?i)token|auth|csrf|session|cookie|password|viewer|balance|email|hash|signature|secret|key|user`)

// aboutAir are the fields that say whether the room is on the air and why not (the answer has
// dozens more about the broadcaster, tips and apps that explain nothing here).
var aboutAir = regexp.MustCompile(`(?i)status|hls|code|live|online|offline|private|show|block|ban|geo|country|region|users|viewers|away|hidden|password|age_verif|restrict|stream|edge`)

// hlsBrief says where a video address points (the server and the names of its query, never the
// values), for the log file: what the video server refuses may depend on it.
func hlsBrief(hls string) string {
	u, err := url.Parse(hls)
	if err != nil || hls == "" {
		return ""
	}
	keys := make([]string, 0, len(u.Query()))
	for k := range u.Query() {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return fmt.Sprintf(" hls_host=%s hls_query=%v", u.Host, keys)
}

// roomLine is the line of the log file for an answer of the room API: short when the room is on
// the air or plainly offline, with the explanation (roomDetail) for anything else.
func roomLine(status string, hls bool, body string) string {
	if hls || status == "public" || status == "offline" {
		return fmt.Sprintf("room_status=%q hls=%v", status, hls)
	}
	return roomDetail(body)
}

// roomDetail is a short one-line view of what the room API answered: the fields that tell why
// the room is not on the air, the decisive ones first (the plain values only, no addresses and
// nothing that looks private), so that a channel that counts as private or offline while it can
// be watched in the browser can be explained from the log. It never fails: an answer that is not
// JSON is shown as its first characters.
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
	first := map[string]int{"room_status": 0, "hls_source": 1, "code": 2}
	rank := func(k string) int {
		if r, ok := first[k]; ok {
			return r
		}
		return 3
	}
	sort.SliceStable(keys, func(i, j int) bool { return rank(keys[i]) < rank(keys[j]) })
	var parts []string
	for _, k := range keys {
		_, decisive := first[k]
		if !decisive && (!aboutAir.MatchString(k) || secretish.MatchString(k) && !strings.HasPrefix(k, "num_")) {
			continue
		}
		switch v := m[k].(type) {
		case string:
			if strings.Contains(v, "://") {
				v = "<url>"
			} else if len(v) > 30 {
				v = v[:30] + "…"
			}
			parts = append(parts, fmt.Sprintf("%s=%q", k, v))
		case float64, bool:
			parts = append(parts, fmt.Sprintf("%s=%v", k, v))
		case nil:
			parts = append(parts, k+"=null")
		}
	}
	s := strings.Join(parts, " ")
	if len(s) > 500 {
		s = s[:500] + "…"
	}
	return fmt.Sprintf("%s (+%d more fields not shown)", s, len(m)-len(parts))
}
