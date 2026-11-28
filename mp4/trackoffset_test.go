package mp4_test

import (
	"bytes"
	"os"
	"testing"

	"github.com/Eyevinn/mp4ff/bits"
	"github.com/Eyevinn/mp4ff/mp4"
)

// twoTrackInit builds an init segment with a video track of timescale 1000 and an audio track of
// timescale 48000, the timescales of the 50 ms acceptance case.
func twoTrackInit(t *testing.T) *mp4.InitSegment {
	t.Helper()
	init := mp4.CreateEmptyInit()
	videoTrak := init.AddEmptyTrack(1000, "video", "und")
	videoTrak.Tkhd.TrackID = 1
	audioTrak := init.AddEmptyTrack(48000, "audio", "und")
	audioTrak.Tkhd.TrackID = 2
	for _, trex := range init.Moov.Mvex.Trexs {
		switch trex.TrackID {
		case 1:
			trex.DefaultSampleDuration = 1000
		case 2:
			trex.DefaultSampleDuration = 1024
		}
	}
	return init
}

// addTrackSample adds one sample with its sample data to the traf of trackID in frag.
func addTrackSample(frag *mp4.Fragment, trackID uint32, decodeTime uint64, dur uint32, cto int32, data byte) {
	s := mp4.FullSample{
		Sample:     mp4.Sample{Flags: mp4.SyncSampleFlags, Dur: dur, Size: 1, CompositionTimeOffset: cto},
		DecodeTime: decodeTime,
		Data:       []byte{data},
	}
	if err := frag.AddFullSampleToTrack(s, trackID); err != nil {
		panic(err)
	}
}

