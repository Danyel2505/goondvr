package main

import (
	"regexp"
	"testing"
)

// The version says both the build ("nolag") and the version of the fork's Release ("community"), in a
// form the pages can put in an address (?v=...) and the Android app can show.
func TestTheVersionNamesTheBuildAndTheCommunityRelease(t *testing.T) {
	if !regexp.MustCompile(`^\d+\.\d+\.\d+-nolag\d+ \(community \d+\.\d+\.\d+\)$`).MatchString(appVersion) {
		t.Fatalf("unexpected version %q", appVersion)
	}
}
