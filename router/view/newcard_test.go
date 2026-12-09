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
