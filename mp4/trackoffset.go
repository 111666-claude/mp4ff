package mp4

import (
	"errors"
	"fmt"
	"math"
	"math/bits"
)

// TrackTime is a presentation time on the movie (presentation) timeline of one track.
//
// SecondsNum and SecondsDen give the exact time in seconds as a fraction, computed from the media timescale
// and the edit list, so times that live in different media timescales can be compared without rounding.
// MediaTicks and Timescale give the corresponding time in the units of the media header box (mdhd).
// For a time that an edit list trims away, or an empty edit (media time -1) that presents no media, the
// fraction is the media time itself and the caller gets the relevant flag on [TrackFragmentTiming].
type TrackTime struct {
	SecondsNum int64  // exact time in seconds, numerator
	SecondsDen int64  // exact time in seconds, positive denominator
	MediaTicks int64  // media-time ticks in Timescale units
	Timescale  uint32 // mdhd timescale of the track
}

// SecondsFloat returns the presentation time in seconds as a floating-point number. Use
// [TrackTime.SecondsNum] and [TrackTime.SecondsDen] for comparisons that must stay exact.
func (t TrackTime) SecondsFloat() float64 {
	return float64(t.SecondsNum) / float64(t.SecondsDen)
}

// TimeOffset is an exact signed difference between two presentation times. In a [TrackOffsetReport] it is
// the audio time minus the video time, so a positive value means the audio presents later than the video.
// The difference is kept as a signed 128-bit fraction in seconds; the arithmetic is exact for every value
// that the 64-bit tfdt and trun fields and the 32-bit timescales can carry.
type TimeOffset struct {
	numHi uint64 // signed 128-bit numerator, high word
	numLo uint64 // signed 128-bit numerator, low word
	den   uint64 // positive denominator
}

// SecondsNum returns the exact offset in seconds as a reduced fraction: the signed numerator and the
// positive denominator.
func (o TimeOffset) SecondsNum() (num, den int64) {
	if o.den == 0 {
		return 0, 1
	}
	absHi, absLo := absS128(o.numHi, o.numLo)
	g := gcdU128(absHi, absLo, o.den)
	if g == 0 {
		g = 1
	}
	qhi, qlo := s128DivU64(o.numHi, o.numLo, g)
	d := o.den / g
	negative := o.numHi>>63 == 1
	// A quotient that fits int64 has a high word of 0 for a positive value and -1 (sign extension) for a
	// negative one; the low word is then bounded by the corresponding int64 range.
	switch {
	case !negative && (qhi != 0 || qlo > math.MaxInt64):
		return math.MaxInt64, int64(d)
	case negative && (qhi != math.MaxUint64 || qlo > uint64(math.MaxInt64)+1):
		return math.MinInt64, int64(d)
	}
	return int64(qlo), int64(d)
}

// Seconds returns the offset in seconds as a floating-point number. Use [TimeOffset.SecondsNum] for the
// exact fraction and [TimeOffset.InTimescale] for ticks in a chosen timescale.
func (o TimeOffset) Seconds() float64 {
	num, den := o.SecondsNum()
	if den == 0 {
		return 0
	}
	return float64(num) / float64(den)
}

// Milliseconds returns the offset rounded to the nearest millisecond, away from zero on a tie.
func (o TimeOffset) Milliseconds() int64 {
	hi, lo := s128MulU64(o.numHi, o.numLo, 1000)
	negative := o.numHi>>63 == 1
	hi, lo = s128AddBias(hi, lo, o.den/2, negative)
	qhi, qlo := s128DivU64(hi, lo, o.den)
	if !negative && qhi != 0 {
		return math.MaxInt64
	}
	if negative && qhi != math.MaxUint64 {
		return math.MinInt64
	}
	return int64(qlo)
}

