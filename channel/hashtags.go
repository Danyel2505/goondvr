package channel

import (
	"strings"
	"unicode"
)

const (
	maxTitleTags   = 20
	maxTitleTagLen = 40
)

// withTitleTags adds to tags the #hashtags found in the room title (lower case, without the
// "#"), the way broadcasters write them on the third line of the room: "goal #lovense #new".
// It reads only the title already at hand, so it costs no request; most titles have no "#"
// and then tags comes back as it is. It never edits tags in place.
func withTitleTags(tags []string, title string) []string {
	if strings.IndexByte(title, '#') < 0 {
		return tags
	}
	out := tags
	copied := false
	runes := []rune(title)
	for i := 0; i < len(runes) && len(out) < len(tags)+maxTitleTags; i++ {
		if runes[i] != '#' || (i > 0 && isTagRune(runes[i-1])) { // "c#" or "a#b" is not a tag
			continue
		}
		j := i + 1
		for j < len(runes) && isTagRune(runes[j]) {
			j++
		}
		if j == i+1 || j-i-1 > maxTitleTagLen {
			i = j - 1
			continue
		}
		tag := strings.ToLower(string(runes[i+1 : j]))
		i = j - 1
		dup := false
		for _, t := range out {
			if t == tag {
				dup = true
				break
			}
		}
		if dup {
			continue
		}
		if !copied {
			out = append(make([]string, 0, len(tags)+4), tags...)
			copied = true
		}
		out = append(out, tag)
	}
	return out
}

func isTagRune(r rune) bool { return r == '_' || unicode.IsLetter(r) || unicode.IsDigit(r) }
