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

	InfoTpl, err = template.New("update").Funcs(template.FuncMap{
		"pct": Pct,
		"setViewMode": func(info any, mode string) any {
			if v, ok := info.(*entity.ChannelInfo); ok {
				cp := *v
				cp.ViewMode = mode
				return &cp
			}
			return info
		},
	}).ParseFS(FS, "templates/channel_info.html")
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
