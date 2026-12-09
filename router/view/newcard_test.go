package view

import (
	"os"
	"strings"
	"testing"
)

// A card is only updated while the IntersectionObserver says it is near the screen, and that
// observer only knew the cards of the first page load: a channel added without reloading stayed
// frozen (black preview, no state, Pause/Resume without effect). This keeps the page watching it.
func TestAChannelAddedWithoutReloadingIsObservedForUpdates(t *testing.T) {
	src, err := os.ReadFile("templates/index.html")
	if err != nil {
		t.Fatal(err)
	}
	page := string(src)
	body := func(fn string) string {
		i := strings.Index(page, "function "+fn+"(")
		if i < 0 {
			t.Fatalf("function %s not found", fn)
		}
		j := strings.Index(page[i+1:], "\n            function ")
		if j < 0 {
			j = strings.Index(page[i+1:], "\n            async function ")
		}
		if j < 0 {
			t.Fatalf("end of %s not found", fn)
		}
		return page[i : i+1+j]
	}
	if !strings.Contains(body("showBox"), "cardObserver.observe(") {
		t.Error("showBox must observe the [sse-swap] elements of the new card")
	}
	if !strings.Contains(body("dropBox"), "cardObserver.unobserve(") {
		t.Error("dropBox must stop observing the cards it removes")
	}
}

// The order inside each group can be switched between name and last connection: every card carries
// when it was last seen, the page has the selector, and the dynamic updates keep that value fresh.
func TestTheOrderInsideEachGroupCanBeChosen(t *testing.T) {
	src, err := os.ReadFile("templates/index.html")
	if err != nil {
		t.Fatal(err)
	}
	meta, err := os.ReadFile("templates/channel_info.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`id="sort-select"`, `data-seen="{{ .LastSeenUnix }}"`, `SEEN_RE`, `'dvr-sort'`} {
		if !strings.Contains(string(src), want) {
			t.Errorf("index.html lacks %s", want)
		}
	}
	if !strings.Contains(string(meta), `data-seen="{{ .LastSeenUnix }}"`) {
		t.Error("card_meta must refresh data-seen, or the order by last seen goes stale")
	}
}

// The card shows one picture, chosen by itself (live preview while on air, the profile picture otherwise):
// no buttons to switch, so no second download for the same card.
func TestACardShowsOnePictureChosenByItself(t *testing.T) {
	for _, f := range []string{"templates/index.html", "templates/channel_info.html"} {
		src, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(string(src), "img-sw-btn") {
			t.Errorf("%s still has the buttons that switch the picture", f)
		}
	}
}
