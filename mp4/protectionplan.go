package mp4

import (
	"bytes"
	"fmt"
	"io"
)

// Per-sample protection plans (common encryption, ISO/IEC 23001-7).
//
// A track's default protection is the tenc box inside the sample entry's sinf
// box. A sample-to-group box (sbgp) with grouping type "seig" can instead map
// runs of samples to sample group entries of an sgpd box, each carrying its own
// KID, IV size and protection flag. In a fragmented track, both boxes may be
// repeated inside a traf. There, group description indices 1..65535 address the
// seig sgpd box of the track's stbl in the moov, 65536 is reserved, and indices
// above 65536 address that traf's own sgpd entries (ISO/IEC 14496-12 8.9.4).
// The plan builders below expand the tenc defaults together with every seig
// sbgp/sgpd mapping into contiguous, 1-based sample number ranges. They read box
// metadata only: neither keys nor media sample data are read.

// SampleProtection is the effective protection of the samples of a sample number range.
type SampleProtection struct {
	FirstSampleNr uint32 // 1-based sample number of the first sample of the range
	LastSampleNr  uint32 // 1-based sample number of the last sample of the range, inclusive
	// IsEncrypted is false for samples that a seig entry with isProtected=0 leaves in the clear.
	IsEncrypted bool
	// KID is the effective key ID. It is empty for an unencrypted range.
	KID UUID
	// PerSampleIVSize is the effective per-sample IV size, 0 for a constant IV or unencrypted samples.
	PerSampleIVSize byte
	// ConstantIV is the effective constant IV when PerSampleIVSize is 0 and the samples are encrypted.
	ConstantIV []byte
	// CryptByteBlock and SkipByteBlock come from a version 1 tenc box or a seig entry.
	CryptByteBlock byte
	SkipByteBlock  byte
}

// protectionRun is one sbgp entry resolved to its effective protection, before its absolute sample
// numbers are known.
type protectionRun struct {
	count uint32
	prot  SampleProtection
}

// ProtectionPlanBuilder expands the tenc defaults and seig sbgp/sgpd mappings of one track into
// per-sample SampleProtection ranges. Sample numbers are continuous across the fragments added,
// starting at 1. The zero value is ready to use after [ProtectionPlanBuilder.Init].
type ProtectionPlanBuilder struct {
	trackID uint32
	// moovSgpd is the seig sgpd box of the track's stbl, which fragment sbgp indices 1..65535 address.
	moovSgpd *SgpdBox
	// defaultProtection is what a sample without a seig mapping gets, from the tenc box.
	defaultProtection SampleProtection
	nextSampleNr      uint32 // 1-based number of the last sample added
	plan              []SampleProtection
}

// Init sets the builder up for trackID from the tenc box that holds the track's default protection.
// tenc may be nil for a track without common encryption, in which case every sample is unencrypted
// unless a seig entry says otherwise. Fragment sbgp indices 1..65535 can only resolve once the
// moov-level sgpd box is known, so use [ProtectionPlanBuilder.InitWithSampleTable] when the track
// has an seig sgpd box in its stbl.
func (b *ProtectionPlanBuilder) Init(trackID uint32, tenc *TencBox) error {
	return b.InitWithSampleTable(trackID, tenc, nil)
}

// InitWithSampleTable is Init with the seig sgpd box of the track's sample table (stbl). It is
// needed to resolve fragment sbgp group description indices 1..65535, which address that moov-level
// sgpd box per ISO/IEC 14496-12 8.9.4. moovSgpd may be nil; indices above 65536 then still resolve
// against each traf's own sgpd box.
func (b *ProtectionPlanBuilder) InitWithSampleTable(trackID uint32, tenc *TencBox, moovSgpd *SgpdBox) error {
	*b = ProtectionPlanBuilder{trackID: trackID}
	if moovSgpd != nil && moovSgpd.GroupingType != "seig" {
		return fmt.Errorf("moov sgpd box of trackID=%d has grouping type %q, want seig",
			trackID, moovSgpd.GroupingType)
	}
	b.moovSgpd = moovSgpd
	if tenc == nil {
		b.defaultProtection = SampleProtection{}
		return nil
	}
	if tenc.DefaultIsProtected > 1 {
		return fmt.Errorf("tenc of trackID=%d has invalid defaultIsProtected=%d", trackID, tenc.DefaultIsProtected)
	}
	prot, err := protectionFromTenc(tenc)
	if err != nil {
		return fmt.Errorf("tenc of trackID=%d: %w", trackID, err)
	}
	b.defaultProtection = prot
	return nil
}