// InTimescale converts the offset to ticks in timescale, rounded to the nearest tick, away from zero on a
// tie. It returns an error when the result does not fit a signed 64-bit tick value.
func (o TimeOffset) InTimescale(timescale uint32) (int64, error) {
	hi, lo := s128MulU64(o.numHi, o.numLo, uint64(timescale))
	negative := o.numHi>>63 == 1
	hi, lo = s128AddBias(hi, lo, o.den/2, negative)
	qhi, qlo := s128DivU64(hi, lo, o.den)
	if !negative && (qhi != 0 || qlo > math.MaxInt64) {
		return 0, fmt.Errorf("offset does not fit int64 ticks in timescale %d", timescale)
	}
	if negative && (qhi != math.MaxUint64 || qlo > uint64(math.MaxInt64)+1) {
		return 0, fmt.Errorf("offset does not fit int64 ticks in timescale %d", timescale)
	}
	return int64(qlo), nil
}

// Status flags of [TrackFragmentTiming], combined with TrackFragmentTiming.Has.
const (
	// TfdtMissing means the track fragment has no tfdt box. Its decode times are then relative to the start
	// of the fragment, starting at zero, as ISO/IEC 14496-12 defines for a missing baseMediaDecodeTime.
	TfdtMissing uint32 = 1 << iota
	// FragmentMissing means the track has no traf in a fragment where the other track has samples.
	FragmentMissing
	// EmptyFragment means the track is present, but every trun of its traf carries zero samples.
	EmptyFragment
	// Discontinuous means the base decode time is not the end decode time of the previous fragment of the
	// same track, so the media timeline has a gap or an overlap. A 32-bit tfdt wraparound is reported as
	// TfdtWrapped instead.
	Discontinuous
	// TfdtWrapped means a version-0 (32-bit) tfdt value is smaller than the previous one, handled as a
	// 2^32-tick wraparound rather than a discontinuity.
	TfdtWrapped
	// TimeOverflow means a presentation time, an end time or an edit-list mapping does not fit the signed
	// arithmetic of the report; the corresponding [TrackTime] falls back to the media time in seconds.
	TimeOverflow
	// NonNormalEditRate means an edit list entry has a media rate other than 1.0, which cannot be mapped to
	// a presentation time; the entry is skipped and its span presents no mapped media.
	NonNormalEditRate
	// EditTrimmed means the media time falls outside every non-empty edit, so the edit list trims it away
	// and it is never presented.
	EditTrimmed
)

// TrackFragmentTiming is the playable timing of one track in one fragment.
//
// FirstPresentable is the earliest presentation time of any sample of the fragment. With B-frame
// reordering it is earlier than the decode time of the first sample by the composition time offset, since
// the report takes the minimum of decode time plus composition offset over all samples. End is the time at
// which the last presented sample stops, the maximum of decode time plus duration plus composition offset.
// Both values are mapped through the track's edit list onto the movie timeline and are given exactly in
// seconds as well as in mdhd ticks. A fragment without samples for the track leaves both at their zero
// value and sets EmptyFragment or FragmentMissing.
type TrackFragmentTiming struct {
	TrackID          uint32
	SegmentIndex     int // 0-based index of the media segment in File.Segments
	FragmentIndex    int // 0-based index of the fragment within the media segment
	FragmentCounter  int // 0-based index among all fragments of the file
	FirstPresentable TrackTime
	End              TrackTime
	// FirstDecodeTime and EndDecodeTime are the decode times in mdhd ticks, before composition offsets and
	// the edit list. FirstDecodeTime is the tfdt baseMediaDecodeTime, or zero when TfdtMissing is set.
	FirstDecodeTime uint64
	EndDecodeTime   uint64
	Flags           uint32
}

// Has reports whether all the given flags are set.
func (t TrackFragmentTiming) Has(flags uint32) bool {
	return t.Flags&flags == flags
}

// FragmentOffset is the audio-minus-video start and end offset of the two tracks in one fragment.
// Present is false when one of the tracks has no samples in the fragment, in which case Start and End stay
// at their zero value and the per-track timing carries FragmentMissing or EmptyFragment.
type FragmentOffset struct {
	SegmentIndex    int
	FragmentIndex   int
	FragmentCounter int
	Video           TrackFragmentTiming
	Audio           TrackFragmentTiming
	Start           TimeOffset
	End             TimeOffset
	Present         bool
}

