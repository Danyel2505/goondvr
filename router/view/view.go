package view

import (
	"embed"
	"fmt"
	"html/template"
	"io/fs"
	"log"
	"math"

	"github.com/HeapOfChaos/goondvr/entity"
)

//go:embed templates
var FS embed.FS

// InfoTpl is a template for rendering channel information.
var InfoTpl *template.Template

func init() {
	var err error

	InfoTpl, err = template.New("update").Funcs(Funcs).ParseFS(FS, "templates/channel_info.html")
	if err != nil {
		log.Fatalf("failed to parse template: %v", err)
	}
}

// Modes are the layouts of the channel list. Each browser shows one of them and
// is sent the markup of that one only.
var Modes = [...]string{"expanded", "grid", "collapsed"}

// Mode returns s when it names a layout, the default layout otherwise.
func Mode(s string) string {
	for _, m := range Modes {
		if m == s {
			return s
		}
	}
	return Modes[0]
}

// A variant is one way a card can be drawn: a language and a layout. Browsers
// are sent the variant they show, so the server renders only the ones in use.
const NumVariants = len(Langs) * len(Modes)

func Variant(lang, mode string) int {
	l := 0
	for i, name := range Langs {
		if name == Lang(lang) {
			l = i
		}
	}
	m := 0
	for i, name := range Modes {
		if name == Mode(mode) {
			m = i
		}
	}
	return l*len(Modes) + m
}

// VariantParts is the language and layout of variant v.
func VariantParts(v int) (lang, mode string) { return Langs[v/len(Modes)], Modes[v%len(Modes)] }

// Pct shows a fraction as a percentage (0.6 -> 60).
func Pct(f float64) int { return int(math.Round(f * 100)) }

// StaticFS initializes the static file system for serving frontend files.
func StaticFS() (fs.FS, error) {
	frontendFS, err := fs.Sub(FS, "templates")
	if err != nil {
		return nil, fmt.Errorf("failed to initialize static files: %w", err)
	}
	return frontendFS, nil
}

// Funcs are the template functions of every page and card.
var Funcs = template.FuncMap{
	"pct": Pct,
	"t":   T,
	"jsStrings": func(lang string) map[string]string {
		if lang == "es" {
			return esJS
		}
		return map[string]string{}
	},
	// setViewMode returns a copy of the channel that knows the language and layout it is drawn in.
	"setViewMode": func(info any, lang, mode string) any {
		if v, ok := info.(*entity.ChannelInfo); ok {
			cp := *v
			cp.Lang, cp.ViewMode = Lang(lang), Mode(mode)
			return &cp
		}
		return info
	},
}