// TrackID returns the track the builder was initialized for.
func (b *ProtectionPlanBuilder) TrackID() uint32 {
	return b.trackID
}

// Plan returns the sample ranges accumulated so far. The returned slice must not be modified.
func (b *ProtectionPlanBuilder) Plan() []SampleProtection {
	return b.plan
}

// AddFragment expands the seig mapping of the traf of the builder's track in frag and appends the
// fragment's samples to the plan. Fragments of other tracks add nothing. Sample numbers follow the
// fragments in decode order, so the first fragment starts at sample 1.
func (b *ProtectionPlanBuilder) AddFragment(frag *Fragment) error {
	if frag == nil || frag.Moof == nil {
		return nil
	}
	traf := trafForTrackID(frag.Moof, b.trackID)
	if traf == nil {
		return nil // This fragment carries no samples of this track
	}
	nrSamples := fragmentSampleCount(traf)
	if nrSamples == 0 {
		return nil
	}
	runs, err := b.fragmentProtectionRuns(traf, nrSamples)
	if err != nil {
		return err
	}
	b.appendRuns(runs, nrSamples)
	return nil
}

// AddNonFragmentedTrack expands the seig mapping in the track's sample table (stbl) and appends all
// of its samples, numbered from 1. It is the counterpart of AddFragment for a progressive MP4 file,
// where the sbgp and sgpd boxes live in the stbl and group description indices start at 1.
func (b *ProtectionPlanBuilder) AddNonFragmentedTrack(trak *TrakBox) error {
	if trak == nil || trak.Tkhd == nil || trak.Tkhd.TrackID != b.trackID {
		return fmt.Errorf("track with trackID=%d not found", b.trackID)
	}
	stbl, err := trak.getSampleTable()
	if err != nil {
		return err
	}
	nrSamples := uint32(0)
	if stbl.Stsz != nil {
		nrSamples = stbl.Stsz.SampleNumber
	}
	if nrSamples == 0 {
		return nil
	}
	sbgp := findSeigSbgp(stbl.Sbgps)
	if sbgp == nil {
		b.appendRuns(nil, nrSamples)
		return nil
	}
	runs, err := b.resolveSbgp(sbgp, findSeigSgpd(stbl.Sgpds), nrSamples, false)
	if err != nil {
		return err
	}
	b.appendRuns(runs, nrSamples)
	return nil
}

// fragmentProtectionRuns resolves the effective protection of the nrSamples samples of traf.
// A traf without an seig sbgp box gives every sample the tenc default, as do the samples a present
// sbgp does not cover. The boxes are looked up among the traf children rather than its Sbgp and Sgpd
// fields, since those only point at the first box of each type and a traf may carry other grouping
// types such as "seam" before its seig boxes.
func (b *ProtectionPlanBuilder) fragmentProtectionRuns(traf *TrafBox, nrSamples uint32) ([]protectionRun, error) {
	// A traf must not carry two seig sbgp boxes, since their sample mappings could not be ordered.
	if n := countSeigSbgp(traf.Children); n > 1 {
		return nil, fmt.Errorf("traf of trackID=%d has %d seig sbgp boxes, at most one is allowed", b.trackID, n)
	}
	sbgp := findSeigSbgpInTraf(traf.Children)
	if sbgp == nil {
		return nil, nil
	}
	sgpd := findSeigSgpdInTraf(traf.Children)
	return b.resolveSbgp(sbgp, sgpd, nrSamples, true)
}

// findSeigSbgpInTraf returns the seig sbgp box among children, or nil. More than one is an error the
// caller reports through countSeigSbgp.
func findSeigSbgpInTraf(children []Box) *SbgpBox {
	for _, child := range children {
		if sbgp, ok := child.(*SbgpBox); ok && sbgp.GroupingType == "seig" {
			return sbgp
		}
	}
	return nil
}

// findSeigSgpdInTraf returns the seig sgpd box among children, or nil.
func findSeigSgpdInTraf(children []Box) *SgpdBox {
	for _, child := range children {
		if sgpd, ok := child.(*SgpdBox); ok && sgpd.GroupingType == "seig" {
			return sgpd
		}
	}
	return nil
}