// TrackOffsetReport is the read-only cross-track timing report of a video track and an audio track over
// the fragments of a fragmented file. Every fragment that either track presents appears once, in file
// order. The start and end offsets are the audio presentation time minus the video presentation time, so a
// positive start offset means the audio starts later than the video.
type TrackOffsetReport struct {
	VideoTrackID uint32
	AudioTrackID uint32
	Fragments    []FragmentOffset
}

// TrackOffsetReport computes the presentation start and end time of every fragment of the video track
// videoTrackID and the audio track audioTrackID, and the audio-minus-video offset between them. The file
// and its samples are only read, never modified.
//
// Each per-track timing is computed from the mdhd timescale, the tfdt baseMediaDecodeTime (or a zero base
// for a missing tfdt), the trun sample durations and composition time offsets, with tfhd and trex defaults
// filled in as the fragment sample APIs do, and is then mapped through the track's edit list onto the movie
// timeline. The earliest composition time of a fragment is its first presentable sample, so B-frame
// reordering shifts it without changing the decode-time base. A track that a fragment omits, an empty
// fragment, a missing tfdt, a 32-bit tfdt wraparound, a decode-time gap, a trimmed edit and an arithmetic
// overflow are each reported with a flag rather than stopping the report.
func (f *File) TrackOffsetReport(videoTrackID, audioTrackID uint32) (*TrackOffsetReport, error) {
	if f.Init == nil || f.Init.Moov == nil {
		return nil, errors.New("track offset report needs a fragmented file with an init segment")
	}
	moov := f.Init.Moov
	videoTrak, err := findTrak(moov, videoTrackID)
	if err != nil {
		return nil, err
	}
	audioTrak, err := findTrak(moov, audioTrackID)
	if err != nil {
		return nil, err
	}
	videoTS, err := trakTimescale(videoTrak, videoTrackID)
	if err != nil {
		return nil, err
	}
	audioTS, err := trakTimescale(audioTrak, audioTrackID)
	if err != nil {
		return nil, err
	}
	var videoTrex, audioTrex *TrexBox
	if moov.Mvex != nil {
		videoTrex, _ = moov.Mvex.GetTrex(videoTrackID)
		audioTrex, _ = moov.Mvex.GetTrex(audioTrackID)
	}
	movieTS := uint32(0)
	if moov.Mvhd != nil {
		movieTS = moov.Mvhd.Timescale
	}
	report := &TrackOffsetReport{VideoTrackID: videoTrackID, AudioTrackID: audioTrackID}
	state := map[uint32]*trackTimingState{}
	counter := 0
	for segIdx, seg := range f.Segments {
		for fragIdx, frag := range seg.Fragments {
			if frag == nil || frag.Moof == nil {
				continue
			}
			videoTiming, vOK := fragmentTrackTiming(frag, videoTrak, videoTrex, videoTS, movieTS,
				segIdx, fragIdx, counter, state)
			audioTiming, aOK := fragmentTrackTiming(frag, audioTrak, audioTrex, audioTS, movieTS,
				segIdx, fragIdx, counter, state)
			entry := FragmentOffset{
				SegmentIndex:    segIdx,
				FragmentIndex:   fragIdx,
				FragmentCounter: counter,
				Video:           videoTiming,
				Audio:           audioTiming,
			}
			counter++
			if vOK && aOK {
				entry.Present = true
				entry.Start = subtractTrackTimes(audioTiming.FirstPresentable, videoTiming.FirstPresentable)
				entry.End = subtractTrackTimes(audioTiming.End, videoTiming.End)
			}
			report.Fragments = append(report.Fragments, entry)
		}
	}
	return report, nil
}

// trackTimingState carries the previous fragment end of one track between report fragments.
type trackTimingState struct {
	prevEnd      uint64 // EndDecodeTime of the previous fragment that carried samples
	prevTfdt     uint64 // its baseMediaDecodeTime
	prevVersion0 bool   // its tfdt was version 0 (32-bit)
	havePrev     bool
}

