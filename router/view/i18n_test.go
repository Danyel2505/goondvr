package view

import (
	"regexp"
	"strconv"
	"strings"
	"testing"
)

func TestLangChoice(t *testing.T) {
	for in, want := range map[string]string{"es": "es", "es-MX": "es", "ES-419": "es", "en": "en", "en-US": "en", "": "en", "fr": "en", "essay": "en"} {
		if got := Lang(in); got != want {
			t.Errorf("Lang(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"es-MX,es;q=0.9,en;q=0.8": "es", "en-US,en;q=0.9,es;q=0.8": "en", "": "en", "es": "es"} {
		if got := LangFromAccept(in); got != want {
			t.Errorf("LangFromAccept(%q) = %q, want %q", in, got, want)
		}
	}
	if Variant("es", "grid") != 4 || Variant("en", "collapsed") != 2 || Variant("", "nonsense") != 0 {
		t.Error("variant numbers")
	}
	for v := 0; v < NumVariants; v++ {
		l, m := VariantParts(v)
		if Variant(l, m) != v {
			t.Errorf("variant %d does not round-trip: %s %s", v, l, m)
		}
	}
}

func TestTranslateFallsBackToEnglish(t *testing.T) {
	if T("es", "Delete") != "Eliminar" || T("en", "Delete") != "Delete" || T("es", "a phrase nobody translated") != "a phrase nobody translated" {
		t.Fatal("T")
	}
}

// Every phrase written in a template is translated, and the dictionary has nothing left over.
func TestEverySpanishPhraseIsUsedAndEveryPhraseHasOne(t *testing.T) {
	used := map[string]bool{}
	call := regexp.MustCompile(`\{\{ t \$\.Lang ("(?:[^"\\]|\\.)*") \}\}`)
	for _, f := range []string{"templates/index.html", "templates/channel_info.html"} {
		src, err := FS.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for _, m := range call.FindAllStringSubmatch(string(src), -1) {
			key, err := strconv.Unquote(m[1])
			if err != nil {
				t.Fatalf("%s: %s: %v", f, m[1], err)
			}
			used[key] = true
			if _, ok := esText[key]; !ok {
				t.Errorf("%s: no Spanish for %q", f, key)
			}
		}
	}
	for key := range esText {
		if !used[key] {
			t.Errorf("Spanish phrase not used by any template: %q", key)
		}
	}

	// the page's scripts: T('...') calls and the JS dictionary
	src, _ := FS.ReadFile("templates/index.html")
	js := string(src)
	jsUsed := map[string]bool{}
	for _, m := range regexp.MustCompile(`\bT\('((?:[^'\\]|\\.)*)'`).FindAllStringSubmatch(js, -1) {
		key := strings.NewReplacer(`\'`, `'`, `·`, `·`).Replace(m[1])
		jsUsed[key] = true
		if _, ok := esJS[key]; !ok {
			t.Errorf("no Spanish for the script phrase %q", key)
		}
	}
	for _, key := range []string{"Recording", "On air · not recording", "Offline · still trying", "Offline · paused"} { // SECTION_TITLES
		jsUsed[key] = true
	}
	for key := range esJS {
		if !jsUsed[key] {
			t.Errorf("Spanish script phrase not used: %q", key)
		}
	}
	// the arguments {0}, {1}... must survive the translation
	for key, es := range esJS {
		for _, n := range []string{"{0}", "{1}", "{2}", "{3}"} {
			if strings.Contains(key, n) != strings.Contains(es, n) {
				t.Errorf("%q and its translation do not use %s the same way", key, n)
			}
		}
	}
}