// resolveSbgp expands one seig sbgp box into protection runs relative to the start of the current
// fragment or non-fragmented track. insideFragment selects the index space: traf sbgp indices above
// 65536 address the local sgpd, while stbl indices start at 1. The runs cover at most nrSamples;
// appendRuns adds a default run for any samples left uncovered.
func (b *ProtectionPlanBuilder) resolveSbgp(sbgp *SbgpBox, sgpd *SgpdBox, nrSamples uint32, insideFragment bool) ([]protectionRun, error) {
	if sbgp.GroupingType != "seig" {
		return nil, fmt.Errorf("sbgp has grouping type %q, want seig", sbgp.GroupingType)
	}
	if len(sbgp.SampleCounts) != len(sbgp.GroupDescriptionIndices) {
		return nil, fmt.Errorf("seig sbgp has %d sample counts but %d group description indices",
			len(sbgp.SampleCounts), len(sbgp.GroupDescriptionIndices))
	}
	runs := make([]protectionRun, 0, len(sbgp.SampleCounts))
	var covered uint32
	for i, count := range sbgp.SampleCounts {
		if count == 0 {
			return nil, fmt.Errorf("seig sbgp entry %d has sample count 0", i+1)
		}
		covered += count
		if covered > nrSamples {
			return nil, fmt.Errorf("seig sbgp covers %d samples, but only %d samples are present", covered, nrSamples)
		}
		prot, err := b.resolveGroupDescription(sbgp.GroupDescriptionIndices[i], sgpd, insideFragment)
		if err != nil {
			return nil, fmt.Errorf("seig sbgp entry %d: %w", i+1, err)
		}
		runs = append(runs, protectionRun{count: count, prot: prot})
	}
	return runs, nil
}

// resolveGroupDescription turns one group description index of an sbgp entry into a SampleProtection.
// Index 0 means the tenc default. In a traf, indices 1..65535 address the moov-level (stbl) sgpd box,
// 65536 is reserved, and indices above 65536 (sbgpInsideOffset) address the traf's own sgpd box,
// one-based after the offset (ISO/IEC 14496-12 8.9.4). In a stbl, every positive index is one-based
// into that stbl sgpd box.
func (b *ProtectionPlanBuilder) resolveGroupDescription(index uint32, sgpd *SgpdBox, insideFragment bool) (SampleProtection, error) {
	if index == 0 {
		return b.defaultProtection, nil
	}
	if insideFragment && index < sbgpInsideOffset {
		// 1..65535 address the sample group description box in the moov.
		return b.resolveFromSgpd(index, b.moovSgpd, "moov-level seig sgpd")
	}
	if insideFragment {
		if index == sbgpInsideOffset {
			return SampleProtection{}, fmt.Errorf(
				"group description index %d is the reserved value 65536 in a fragment", index)
		}
		index -= sbgpInsideOffset
	}
	return b.resolveFromSgpd(index, sgpd, "fragment seig sgpd")
}

// resolveFromSgpd resolves a 1-based entry index from an seig sgpd box.
func (b *ProtectionPlanBuilder) resolveFromSgpd(index uint32, sgpd *SgpdBox, boxRole string) (SampleProtection, error) {
	if sgpd == nil || sgpd.GroupingType != "seig" {
		return SampleProtection{}, fmt.Errorf("group description index %d refers to a missing %s box", index, boxRole)
	}
	if index > uint32(len(sgpd.SampleGroupEntries)) {
		return SampleProtection{}, fmt.Errorf("group description index %d has no entry in %s with %d entries",
			index, boxRole, len(sgpd.SampleGroupEntries))
	}
	seig, ok := sgpd.SampleGroupEntries[index-1].(*SeigSampleGroupEntry)
	if !ok {
		return SampleProtection{}, fmt.Errorf("%s entry %d is not a seig sample group entry", boxRole, index)
	}
	prot, err := protectionFromSeig(seig)
	if err != nil {
		return SampleProtection{}, fmt.Errorf("%s entry %d: %w", boxRole, index, err)
	}
	return prot, nil
}