// findTrak returns the track box with trackID in moov.
func findTrak(moov *MoovBox, trackID uint32) (*TrakBox, error) {
	for _, trak := range moov.Traks {
		if trak.Tkhd != nil && trak.Tkhd.TrackID == trackID {
			return trak, nil
		}
	}
	return nil, fmt.Errorf("no track with trackID=%d", trackID)
}

// trakTimescale returns the media timescale of trak, or an error when it is missing or zero.
func trakTimescale(trak *TrakBox, trackID uint32) (uint32, error) {
	if trak.Mdia == nil || trak.Mdia.Mdhd == nil {
		return 0, fmt.Errorf("track %d has no mdhd box", trackID)
	}
	if trak.Mdia.Mdhd.Timescale == 0 {
		return 0, fmt.Errorf("track %d has zero media timescale", trackID)
	}
	return trak.Mdia.Mdhd.Timescale, nil
}

// fragmentTrackTiming computes the timing of one track in frag. The boolean result is false when the
// fragment presents no sample of the track (the track is missing or every trun is empty). state keeps the
// previous fragment of the track for the discontinuity and wraparound checks.
func fragmentTrackTiming(frag *Fragment, trak *TrakBox, trex *TrexBox, timescale, movieTS uint32,
	segIdx, fragIdx, fragmentCounter int, state map[uint32]*trackTimingState) (TrackFragmentTiming, bool) {
	trackID := trak.Tkhd.TrackID
	st := state[trackID]
	if st == nil {
		st = &trackTimingState{}
		state[trackID] = st
	}
	timing := TrackFragmentTiming{
		TrackID:         trackID,
		SegmentIndex:    segIdx,
		FragmentIndex:   fragIdx,
		FragmentCounter: fragmentCounter,
	}
	traf := trafForTrackID(frag.Moof, trackID)
	if traf == nil || traf.Tfhd == nil {
		timing.FirstPresentable = TrackTime{Timescale: timescale}
		timing.End = TrackTime{Timescale: timescale}
		timing.Flags |= FragmentMissing
		return timing, false
	}
	tfhd := traf.Tfhd
	var baseDecodeTime uint64
	version0 := false
	if traf.Tfdt != nil {
		baseDecodeTime = traf.Tfdt.BaseMediaDecodeTime()
		version0 = traf.Tfdt.Version == 0
	} else {
		timing.Flags |= TfdtMissing
	}
	timing.FirstDecodeTime = baseDecodeTime

	if st.havePrev {
		switch {
		case timing.Has(TfdtMissing):
			// Without an absolute base, continuity cannot be established from the values.
		case st.prevVersion0 && version0 && baseDecodeTime < st.prevTfdt:
			// A smaller 32-bit value after a previous 32-bit value is a 2^32 wraparound. Restore the
			// full 64-bit base so the presentation times and the next continuity check stay correct.
			timing.Flags |= TfdtWrapped
			baseDecodeTime += 1 << 32
			timing.FirstDecodeTime = baseDecodeTime
		case baseDecodeTime != st.prevEnd:
			timing.Flags |= Discontinuous
		}
	}

	// Walk every trun of the traf, filling tfhd/trex defaults as the fragment sample APIs do, and find the
	// earliest presentation time and the latest presentation end among the samples.
	var (
		decodeTime = baseDecodeTime
		firstPTS   int64
		endPTS     int64
		nrSamples  int
		overflow   bool
	)
	for _, trun := range traf.Truns {
		defaultDuration := defaultSampleDuration(tfhd, trex)
		for i := 0; i < int(trun.SampleCount()); i++ {
			s := trun.Samples[i]
			dur := s.Dur
			if !trun.HasSampleDuration() {
				dur = defaultDuration
			}
			nextDecode, carry := bits.Add64(decodeTime, uint64(dur), 0)
			if carry != 0 {
				overflow = true
			}
			pts, ok1 := addSigned(decodeTime, int64(s.CompositionTimeOffset))
			end, ok2 := addSigned(nextDecode, int64(s.CompositionTimeOffset))
			if !ok1 || !ok2 {
				overflow = true
			}
			if nrSamples == 0 || pts < firstPTS {
				firstPTS = pts
			}
			if nrSamples == 0 || end > endPTS {
				endPTS = end
			}
			decodeTime = nextDecode
			nrSamples++
		}
	}
	timing.EndDecodeTime = decodeTime
	if nrSamples == 0 {
		timing.FirstPresentable = TrackTime{Timescale: timescale}
		timing.End = TrackTime{Timescale: timescale}
		timing.Flags |= EmptyFragment
		// An empty fragment carries no media time, so it neither extends nor breaks the continuity chain.
		return timing, false
	}
	if overflow {
		timing.Flags |= TimeOverflow
	}
	timing.FirstPresentable = mediaToTrackTime(trak, timescale, movieTS, firstPTS, &timing.Flags)
	timing.End = mediaToTrackTime(trak, timescale, movieTS, endPTS, &timing.Flags)

	st.prevEnd = decodeTime
	// Store the restored 64-bit base after a wraparound, since the timing uses the restored value.
	st.prevTfdt = baseDecodeTime
	st.prevVersion0 = version0
	st.havePrev = true
	return timing, true
}

