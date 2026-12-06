package chaturbate

import (
	"bytes"
	"encoding/binary"
	"slices"
	"testing"

	"github.com/HeapOfChaos/goondvr/entity"
	"github.com/HeapOfChaos/goondvr/internal"
	"github.com/HeapOfChaos/goondvr/server"
)

func testBox(typ string, content ...[]byte) []byte {
	body := bytes.Join(content, nil)
	b := make([]byte, 8, 8+len(body))
	binary.BigEndian.PutUint32(b, uint32(8+len(body)))
	copy(b[4:], typ)
	return append(b, body...)
}

// segFixture is a CMAF segment of one track: sidx + moof(traf(tfhd, tfdt)) + mdat.
func segFixture(trackID uint32, tfdt uint64, payload int) []byte {
	sidx := testBox("sidx", be32(0), be32(trackID), make([]byte, 8))
	tfhd := testBox("tfhd", be32(0), be32(trackID))
	tfdtBox := testBox("tfdt", []byte{1, 0, 0, 0}, be64(tfdt))
	moof := testBox("moof", testBox("mfhd", make([]byte, 8)), testBox("traf", tfhd, tfdtBox))
	data := bytes.Repeat([]byte{byte(trackID), 0x55, 0xaa}, payload/3+1)[:payload]
	return slices.Concat(sidx, moof, testBox("mdat", data))
}

func useMethod(t testing.TB, method string) {
	t.Helper()
	old := server.Config
	server.Config = &entity.Config{RecordMethod: method}
	t.Cleanup(func() { server.Config = old })
}

// The optimized method must write exactly the bytes of the classic one, with or without
// audio, with or without a shift, also when the buffers of the pool are reused.
func TestOptimizedMuxedChunkIsByteForByteTheClassicOne(t *testing.T) {
	video := func() []byte { return segFixture(1, 90_000_000, 5000) }
	audio := func() []byte { return segFixture(1, 48_000_000, 700) } // the audio comes with track 1 and is renumbered
	cases := []struct {
		name           string
		v, a           func() []byte
		vShift, aShift uint64
	}{
		{"video and audio, shifted", video, audio, 89_000_000, 47_000_000},
		{"video and audio, no shift", video, audio, 0, 0},
		{"video only", video, nil, 89_000_000, 0},
		{"audio only", nil, audio, 0, 47_000_000},
		{"nothing", nil, nil, 0, 0},
		{"empty buffers", func() []byte { return []byte{} }, func() []byte { return []byte{} }, 1, 1},
	}
	run := func(method string, c int) (chunk []byte, calls int) {
		useMethod(t, method)
		var v, a []byte
		if cases[c].v != nil {
			v = cases[c].v()
		}
		if cases[c].a != nil {
			a = cases[c].a()
		}
		before := slices.Clone(v)
		err := writeMuxed(func(b []byte, d float64) error {
			calls++
			chunk = slices.Clone(b) // the handler copies what it keeps
			if d != 1.5 {
				t.Errorf("duration %v", d)
			}
			return nil
		}, v, a, cases[c].vShift, cases[c].aShift, 1.5)
		if err != nil {
			t.Fatal(err)
		}
		if method == entity.RecordClassic && !bytes.Equal(before, v) {
			t.Fatal("the classic method must leave its input alone")
		}
		return chunk, calls
	}
	for round := 0; round < 3; round++ { // the pool hands the same buffers back
		for i, c := range cases {
			want, wantCalls := run(entity.RecordClassic, i)
			got, gotCalls := run(entity.RecordOptimized, i)
			if gotCalls != wantCalls || !bytes.Equal(got, want) {
				t.Fatalf("round %d, %s: %d bytes in %d calls, want %d in %d", round, c.name, len(got), gotCalls, len(want), wantCalls)
			}
		}
	}
}

func TestInPlaceHelpersMatchTheCopyingOnes(t *testing.T) {
	src := segFixture(1, 777_000, 3000)
	if got, want := rewriteAudioMoofTrackIDInPlace(slices.Clone(src)), rewriteAudioMoofTrackID(src); !bytes.Equal(got, want) {
		t.Fatal("rewriteAudioMoofTrackIDInPlace differs")
	}
	if got, want := shiftSegmentTfdtInPlace(slices.Clone(src), 1, 700_000), shiftSegmentTfdt(src, 1, 700_000); !bytes.Equal(got, want) {
		t.Fatal("shiftSegmentTfdtInPlace differs")
	}
	if got, want := shiftSegmentAllTracksInPlace(slices.Clone(src), map[uint32]uint64{1: 700_000}), shiftSegmentAllTracks(src, map[uint32]uint64{1: 700_000}); !bytes.Equal(got, want) {
		t.Fatal("shiftSegmentAllTracksInPlace differs")
	}
	if tf, ok := extractMoofFirstTfdt(shiftSegmentTfdtInPlace(slices.Clone(src), 1, 700_000)); !ok || tf != 77_000 {
		t.Fatalf("the shift did not move the decode time: %d %v", tf, ok)
	}
}

// BenchmarkMuxedSegment is one segment time of a 1080p channel (700 KB of video, 30 KB of
// audio) from the arrival of the bytes to the chunk the recording writes.
func BenchmarkMuxedSegment(b *testing.B) {
	video, audio := segFixture(1, 90_000_000, 700<<10), segFixture(1, 48_000_000, 30<<10)
	sink := func([]byte, float64) error { return nil }
	for _, method := range []string{entity.RecordClassic, entity.RecordOptimized} {
		b.Run(method, func(b *testing.B) {
			useMethod(b, method)
			b.ReportAllocs()
			b.SetBytes(int64(len(video) + len(audio)))
			for i := 0; i < b.N; i++ {
				var v, a []byte
				if method == entity.RecordOptimized { // read into pooled buffers
					v, a = append(internal.SegBuf(len(video)), video...), append(internal.SegBuf(len(audio)), audio...)
				} else {
					v, a = slices.Clone(video), slices.Clone(audio)
				}
				if err := writeMuxed(sink, v, a, 89_000_000, 47_000_000, 1); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