// appendRuns appends the sbgp runs and then a default run for any samples they do not cover.
// Consecutive runs with identical effective protection are coalesced into one range.
func (b *ProtectionPlanBuilder) appendRuns(runs []protectionRun, nrSamples uint32) {
	var covered uint32
	for _, run := range runs {
		b.appendRun(run.prot, run.count)
		covered += run.count
	}
	if covered < nrSamples {
		b.appendRun(b.defaultProtection, nrSamples-covered)
	}
}

// appendRun appends one protection run of nrSamples samples, coalescing it with the previous range
// when the effective protection is identical.
func (b *ProtectionPlanBuilder) appendRun(prot SampleProtection, nrSamples uint32) {
	if nrSamples == 0 {
		return
	}
	first := b.nextSampleNr + 1
	last := first + nrSamples - 1
	b.nextSampleNr = last
	prot.FirstSampleNr = first
	prot.LastSampleNr = last
	if n := len(b.plan); n > 0 && sameProtection(b.plan[n-1], prot) {
		b.plan[n-1].LastSampleNr = last
		return
	}
	b.plan = append(b.plan, prot)
}

// sameProtection reports whether two ranges carry the same effective protection, ignoring their
// sample number bounds.
func sameProtection(a, c SampleProtection) bool {
	return a.IsEncrypted == c.IsEncrypted &&
		a.PerSampleIVSize == c.PerSampleIVSize &&
		a.CryptByteBlock == c.CryptByteBlock &&
		a.SkipByteBlock == c.SkipByteBlock &&
		a.KID.Equal(c.KID) &&
		bytes.Equal(a.ConstantIV, c.ConstantIV)
}

// protectionFromTenc maps a tenc box to its effective SampleProtection.
func protectionFromTenc(tenc *TencBox) (SampleProtection, error) {
	prot := SampleProtection{
		PerSampleIVSize: tenc.DefaultPerSampleIVSize,
		ConstantIV:      tenc.DefaultConstantIV,
		CryptByteBlock:  tenc.DefaultCryptByteBlock,
		SkipByteBlock:   tenc.DefaultSkipByteBlock,
	}
	if tenc.DefaultIsProtected == 0 {
		return prot, nil
	}
	if len(tenc.DefaultKID) != 16 || isZeroUUID(tenc.DefaultKID) {
		return SampleProtection{}, fmt.Errorf("protected track has no valid default KID")
	}
	prot.IsEncrypted = true
	prot.KID = tenc.DefaultKID
	if tenc.DefaultPerSampleIVSize == 0 {
		if len(tenc.DefaultConstantIV) == 0 {
			return SampleProtection{}, fmt.Errorf("protected track has neither per-sample IV size nor constant IV")
		}
	} else if tenc.DefaultPerSampleIVSize != 8 && tenc.DefaultPerSampleIVSize != 16 {
		return SampleProtection{}, fmt.Errorf("invalid default per-sample IV size %d", tenc.DefaultPerSampleIVSize)
	}
	return prot, nil
}

// protectionFromSeig maps a seig sample group entry to its effective SampleProtection.
func protectionFromSeig(seig *SeigSampleGroupEntry) (SampleProtection, error) {
	prot := SampleProtection{
		PerSampleIVSize: seig.PerSampleIVSize,
		ConstantIV:      seig.ConstantIV,
		CryptByteBlock:  seig.CryptByteBlock,
		SkipByteBlock:   seig.SkipByteBlock,
	}
	if seig.IsProtected > 1 {
		return SampleProtection{}, fmt.Errorf("invalid isProtected value %d", seig.IsProtected)
	}
	if seig.IsProtected == 0 {
		// Samples explicitly left in the clear: any KID or IV fields are not effective.
		return prot, nil
	}
	if len(seig.KID) != 16 || isZeroUUID(seig.KID) {
		return SampleProtection{}, fmt.Errorf("protected seig entry has no valid KID")
	}
	prot.IsEncrypted = true
	prot.KID = seig.KID
	if seig.PerSampleIVSize == 0 {
		if len(seig.ConstantIV) == 0 {
			return SampleProtection{}, fmt.Errorf("protected seig entry has neither per-sample IV size nor constant IV")
		}
	} else if seig.PerSampleIVSize != 8 && seig.PerSampleIVSize != 16 {
		return SampleProtection{}, fmt.Errorf("invalid per-sample IV size %d", seig.PerSampleIVSize)
	}
	return prot, nil
}