// defaultSampleDuration returns the sample duration that applies to samples whose trun carries no duration.
func defaultSampleDuration(tfhd *TfhdBox, trex *TrexBox) uint32 {
	if tfhd.HasDefaultSampleDuration() {
		return tfhd.DefaultSampleDuration
	}
	if trex != nil {
		return trex.DefaultSampleDuration
	}
	return 0
}

// addSigned adds a signed offset to an unsigned base and reports whether the signed result stays in range.
func addSigned(base uint64, offset int64) (int64, bool) {
	if offset >= 0 {
		sum, carry := bits.Add64(base, uint64(offset), 0)
		if carry != 0 || sum > math.MaxInt64 {
			return 0, false
		}
		return int64(sum), true
	}
	if base < uint64(-offset) {
		return 0, false
	}
	return int64(base - uint64(-offset)), true
}

// mediaToTrackTime maps a media presentation time in mdhd ticks through the edit list of trak onto the
// movie timeline. Without an edit list, media time zero is presented at movie time zero at rate 1.0, so the
// exact seconds value is simply mediaTicks/timescale.
func mediaToTrackTime(trak *TrakBox, timescale, movieTS uint32, mediaTicks int64, flags *uint32) TrackTime {
	mt := TrackTime{
		SecondsNum: mediaTicks,
		SecondsDen: int64(timescale),
		MediaTicks: mediaTicks,
		Timescale:  timescale,
	}
	if trak.Edts == nil || movieTS == 0 {
		return mt
	}
	movieTicks, mapped := editListMovieTime(trak.Edts, movieTS, timescale, mediaTicks, flags)
	if !mapped {
		*flags |= EditTrimmed
		return mt
	}
	return TrackTime{
		SecondsNum: movieTicks,
		SecondsDen: int64(movieTS),
		MediaTicks: mediaTicks,
		Timescale:  timescale,
	}
}

