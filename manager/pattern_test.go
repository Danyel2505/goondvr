package manager

import (
	"fmt"
	"testing"

	"github.com/HeapOfChaos/goondvr/entity"
)

// Loading N channels compared every one with the ones before it, parsing the file
// name template of both each time: 300 channels meant 90,000 parses and half a
// gigabyte of garbage at start-up, and the cost grows with the square of N.
func TestPatternSamplesDoNotParseTheTemplateEveryTime(t *testing.T) {
	conf := &entity.ChannelConfig{Username: "alice", Site: "chaturbate", Pattern: "videos/{{.Username}}_{{.Year}}-{{.Month}}-{{.Day}}_{{.Hour}}-{{.Minute}}-{{.Second}}"}
	want, err := renderPatternSample(conf)
	if err != nil {
		t.Fatal(err)
	}
	if allocs := testing.AllocsPerRun(50, func() { _, _ = renderPatternSample(conf) }); allocs > 45 {
		t.Fatalf("a sample made %.0f allocations: the template is parsed every time", allocs)
	}
	if got, _ := renderPatternSample(conf); got != want {
		t.Fatalf("the sample changed: %q vs %q", got, want)
	}
	if _, err := renderPatternSample(&entity.ChannelConfig{Username: "bob", Site: "chaturbate", Pattern: "{{.Nope"}); err == nil {
		t.Fatal("a pattern that does not parse must still be an error")
	}
	if _, err := renderPatternSample(&entity.ChannelConfig{Username: "bob", Site: "chaturbate", Pattern: "{{.Nope"}); err == nil {
		t.Fatal("...every time")
	}
}

func BenchmarkLoadConflictChecks300(b *testing.B) {
	var cfgs []*entity.ChannelConfig
	for i := 0; i < 300; i++ {
		cfgs = append(cfgs, &entity.ChannelConfig{Username: fmt.Sprintf("u%d", i), Site: "chaturbate",
			Pattern: "videos/{{.Username}}_{{.Year}}-{{.Month}}-{{.Day}}_{{.Hour}}-{{.Minute}}-{{.Second}}"})
	}
	b.ReportAllocs()
	for i := 0; i < b.N; i++ {
		for j, c := range cfgs {
			if err := detectPatternConflict(c, cfgs[:j]); err != nil {
				b.Fatal(err)
			}
		}
	}
}