// isZeroUUID reports whether id is 16 zero bytes. A protected entry must not carry the zero KID.
func isZeroUUID(id UUID) bool {
	if len(id) != 16 {
		return false
	}
	for _, b := range id {
		if b != 0 {
			return false
		}
	}
	return true
}

// fragmentSampleCount returns the total number of samples in the trun boxes of traf.
func fragmentSampleCount(traf *TrafBox) uint32 {
	var nr uint32
	for _, trun := range traf.Truns {
		nr += trun.SampleCount()
	}
	return nr
}

// findSeigSbgp returns the first seig sbgp box, or nil.
func findSeigSbgp(sbgps []*SbgpBox) *SbgpBox {
	for _, sbgp := range sbgps {
		if sbgp.GroupingType == "seig" {
			return sbgp
		}
	}
	return nil
}

// findSeigSgpd returns the first seig sgpd box, or nil.
func findSeigSgpd(sgpds []*SgpdBox) *SgpdBox {
	for _, sgpd := range sgpds {
		if sgpd.GroupingType == "seig" {
			return sgpd
		}
	}
	return nil
}

// countSeigSbgp counts the seig sbgp boxes among children.
func countSeigSbgp(children []Box) int {
	n := 0
	for _, child := range children {
		if sbgp, ok := child.(*SbgpBox); ok && sbgp.GroupingType == "seig" {
			n++
		}
	}
	return n
}

// ProtectionPlan returns the effective per-sample protection ranges of the track with trackID in f.
// It expands the tenc default KID and IV settings with the seig sbgp/sgpd mappings of the stbl and of
// every fragment, with sample numbers continuous across fragments. Only box metadata is read.
func (f *File) ProtectionPlan(trackID uint32) ([]SampleProtection, error) {
	var moov *MoovBox
	switch {
	case f.Init != nil:
		moov = f.Init.Moov
	case f.Moov != nil:
		moov = f.Moov
	default:
		return nil, fmt.Errorf("file has no moov box")
	}
	trak, tenc, err := trackTenc(moov, trackID)
	if err != nil {
		return nil, err
	}
	var moovSgpd *SgpdBox
	if trak != nil {
		if stbl, stblErr := trak.getSampleTable(); stblErr == nil {
			moovSgpd = findSeigSgpd(stbl.Sgpds)
		}
	}
	var builder ProtectionPlanBuilder
	if err := builder.InitWithSampleTable(trackID, tenc, moovSgpd); err != nil {
		return nil, err
	}
	if f.IsFragmented() {
		for _, seg := range f.Segments {
			for _, frag := range seg.Fragments {
				if err := builder.AddFragment(frag); err != nil {
					return nil, err
				}
			}
		}
	} else if trak != nil {
		if err := builder.AddNonFragmentedTrack(trak); err != nil {
			return nil, err
		}
	}
	return builder.Plan(), nil
}

// trackTenc returns the trak and its tenc box for trackID. The tenc box is nil for an unprotected track.
func trackTenc(moov *MoovBox, trackID uint32) (*TrakBox, *TencBox, error) {
	for _, trak := range moov.Traks {
		if trak.Tkhd == nil || trak.Tkhd.TrackID != trackID {
			continue
		}
		sinf := moov.GetSinf(trackID)
		if sinf == nil || sinf.Schi == nil {
			return trak, nil, nil
		}
		return trak, sinf.Schi.Tenc, nil
	}
	return nil, nil, fmt.Errorf("no track with trackID=%d", trackID)
}

// WriteInfo writes the plan to w as one line per sample range.
func (b *ProtectionPlanBuilder) WriteInfo(w io.Writer, indent string) error {
	for _, p := range b.plan {
		if !p.IsEncrypted {
			if _, err := fmt.Fprintf(w, "%ssamples %d-%d: unencrypted\n", indent, p.FirstSampleNr, p.LastSampleNr); err != nil {
				return err
			}
			continue
		}
		ivMode := fmt.Sprintf("per-sample IV size %d", p.PerSampleIVSize)
		if p.PerSampleIVSize == 0 {
			ivMode = "constant IV"
		}
		if _, err := fmt.Fprintf(w, "%ssamples %d-%d: KID=%s, %s\n",
			indent, p.FirstSampleNr, p.LastSampleNr, p.KID, ivMode); err != nil {
			return err
		}
	}
	return nil
}