// editListMovieTime walks the edit list to find the entry that presents mediaTicks and returns the
// corresponding movie time in movieTS ticks. Empty edits (media time -1) present no media and advance the
// movie cursor by their segment duration. An entry with a media rate other than 1.0 cannot be mapped and is
// skipped with NonNormalEditRate. The boolean result is false when no non-empty edit presents the time.
func editListMovieTime(edts *EdtsBox, movieTS, mediaTS uint32, mediaTicks int64, flags *uint32) (int64, bool) {
	var movieCursor uint64
	advanceCursor := func(segmentDuration uint64) bool {
		sum, carry := bits.Add64(movieCursor, segmentDuration, 0)
		if carry != 0 || sum > math.MaxInt64 {
			*flags |= TimeOverflow
			return false
		}
		movieCursor = sum
		return true
	}
	for _, elst := range edts.Elst {
		for _, entry := range elst.Entries {
			if entry.MediaTime == -1 {
				if !advanceCursor(entry.SegmentDuration) {
					return 0, false
				}
				continue
			}
			if entry.MediaRateInteger != 1 || entry.MediaRateFraction != 0 {
				*flags |= NonNormalEditRate
				if !advanceCursor(entry.SegmentDuration) {
					return 0, false
				}
				continue
			}
			// SegmentDuration is in movie ticks. A zero duration on the last edit means it presents the media
			// from MediaTime to the end of the media, so it has no upper media-time bound.
			openEnded := entry.SegmentDuration == 0
			segmentMediaTicks := rescaleDur(entry.SegmentDuration, movieTS, mediaTS)
			start := entry.MediaTime
			if start < 0 {
				*flags |= TimeOverflow
				return 0, false
			}
			end, endOK := addSigned(uint64(start), int64(segmentMediaTicks))
			if !endOK {
				*flags |= TimeOverflow
				return 0, false
			}
			if mediaTicks < start || (!openEnded && mediaTicks >= end) {
				if !advanceCursor(entry.SegmentDuration) {
					return 0, false
				}
				continue
			}
			offsetMedia := uint64(mediaTicks - start)
			offsetMovie, err := rescaleDurChecked(offsetMedia, mediaTS, movieTS)
			if err != nil {
				*flags |= TimeOverflow
				return 0, false
			}
			sum, carry := bits.Add64(movieCursor, offsetMovie, 0)
			if carry != 0 || sum > math.MaxInt64 {
				*flags |= TimeOverflow
				return 0, false
			}
			return int64(sum), true
		}
	}
	return 0, false
}

// subtractTrackTimes returns a - b as an exact TimeOffset in seconds.
func subtractTrackTimes(a, b TrackTime) TimeOffset {
	aNum := absI64(a.SecondsNum)
	bNum := absI64(b.SecondsNum)
	aHi, aLo := s128MulU64(0, aNum, u64FromI64(b.SecondsDen))
	bHi, bLo := s128MulU64(0, bNum, u64FromI64(a.SecondsDen))
	// Restore the signs of the two products before subtracting, so a negative media time keeps its sign.
	if a.SecondsNum < 0 {
		aHi, aLo = s128Neg(aHi, aLo)
	}
	if b.SecondsNum < 0 {
		bHi, bLo = s128Neg(bHi, bLo)
	}
	hi, lo := s128Sub(aHi, aLo, bHi, bLo)
	_, denLo := bits.Mul64(u64FromI64(a.SecondsDen), u64FromI64(b.SecondsDen))
	if denLo == 0 {
		denLo = 1
	}
	return TimeOffset{numHi: hi, numLo: lo, den: denLo}
}

// absI64 returns the absolute value of v as an unsigned word.
func absI64(v int64) uint64 {
	if v >= 0 {
		return uint64(v)
	}
	return uint64(-(v + 1)) + 1
}

// rescaleDurChecked converts dur from the from timescale to the to timescale with rounding, reporting an
// overflow instead of wrapping.
func rescaleDurChecked(dur uint64, from, to uint32) (uint64, error) {
	if from == 0 {
		return 0, errors.New("zero source timescale")
	}
	if from == to {
		return dur, nil
	}
	quotient := dur / uint64(from)
	if hi, _ := bits.Mul64(quotient, uint64(to)); hi != 0 {
		return 0, fmt.Errorf("rescaled duration %d overflows 64 bits", dur)
	}
	return rescaleDur(dur, from, to), nil
}

// u64FromI64 reinterprets a signed tick count as its two's-complement unsigned word.
func u64FromI64(v int64) uint64 {
	return uint64(v)
}

// --- signed 128-bit helpers for the exact offset arithmetic ---

