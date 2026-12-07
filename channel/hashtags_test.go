package channel

import (
	"strings"
	"testing"
	"time"
)

func TestWithTitleTags(t *testing.T) {
	for _, tc := range []struct {
		tags  []string
		title string
		want  string
	}{
		{nil, "", ""},
		{[]string{"a"}, "no tags here", "a"},
		{nil, "goal reached #Lovense #new #18", "lovense new 18"},
		{[]string{"new"}, "#NEW #teen_18 #español, #ñandú!", "new teen_18 español ñandú"},
		{nil, "C# and a#b and # alone and ##double", "double"},
		{nil, "#a #a #A", "a"},
		{[]string{"x"}, "#" + strings.Repeat("z", 41) + " #ok", "x ok"},
	} {
		if got := strings.Join(withTitleTags(tc.tags, tc.title), " "); got != tc.want {
			t.Errorf("%q + %q = %q, want %q", tc.tags, tc.title, got, tc.want)
		}
	}
	base := []string{"a"}
	_ = withTitleTags(base, "#b")
	if len(base) != 1 || cap(base) != 1 {
		t.Fatal("the tags given must not be edited in place")
	}
	var many strings.Builder
	for i := 0; i < 100; i++ {
		many.WriteString(" #t")
		many.WriteString(strings.Repeat("a", i%7+1))
		many.WriteString(strings.Repeat("b", i))
	}
	if n := len(withTitleTags(nil, many.String())); n > maxTitleTags {
		t.Fatalf("%d tags from one title", n)
	}
}

func TestTheCardGetsTheTagsOfTheRoomTitleAndTheOnesOfTheList(t *testing.T) {
	ch := newTestChannel(t, &fakeUI{pushes: map[string]int{}}, time.Second)
	ch.Config.Tags = []string{"new", "latina"}
	ch.RoomTitle = "goal #Lovense #new"
	if got := strings.Join(ch.ExportInfo().Tags, " "); got != "new latina lovense" {
		t.Fatalf("tags %q", got)
	}
	if got := strings.Join(ch.Config.Tags, " "); got != "new latina" {
		t.Fatalf("the saved tags must stay as the site gave them: %q", got)
	}
}