// encodeDecodeFile encodes init and every segment and decodes the bytes back, so the report is exercised on
// decoded boxes through both decode paths.
func encodeDecodeFile(t *testing.T, init *mp4.InitSegment, segs []*mp4.MediaSegment, useSR bool) *mp4.File {
	t.Helper()
	var buf bytes.Buffer
	if err := init.Encode(&buf); err != nil {
		t.Fatal(err)
	}
	for _, seg := range segs {
		if err := seg.Encode(&buf); err != nil {
			t.Fatal(err)
		}
	}
	var f *mp4.File
	var err error
	if useSR {
		f, err = mp4.DecodeFileSR(bits.NewFixedSliceReader(buf.Bytes()))
	} else {
		f, err = mp4.DecodeFile(bytes.NewReader(buf.Bytes()))
	}
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// TestTrackOffset50ms is the acceptance case: video PTS 1000/1000 s and audio PTS 50400/48000 s give an
// audio-minus-video first-sample offset of +50 ms, for both decode paths.
func TestTrackOffset50ms(t *testing.T) {
	for _, useSR := range []bool{false, true} {
		t.Run(map[bool]string{false: "DecodeFile", true: "DecodeFileSR"}[useSR], func(t *testing.T) {
			init := twoTrackInit(t)
			frag, err := mp4.CreateMultiTrackFragment(1, []uint32{1, 2})
			if err != nil {
				t.Fatal(err)
			}
			// Video first sample: decode time 1000 in a 1000 tick/s timescale, so PTS 1.000 s.
			addTrackSample(frag, 1, 1000, 1000, 0, 1)
			addTrackSample(frag, 1, 2000, 1000, 0, 2)
			// Audio first sample: decode time 50400 in a 48000 tick/s timescale, so PTS 1.050 s.
			addTrackSample(frag, 2, 50400, 1024, 0, 3)
			addTrackSample(frag, 2, 51424, 1024, 0, 4)
			seg := mp4.NewMediaSegmentWithoutStyp()
			seg.AddFragment(frag)

			f := encodeDecodeFile(t, init, []*mp4.MediaSegment{seg}, useSR)
			report, err := f.TrackOffsetReport(1, 2)
			if err != nil {
				t.Fatal(err)
			}
			if len(report.Fragments) != 1 {
				t.Fatalf("got %d fragment entries, want 1", len(report.Fragments))
			}
			entry := report.Fragments[0]
			if !entry.Present {
				t.Fatal("both tracks present, entry should be present")
			}
			if got := entry.Start.Milliseconds(); got != 50 {
				t.Errorf("start offset = %d ms, want +50 ms", got)
			}
			if num, den := entry.Start.SecondsNum(); num != 1 || den != 20 {
				t.Errorf("exact start offset = %d/%d s, want 1/20 s", num, den)
			}
			// End: audio 52448/48000 = 1.092666... s, video 3000/1000 = 3 s => -1907.333... ms.
			if got := entry.End.Milliseconds(); got != -1907 {
				t.Errorf("end offset = %d ms, want -1907 ms", got)
			}
			if entry.Video.FirstDecodeTime != 1000 || entry.Audio.FirstDecodeTime != 50400 {
				t.Errorf("decode times video=%d audio=%d", entry.Video.FirstDecodeTime, entry.Audio.FirstDecodeTime)
			}
		})
	}
}

// TestTrackOffsetBFrames checks that composition offsets reorder the first presentable sample without
// changing the decode-time base: the earliest PTS is min(DTS+CTO), not the DTS of the first trun sample.
func TestTrackOffsetBFrames(t *testing.T) {
	init := twoTrackInit(t)
	frag, err := mp4.CreateMultiTrackFragment(1, []uint32{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	// Decode order 0, 1, 2 but presentation order 1, 0, 2: first presentable sample has PTS 0.
	addTrackSample(frag, 1, 1000, 1000, 1000, 1)
	addTrackSample(frag, 1, 2000, 1000, -1000, 2)
	addTrackSample(frag, 1, 3000, 1000, 1000, 3)
	addTrackSample(frag, 2, 48000, 1024, 0, 4)
	addTrackSample(frag, 2, 49024, 1024, 0, 5)
	seg := mp4.NewMediaSegmentWithoutStyp()
	seg.AddFragment(frag)

	f := encodeDecodeFile(t, init, []*mp4.MediaSegment{seg}, true)
	report, err := f.TrackOffsetReport(1, 2)
	if err != nil {
		t.Fatal(err)
	}
	video := report.Fragments[0].Video
	// PTS of samples: 2000, 1000, 4000. Earliest is 1000 ticks = 1 s.
	if got := video.FirstPresentable.SecondsFloat(); got != 1.0 {
		t.Errorf("first presentable = %v s, want 1 s", got)
	}
	// End = max(DTS+dur+CTO) = 3000+1000+1000 = 5000 ticks = 5 s.
	if got := video.End.SecondsFloat(); got != 5.0 {
		t.Errorf("end = %v s, want 5 s", got)
	}
	if video.FirstDecodeTime != 1000 {
		t.Errorf("first decode time = %d, want 1000", video.FirstDecodeTime)
	}
	// Audio starts at 48000/48000 = 1 s, so the start offset is zero even though the first decoded video
	// sample presents at 2 s.
	if got := report.Fragments[0].Start.Milliseconds(); got != 0 {
		t.Errorf("start offset = %d ms, want 0", got)
	}
}

// TestTrackOffsetMissingTfdt checks the TfdtMissing flag and a zero decode-time base for a traf without tfdt.
func TestTrackOffsetMissingTfdt(t *testing.T) {
	init := twoTrackInit(t)
	frag, err := mp4.CreateMultiTrackFragment(1, []uint32{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	addTrackSample(frag, 1, 1000, 1000, 0, 1)
	addTrackSample(frag, 2, 48000, 1024, 0, 2)
	// Drop the audio tfdt: its base decode time becomes zero relative to the fragment start. The box must
	// be removed from both the link and the children slice, since Encode writes the children.
	audioTraf := frag.Moof.Trafs[1]
	audioTraf.Tfdt = nil
	children := audioTraf.Children[:0]
	for _, c := range audioTraf.Children {
		if c.Type() != "tfdt" {
			children = append(children, c)
		}
	}
	audioTraf.Children = children
	seg := mp4.NewMediaSegmentWithoutStyp()
	seg.AddFragment(frag)

	f := encodeDecodeFile(t, init, []*mp4.MediaSegment{seg}, true)
	report, err := f.TrackOffsetReport(1, 2)
	if err != nil {
		t.Fatal(err)
	}
	audio := report.Fragments[0].Audio
	if !audio.Has(mp4.TfdtMissing) {
		t.Error("audio timing should carry TfdtMissing")
	}
	if audio.FirstDecodeTime != 0 {
		t.Errorf("audio first decode time = %d, want 0", audio.FirstDecodeTime)
	}
	// Audio PTS is now 0, video PTS 1 s => offset -1000 ms.
	if got := report.Fragments[0].Start.Milliseconds(); got != -1000 {
		t.Errorf("start offset = %d ms, want -1000 ms", got)
	}
}

// TestTrackOffsetFragmentContinuity checks a gap, a 32-bit tfdt wraparound and a clean continuation.
func TestTrackOffsetFragmentContinuity(t *testing.T) {
	init := twoTrackInit(t)
	mkFrag := func(seqNr uint32, videoBase, audioBase uint64) *mp4.Fragment {
		frag, err := mp4.CreateMultiTrackFragment(seqNr, []uint32{1, 2})
		if err != nil {
			t.Fatal(err)
		}
		addTrackSample(frag, 1, videoBase, 1000, 0, byte(seqNr))
		addTrackSample(frag, 2, audioBase, 1024, 0, byte(seqNr+100))
		return frag
	}
	frag1 := mkFrag(1, 1000, 50400) // video ends 2000, audio ends 51424
	// Fragment 2 with a video gap (base 5000 instead of 2000) but audio continuous.
	frag2 := mkFrag(2, 5000, 51424)
	seg := mp4.NewMediaSegmentWithoutStyp()
	seg.AddFragment(frag1)
	seg.AddFragment(frag2)

	f := encodeDecodeFile(t, init, []*mp4.MediaSegment{seg}, true)
	report, err := f.TrackOffsetReport(1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Fragments) != 2 {
		t.Fatalf("got %d entries, want 2", len(report.Fragments))
	}
	if !report.Fragments[1].Video.Has(mp4.Discontinuous) {
		t.Error("fragment 2 video should be discontinuous")
	}
	if report.Fragments[1].Audio.Has(mp4.Discontinuous) {
		t.Error("fragment 2 audio should be continuous")
	}

	// Wraparound: a version-0 tfdt just below 2^32 is followed by one that stores only the wrapped low
	// 32 bits, as a muxer that keeps 32-bit tfdt boxes would write.
	wrapInit := twoTrackInit(t)
	wrapFrag1, err := mp4.CreateMultiTrackFragment(1, []uint32{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	const wrapPoint = uint64(1<<32 - 500)
	addTrackSample(wrapFrag1, 1, wrapPoint, 1000, 0, 1)
	addTrackSample(wrapFrag1, 2, wrapPoint, 1024, 0, 2)
	wrapFrag2, err := mp4.CreateMultiTrackFragment(2, []uint32{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	addTrackSample(wrapFrag2, 1, wrapPoint+1000, 1000, 0, 3)
	addTrackSample(wrapFrag2, 2, wrapPoint+1024, 1024, 0, 4)
	// Force version-0 tfdt boxes holding the wrapped low 32 bits.
	wrapFrag2.Moof.Trafs[0].Tfdt.SetBaseMediaDecodeTime((wrapPoint + 1000) % (1 << 32))
	wrapFrag2.Moof.Trafs[0].Tfdt.Version = 0
	wrapFrag2.Moof.Trafs[1].Tfdt.SetBaseMediaDecodeTime((wrapPoint + 1024) % (1 << 32))
	wrapFrag2.Moof.Trafs[1].Tfdt.Version = 0
	wrapSeg := mp4.NewMediaSegmentWithoutStyp()
	wrapSeg.AddFragment(wrapFrag1)
	wrapSeg.AddFragment(wrapFrag2)
	wrapFile := encodeDecodeFile(t, wrapInit, []*mp4.MediaSegment{wrapSeg}, true)
	wrapReport, err := wrapFile.TrackOffsetReport(1, 2)
	if err != nil {
		t.Fatal(err)
	}
	second := wrapReport.Fragments[1]
	if !second.Video.Has(mp4.TfdtWrapped) || !second.Audio.Has(mp4.TfdtWrapped) {
		t.Errorf("wraparound flags video=%v audio=%v, both should be TfdtWrapped",
			second.Video.Flags, second.Audio.Flags)
	}
	if second.Video.Has(mp4.Discontinuous) {
		t.Error("a wraparound must not be marked discontinuous")
	}
}

// TestTrackOffsetMissingAndEmptyTrack checks a fragment that one track omits and a fragment with an empty
// trun: the entry is not present for offset calculation but carries the right flags.
func TestTrackOffsetMissingAndEmptyTrack(t *testing.T) {
	init := twoTrackInit(t)
	// Fragment 1: both tracks.
	frag1, err := mp4.CreateMultiTrackFragment(1, []uint32{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	addTrackSample(frag1, 1, 1000, 1000, 0, 1)
	addTrackSample(frag1, 2, 50400, 1024, 0, 2)
	// Fragment 2: video only, built as a single-track fragment.
	frag2, err := mp4.CreateFragment(2, 1)
	if err != nil {
		t.Fatal(err)
	}
	addTrackSample(frag2, 1, 2000, 1000, 0, 3)
	// Fragment 3: audio traf present but its trun has no samples.
	frag3, err := mp4.CreateMultiTrackFragment(3, []uint32{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	addTrackSample(frag3, 1, 3000, 1000, 0, 4)
	seg := mp4.NewMediaSegmentWithoutStyp()
	seg.AddFragment(frag1)
	seg.AddFragment(frag2)
	seg.AddFragment(frag3)

	f := encodeDecodeFile(t, init, []*mp4.MediaSegment{seg}, true)
	report, err := f.TrackOffsetReport(1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Fragments) != 3 {
		t.Fatalf("got %d entries, want 3", len(report.Fragments))
	}
	if report.Fragments[0].Present != true {
		t.Error("fragment 1 should be present")
	}
	if report.Fragments[1].Present {
		t.Error("fragment 2 has no audio and must not be present")
	}
	if !report.Fragments[1].Audio.Has(mp4.FragmentMissing) {
		t.Error("fragment 2 audio should carry FragmentMissing")
	}
	if report.Fragments[2].Present {
		t.Error("fragment 3 has an empty audio trun and must not be present")
	}
	if !report.Fragments[2].Audio.Has(mp4.EmptyFragment) {
		t.Error("fragment 2 audio should carry EmptyFragment")
	}
}

// TestTrackOffsetEditList checks an edit list with a leading empty edit and a media-time shift.
func TestTrackOffsetEditList(t *testing.T) {
	init := twoTrackInit(t)
	// The edit list durations are movie ticks, so give the movie a 1000 tick/s timescale.
	init.Moov.Mvhd.Timescale = 1000
	// Audio edit list: an empty edit of 50 movie ticks (50 ms) then media from time 0. The audio first
	// sample at media time 48000 (1 s) therefore presents at 1.050 s on the movie timeline.
	audioTrak := init.Moov.Traks[1]
	edts := &mp4.EdtsBox{}
	edts.AddChild(&mp4.ElstBox{
		Version: 0,
		Entries: []mp4.ElstEntry{
			{SegmentDuration: 50, MediaTime: -1, MediaRateInteger: 1},
			{SegmentDuration: 8000, MediaTime: 0, MediaRateInteger: 1},
		},
	})
	audioTrak.AddChild(edts)

	frag, err := mp4.CreateMultiTrackFragment(1, []uint32{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	addTrackSample(frag, 1, 1000, 1000, 0, 1)
	addTrackSample(frag, 2, 48000, 1024, 0, 2)
	seg := mp4.NewMediaSegmentWithoutStyp()
	seg.AddFragment(frag)

	f := encodeDecodeFile(t, init, []*mp4.MediaSegment{seg}, true)
	report, err := f.TrackOffsetReport(1, 2)
	if err != nil {
		t.Fatal(err)
	}
	// Video presents at 1.000 s, audio at 1.050 s: +50 ms created entirely by the edit list.
	if got := report.Fragments[0].Start.Milliseconds(); got != 50 {
		t.Errorf("start offset = %d ms, want +50 ms", got)
	}
}

// TestTrackOffsetTimescaleConversion checks InTimescale against a known offset.
func TestTrackOffsetTimescaleConversion(t *testing.T) {
	init := twoTrackInit(t)
	frag, err := mp4.CreateMultiTrackFragment(1, []uint32{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	addTrackSample(frag, 1, 1000, 1000, 0, 1)
	addTrackSample(frag, 2, 50400, 1024, 0, 2) // +50 ms
	seg := mp4.NewMediaSegmentWithoutStyp()
	seg.AddFragment(frag)

	f := encodeDecodeFile(t, init, []*mp4.MediaSegment{seg}, true)
	report, err := f.TrackOffsetReport(1, 2)
	if err != nil {
		t.Fatal(err)
	}
	// +50 ms is 4500 ticks in a 90000 tick/s timescale.
	ticks, err := report.Fragments[0].Start.InTimescale(90000)
	if err != nil {
		t.Fatal(err)
	}
	if ticks != 4500 {
		t.Errorf("got %d ticks at 90 kHz, want 4500", ticks)
	}
	// The exact fraction is 1/20 s.
	num, den := report.Fragments[0].Start.SecondsNum()
	if num != 1 || den != 20 {
		t.Errorf("got %d/%d s, want 1/20 s", num, den)
	}
}

// TestTrackOffsetErrors checks the validation errors of the report entry point.
func TestTrackOffsetErrors(t *testing.T) {
	init := twoTrackInit(t)
	frag, err := mp4.CreateMultiTrackFragment(1, []uint32{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	addTrackSample(frag, 1, 1000, 1000, 0, 1)
	addTrackSample(frag, 2, 50400, 1024, 0, 2)
	seg := mp4.NewMediaSegmentWithoutStyp()
	seg.AddFragment(frag)
	f := encodeDecodeFile(t, init, []*mp4.MediaSegment{seg}, true)

	if _, err := f.TrackOffsetReport(1, 9); err == nil {
		t.Error("expected an error for an unknown audio track ID")
	}
	if _, err := f.TrackOffsetReport(9, 2); err == nil {
		t.Error("expected an error for an unknown video track ID")
	}
	progressive, err := mp4.DecodeFile(bytes.NewReader(nil))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := progressive.TrackOffsetReport(1, 2); err == nil {
		t.Error("expected an error without an init segment")
	}
}

// TestTrackOffsetRealFile runs the report on a two-track fragmented file with several fragments and a video
// edit list, and checks that every fragment that both tracks present yields an offset without status flags.
func TestTrackOffsetRealFile(t *testing.T) {
	data, err := os.ReadFile("testdata/prog_8s_enc_dashinit.mp4")
	if err != nil {
		t.Fatal(err)
	}
	f, err := mp4.DecodeFile(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	report, err := f.TrackOffsetReport(2, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Fragments) != len(f.Segments[0].Fragments)+len(f.Segments[1].Fragments) {
		t.Fatalf("got %d entries, want one per fragment", len(report.Fragments))
	}
	for i, entry := range report.Fragments {
		if !entry.Present {
			t.Errorf("fragment %d should present both tracks", i)
		}
		if entry.Video.Flags != 0 || entry.Audio.Flags != 0 {
			t.Errorf("fragment %d has unexpected flags video=%d audio=%d", i, entry.Video.Flags, entry.Audio.Flags)
		}
		// Both tracks start within 1 s of each other in this short clip.
		if ms := entry.Start.Milliseconds(); ms < -1000 || ms > 1000 {
			t.Errorf("fragment %d start offset %d ms is outside the expected range", i, ms)
		}
	}
}

// TestTrackOffsetReadOnly checks that the report changes neither the encoded file nor the timing boxes:
// encoding the file before and after a report gives identical bytes.
func TestTrackOffsetReadOnly(t *testing.T) {
	data, err := os.ReadFile("testdata/prog_8s_enc_dashinit.mp4")
	if err != nil {
		t.Fatal(err)
	}
	f, err := mp4.DecodeFile(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	var before bytes.Buffer
	if err := f.Encode(&before); err != nil {
		t.Fatal(err)
	}
	if _, err := f.TrackOffsetReport(2, 1); err != nil {
		t.Fatal(err)
	}
	var after bytes.Buffer
	if err := f.Encode(&after); err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(before.Bytes(), after.Bytes()) {
		t.Error("TrackOffsetReport modified the encoded file")
	}
}

// TestTrackOffsetOverflow builds a tfdt close to the int64 limit so that adding a positive composition
// offset overflows the signed presentation time, and checks the TimeOverflow flag.
func TestTrackOffsetOverflow(t *testing.T) {
	init := twoTrackInit(t)
	frag, err := mp4.CreateMultiTrackFragment(1, []uint32{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	const huge = uint64(1<<63 - 100)
	addTrackSample(frag, 1, huge, 1000, 200, 1) // PTS = huge + 200 overflows int64
	addTrackSample(frag, 2, 50400, 1024, 0, 2)
	seg := mp4.NewMediaSegmentWithoutStyp()
	seg.AddFragment(frag)

	f := encodeDecodeFile(t, init, []*mp4.MediaSegment{seg}, true)
	report, err := f.TrackOffsetReport(1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if !report.Fragments[0].Video.Has(mp4.TimeOverflow) {
		t.Error("overflowing video presentation time should carry TimeOverflow")
	}
}

// TestTrackOffsetEditMediaShift checks a non-empty edit that shifts media time onto the movie timeline.
func TestTrackOffsetEditMediaShift(t *testing.T) {
	init := twoTrackInit(t)
	init.Moov.Mvhd.Timescale = 1000
	// The edit presents media starting at media time 48000 (1 s) from movie time 0. The audio sample at
	// media time 48000 therefore presents at movie time 0, 1 s earlier than without the edit.
	audioTrak := init.Moov.Traks[1]
	edts := &mp4.EdtsBox{}
	edts.AddChild(&mp4.ElstBox{
		Version: 0,
		Entries: []mp4.ElstEntry{
			{SegmentDuration: 8000, MediaTime: 48000, MediaRateInteger: 1},
		},
	})
	audioTrak.AddChild(edts)

	frag, err := mp4.CreateMultiTrackFragment(1, []uint32{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	addTrackSample(frag, 1, 1000, 1000, 0, 1)  // video presents at 1.000 s
	addTrackSample(frag, 2, 48000, 1024, 0, 2) // media 1.000 s, mapped to movie time 0
	seg := mp4.NewMediaSegmentWithoutStyp()
	seg.AddFragment(frag)

	f := encodeDecodeFile(t, init, []*mp4.MediaSegment{seg}, true)
	report, err := f.TrackOffsetReport(1, 2)
	if err != nil {
		t.Fatal(err)
	}
	// Audio movie time 0 minus video movie time 1 s = -1000 ms.
	if got := report.Fragments[0].Start.Milliseconds(); got != -1000 {
		t.Errorf("start offset = %d ms, want -1000 ms", got)
	}
}

// TestTrackOffsetNegativePTS checks a negative composition time offset that puts the first presentable
// sample before the decode-time origin, so the offset arithmetic must handle signed media times.
func TestTrackOffsetNegativePTS(t *testing.T) {
	init := twoTrackInit(t)
	frag, err := mp4.CreateMultiTrackFragment(1, []uint32{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	// Video first sample decodes at 2000 ticks but presents at 2000-1000 = 1000 ticks = 1 s.
	addTrackSample(frag, 1, 2000, 1000, -1000, 1)
	addTrackSample(frag, 1, 3000, 1000, -1000, 2)
	// Audio presents at 48000/48000 = 1 s.
	addTrackSample(frag, 2, 48000, 1024, 0, 3)
	seg := mp4.NewMediaSegmentWithoutStyp()
	seg.AddFragment(frag)

	f := encodeDecodeFile(t, init, []*mp4.MediaSegment{seg}, true)
	report, err := f.TrackOffsetReport(1, 2)
	if err != nil {
		t.Fatal(err)
	}
	entry := report.Fragments[0]
	if got := entry.Video.FirstPresentable.SecondsFloat(); got != 1.0 {
		t.Errorf("video first presentable = %v s, want 1 s", got)
	}
	if got := entry.Start.Milliseconds(); got != 0 {
		t.Errorf("start offset = %d ms, want 0", got)
	}
	num, den := entry.Start.SecondsNum()
	if num != 0 || den != 1 {
		t.Errorf("exact offset = %d/%d, want 0/1", num, den)
	}
}

// TestTrackOffsetNonNormalEditRate checks that an edit with a media rate other than 1.0 is flagged rather
// than mapped, and that the media-time fallback still gives a value.
func TestTrackOffsetNonNormalEditRate(t *testing.T) {
	init := twoTrackInit(t)
	init.Moov.Mvhd.Timescale = 1000
	audioTrak := init.Moov.Traks[1]
	edts := &mp4.EdtsBox{}
	edts.AddChild(&mp4.ElstBox{
		Version: 0,
		Entries: []mp4.ElstEntry{
			{SegmentDuration: 8000, MediaTime: 0, MediaRateInteger: 2}, // rate 2.0, not supported
		},
	})
	audioTrak.AddChild(edts)

	frag, err := mp4.CreateMultiTrackFragment(1, []uint32{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	addTrackSample(frag, 1, 1000, 1000, 0, 1)
	addTrackSample(frag, 2, 48000, 1024, 0, 2)
	seg := mp4.NewMediaSegmentWithoutStyp()
	seg.AddFragment(frag)

	f := encodeDecodeFile(t, init, []*mp4.MediaSegment{seg}, true)
	report, err := f.TrackOffsetReport(1, 2)
	if err != nil {
		t.Fatal(err)
	}
	audio := report.Fragments[0].Audio
	if !audio.Has(mp4.NonNormalEditRate) {
		t.Error("audio timing should carry NonNormalEditRate")
	}
	if !audio.Has(mp4.EditTrimmed) {
		t.Error("an unmappable edit should leave the media time trimmed")
	}
}

// TestTrackOffsetAcrossSegments checks that the fragment counter and the continuity chain span media
// segment boundaries, so a gap in the second segment is still detected.
func TestTrackOffsetAcrossSegments(t *testing.T) {
	init := twoTrackInit(t)
	mkFrag := func(seqNr uint32, videoBase, audioBase uint64) *mp4.Fragment {
		frag, err := mp4.CreateMultiTrackFragment(seqNr, []uint32{1, 2})
		if err != nil {
			t.Fatal(err)
		}
		addTrackSample(frag, 1, videoBase, 1000, 0, byte(seqNr))
		addTrackSample(frag, 2, audioBase, 1024, 0, byte(seqNr+100))
		return frag
	}
	seg1 := mp4.NewMediaSegment()
	seg1.AddFragment(mkFrag(1, 1000, 50400)) // video ends 2000, audio ends 51424
	seg2 := mp4.NewMediaSegment()
	// Video has a gap (4000 instead of 2000), audio continues exactly.
	seg2.AddFragment(mkFrag(2, 4000, 51424))

	f := encodeDecodeFile(t, init, []*mp4.MediaSegment{seg1, seg2}, true)
	report, err := f.TrackOffsetReport(1, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(report.Fragments) != 2 {
		t.Fatalf("got %d entries, want 2", len(report.Fragments))
	}
	if report.Fragments[0].SegmentIndex != 0 || report.Fragments[1].SegmentIndex != 1 {
		t.Error("segment indices should follow the media segments")
	}
	if report.Fragments[1].FragmentCounter != 1 {
		t.Errorf("fragment counter = %d, want 1", report.Fragments[1].FragmentCounter)
	}
	if !report.Fragments[1].Video.Has(mp4.Discontinuous) {
		t.Error("a gap across a segment boundary should be discontinuous")
	}
	if report.Fragments[1].Audio.Has(mp4.Discontinuous) {
		t.Error("the audio track is continuous across the segment boundary")
	}
}

// TestTrackOffsetWraparoundRestoredTime checks that the restored 64-bit base after a 32-bit wraparound
// yields continuous presentation times rather than small wrapped values.
func TestTrackOffsetWraparoundRestoredTime(t *testing.T) {
	init := twoTrackInit(t)
	const wrapPoint = uint64(1<<32 - 500)
	frag1, err := mp4.CreateMultiTrackFragment(1, []uint32{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	addTrackSample(frag1, 1, wrapPoint, 1000, 0, 1)
	addTrackSample(frag1, 2, wrapPoint, 1024, 0, 2)
	frag2, err := mp4.CreateMultiTrackFragment(2, []uint32{1, 2})
	if err != nil {
		t.Fatal(err)
	}
	addTrackSample(frag2, 1, wrapPoint+1000, 1000, 0, 3)
	addTrackSample(frag2, 2, wrapPoint+1024, 1024, 0, 4)
	frag2.Moof.Trafs[0].Tfdt.SetBaseMediaDecodeTime((wrapPoint + 1000) % (1 << 32))
	frag2.Moof.Trafs[0].Tfdt.Version = 0
	frag2.Moof.Trafs[1].Tfdt.SetBaseMediaDecodeTime((wrapPoint + 1024) % (1 << 32))
	frag2.Moof.Trafs[1].Tfdt.Version = 0
	seg := mp4.NewMediaSegmentWithoutStyp()
	seg.AddFragment(frag1)
	seg.AddFragment(frag2)

	f := encodeDecodeFile(t, init, []*mp4.MediaSegment{seg}, true)
	report, err := f.TrackOffsetReport(1, 2)
	if err != nil {
		t.Fatal(err)
	}
	second := report.Fragments[1]
	if got := second.Video.FirstDecodeTime; got != wrapPoint+1000 {
		t.Errorf("restored video decode time = %d, want %d", got, wrapPoint+1000)
	}
	if got := second.Audio.FirstDecodeTime; got != wrapPoint+1024 {
		t.Errorf("restored audio decode time = %d, want %d", got, wrapPoint+1024)
	}
}