// s128MulU64 returns the signed 128-bit product of signed value (hi,lo) and unsigned x.
func s128MulU64(hi, lo, x uint64) (reshi, reslo uint64) {
	negative := hi>>63 == 1
	if negative {
		hi, lo = s128Neg(hi, lo)
	}
	// (hi*2^64 + lo) * x = hi*x*2^64 + lo*x. The high word is the high word of lo*x plus the low word of
	// hi*x and the carry of the low word; the high word of hi*x cannot occur for values within 128 bits.
	loHi, loLo := bits.Mul64(lo, x)
	_, hiLo := bits.Mul64(hi, x)
	reslo, carry := bits.Add64(loLo, hiLo, 0)
	reshi, overflow := bits.Add64(loHi, carry, 0)
	_ = overflow // the inputs of this report fit 128 bits, so the product does not reach 192 bits
	if negative {
		reshi, reslo = s128Neg(reshi, reslo)
	}
	return reshi, reslo
}

// s128Sub returns the signed 128-bit difference a - b.
func s128Sub(aHi, aLo, bHi, bLo uint64) (hi, lo uint64) {
	lo, borrow := bits.Sub64(aLo, bLo, 0)
	hi, _ = bits.Sub64(aHi, bHi, borrow)
	return hi, lo
}

// s128Neg negates the signed 128-bit value.
func s128Neg(hi, lo uint64) (uint64, uint64) {
	lo = ^lo
	hi = ^hi
	resLo, carry := bits.Add64(lo, 1, 0)
	return hi + carry, resLo
}

// u128DivU64 divides the unsigned 128-bit value (hi,lo) by d and returns the quotient words and the
// remainder. Unlike a single bits.Div64 call, it stays valid when hi >= d, by first dividing hi and then
// feeding its remainder into the low-word division.
func u128DivU64(hi, lo, d uint64) (qhi, qlo, rem uint64) {
	if hi < d {
		qlo, rem = bits.Div64(hi, lo, d)
		return 0, qlo, rem
	}
	qhi = hi / d
	r1 := hi % d // r1 < d, so the high word of the next division is smaller than the divisor
	qlo, rem = bits.Div64(r1, lo, d)
	return qhi, qlo, rem
}

// s128DivU64 divides the signed 128-bit value by unsigned d and returns the signed 128-bit quotient.
func s128DivU64(hi, lo, d uint64) (qhi, qlo uint64) {
	negative := hi>>63 == 1
	if negative {
		hi, lo = s128Neg(hi, lo)
	}
	qhi, qlo, _ = u128DivU64(hi, lo, d)
	if negative {
		qhi, qlo = s128Neg(qhi, qlo)
	}
	return qhi, qlo
}

// s128AddBias adds bias for round-half-away-from-zero, subtracting it for negative values.
func s128AddBias(hi, lo, bias uint64, negative bool) (uint64, uint64) {
	if negative {
		lo, borrow := bits.Sub64(lo, bias, 0)
		hi, _ = bits.Sub64(hi, 0, borrow)
		return hi, lo
	}
	var carry uint64
	lo, carry = bits.Add64(lo, bias, 0)
	return hi + carry, lo
}

// gcdU64 returns the greatest common divisor of a and b.
func gcdU64(a, b uint64) uint64 {
	for b != 0 {
		a, b = b, a%b
	}
	return a
}

// gcdU128 returns the greatest common divisor of the unsigned 128-bit value (hi,lo) and the 64-bit value d.
// The 128-bit value is reduced modulo d, which always gives a 64-bit remainder, and the gcd finishes with
// the ordinary 64-bit Euclidean algorithm.
func gcdU128(hi, lo, d uint64) uint64 {
	if d == 0 {
		return 1
	}
	if hi == 0 {
		return gcdU64(d, lo)
	}
	_, _, rem := u128DivU64(hi, lo, d)
	return gcdU64(d, rem)
}

// absS128 returns the absolute value of a signed 128-bit value as an unsigned 128-bit value.
func absS128(hi, lo uint64) (uint64, uint64) {
	if hi>>63 == 1 {
		return s128Neg(hi, lo)
	}
	return hi, lo
}
