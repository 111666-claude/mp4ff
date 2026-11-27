package mp4_test

import (
	"bytes"
	"encoding/hex"
	"os"
	"strings"
	"testing"

	"github.com/Eyevinn/mp4ff/bits"
	"github.com/Eyevinn/mp4ff/mp4"
)

func mustUUID(t *testing.T, h string) mp4.UUID {
	t.Helper()
	u, err := mp4.NewUUIDFromString(h)
	if err != nil {
		t.Fatalf("bad UUID %q: %v", h, err)
	}
	return u
}

// seigSgpd builds an seig sgpd box whose default length matches its entries, as moof_enc.m4s carries.
// All entries must have the same size; seig entries with per-sample IVs are 20 bytes, entries with a
// constant IV or isProtected=0 differ, so the helper takes the computed length.
func seigSgpd(defaultLength uint32, entries ...*mp4.SeigSampleGroupEntry) *mp4.SgpdBox {
	sgEntries := make([]mp4.SampleGroupEntry, 0, len(entries))
	for _, e := range entries {
		sgEntries = append(sgEntries, e)
	}
	return &mp4.SgpdBox{
		Version:            1,
		GroupingType:       "seig",
		DefaultLength:      defaultLength,
		SampleGroupEntries: sgEntries,
	}
}

func protectedSeig(kid mp4.UUID, ivSize byte) *mp4.SeigSampleGroupEntry {
	return &mp4.SeigSampleGroupEntry{IsProtected: 1, PerSampleIVSize: ivSize, KID: kid}
}

func constantIVSeig(kid mp4.UUID, iv []byte) *mp4.SeigSampleGroupEntry {
	return &mp4.SeigSampleGroupEntry{IsProtected: 1, PerSampleIVSize: 0, KID: kid, ConstantIV: iv}
}

func unprotectedSeig() *mp4.SeigSampleGroupEntry {
	return &mp4.SeigSampleGroupEntry{IsProtected: 0}
}

// TestProtectionPlanKeyRotation is the acceptance case from the feature request: the first two
// samples use the tenc default KID A and the third sample belongs to an seig group with KID B, so the
// plan reads A, A, B. The fragment is built with fixed boxes, then encoded and decoded again through
// both decode paths, and the plan must stay identical.
func TestProtectionPlanKeyRotation(t *testing.T) {
	kidA := mustUUID(t, "10000000000000000000000000000001")
	kidB := mustUUID(t, "20000000000000000000000000000002")
	const trackID = 1
	tenc := &mp4.TencBox{
		Version:                0,
		DefaultIsProtected:     1,
		DefaultPerSampleIVSize: 8,
		DefaultKID:             kidA,
	}
	sgpd := seigSgpd(20, protectedSeig(kidB, 16))
	// First two samples keep the tenc default (index 0), the third uses seig entry 1 (KID B).
	sbgp := &mp4.SbgpBox{
		Version:      0,
		GroupingType: "seig",
		SampleCounts: []uint32{2, 1},
		GroupDescriptionIndices: []uint32{
			0, mp4.SbgpInsideFragmentIndex(1),
		},
	}

	var builder mp4.ProtectionPlanBuilder
	if err := builder.Init(trackID, tenc); err != nil {
		t.Fatal(err)
	}
	frag := rotationFragment(t, trackID, 3, sbgp, sgpd)
	if err := builder.AddFragment(frag); err != nil {
		t.Fatal(err)
	}
	want := []mp4.SampleProtection{
		{FirstSampleNr: 1, LastSampleNr: 2, IsEncrypted: true, KID: kidA, PerSampleIVSize: 8},
		{FirstSampleNr: 3, LastSampleNr: 3, IsEncrypted: true, KID: kidB, PerSampleIVSize: 16},
	}
	assertPlan(t, builder.Plan(), want)

	// Encode the moof to fixed bytes and decode it again with both decode paths.
	frag.SetTrunDataOffsets()
	var buf bytes.Buffer
	if err := frag.Moof.Encode(&buf); err != nil {
		t.Fatal(err)
	}
	encoded := buf.Bytes()
	decodeReader := func(data []byte) (*mp4.Fragment, error) {
		box, err := mp4.DecodeBox(0, bytes.NewReader(data))
		if err != nil {
			return nil, err
		}
		return &mp4.Fragment{Moof: box.(*mp4.MoofBox)}, nil
	}
	decodeSR := func(data []byte) (*mp4.Fragment, error) {
		box, err := mp4.DecodeBoxSR(0, bits.NewFixedSliceReader(data))
		if err != nil {
			return nil, err
		}
		return &mp4.Fragment{Moof: box.(*mp4.MoofBox)}, nil
	}
	for _, decode := range []func([]byte) (*mp4.Fragment, error){decodeReader, decodeSR} {
		decodedFrag, err := decode(encoded)
		if err != nil {
			t.Fatal(err)
		}
		var rebuilt mp4.ProtectionPlanBuilder
		if err := rebuilt.Init(trackID, tenc); err != nil {
			t.Fatal(err)
		}
		if err := rebuilt.AddFragment(decodedFrag); err != nil {
			t.Fatal(err)
		}
		assertPlan(t, rebuilt.Plan(), want)
	}
}

// rotationFragment builds a fragment of nrSamples samples of trackID carrying the given seig boxes.
// The sample sizes are fixed so the boxes and trun layout are deterministic.
func rotationFragment(t *testing.T, trackID, nrSamples uint32, sbgp *mp4.SbgpBox, sgpd *mp4.SgpdBox) *mp4.Fragment {
	t.Helper()
	frag, err := mp4.CreateFragment(1, trackID)
	if err != nil {
		t.Fatal(err)
	}
	traf := frag.Moof.Traf
	if sgpd != nil {
		if err := traf.AddChild(sgpd); err != nil {
			t.Fatal(err)
		}
	}
	if sbgp != nil {
		if err := traf.AddChild(sbgp); err != nil {
			t.Fatal(err)
		}
	}
	for i := uint32(0); i < nrSamples; i++ {
		frag.AddSample(mp4.Sample{Dur: 1024, Size: 100}, uint64(i)*1024)
	}
	return frag
}

func assertPlan(t *testing.T, got, want []mp4.SampleProtection) {
	t.Helper()
	if len(got) != len(want) {
		t.Fatalf("plan has %d ranges, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		g, w := got[i], want[i]
		if g.FirstSampleNr != w.FirstSampleNr || g.LastSampleNr != w.LastSampleNr ||
			g.IsEncrypted != w.IsEncrypted || g.PerSampleIVSize != w.PerSampleIVSize ||
			!g.KID.Equal(w.KID) {
			t.Errorf("range %d = %+v, want %+v", i, g, w)
		}
	}
}

// TestProtectionPlanDefaultsAndCoalescing checks that fragments without seig boxes use the tenc
// default for every sample, and that adjacent runs with the same effective protection merge.
func TestProtectionPlanDefaultsAndCoalescing(t *testing.T) {
	kidA := mustUUID(t, "10000000000000000000000000000001")
	const trackID = 7
	tenc := &mp4.TencBox{DefaultIsProtected: 1, DefaultPerSampleIVSize: 8, DefaultKID: kidA}
	var builder mp4.ProtectionPlanBuilder
	if err := builder.Init(trackID, tenc); err != nil {
		t.Fatal(err)
	}
	// First fragment: default only. Second fragment: an seig entry pointing back at KID A,
	// which must coalesce with the default run across the fragment boundary.
	frag1 := rotationFragment(t, trackID, 2, nil, nil)
	sgpd := seigSgpd(20, protectedSeig(kidA, 8))
	sbgp := &mp4.SbgpBox{
		GroupingType: "seig", SampleCounts: []uint32{1},
		GroupDescriptionIndices: []uint32{mp4.SbgpInsideFragmentIndex(1)},
	}
	frag2 := rotationFragment(t, trackID, 1, sbgp, sgpd)
	if err := builder.AddFragment(frag1); err != nil {
		t.Fatal(err)
	}
	if err := builder.AddFragment(frag2); err != nil {
		t.Fatal(err)
	}
	want := []mp4.SampleProtection{
		{FirstSampleNr: 1, LastSampleNr: 3, IsEncrypted: true, KID: kidA, PerSampleIVSize: 8},
	}
	assertPlan(t, builder.Plan(), want)
}

// TestProtectionPlanMultipleRuns covers several sbgp runs in one fragment, including an explicit
// index-0 default run and a trailing default run for samples the sbgp does not cover.
func TestProtectionPlanMultipleRuns(t *testing.T) {
	kidA := mustUUID(t, "10000000000000000000000000000001")
	kidB := mustUUID(t, "20000000000000000000000000000002")
	const trackID = 1
	tenc := &mp4.TencBox{DefaultIsProtected: 1, DefaultPerSampleIVSize: 8, DefaultKID: kidA}
	sgpd := seigSgpd(20, protectedSeig(kidB, 16))
	sbgp := &mp4.SbgpBox{
		GroupingType: "seig",
		SampleCounts: []uint32{2, 1, 2},
		// default run, local sgpd entry 1, another default run; 2 samples stay uncovered.
		GroupDescriptionIndices: []uint32{0, mp4.SbgpInsideFragmentIndex(1), 0},
	}
	var builder mp4.ProtectionPlanBuilder
	if err := builder.Init(trackID, tenc); err != nil {
		t.Fatal(err)
	}
	frag := rotationFragment(t, trackID, 7, sbgp, sgpd)
	if err := builder.AddFragment(frag); err != nil {
		t.Fatal(err)
	}
	want := []mp4.SampleProtection{
		{FirstSampleNr: 1, LastSampleNr: 2, IsEncrypted: true, KID: kidA, PerSampleIVSize: 8},
		{FirstSampleNr: 3, LastSampleNr: 3, IsEncrypted: true, KID: kidB, PerSampleIVSize: 16},
		{FirstSampleNr: 4, LastSampleNr: 7, IsEncrypted: true, KID: kidA, PerSampleIVSize: 8},
	}
	assertPlan(t, builder.Plan(), want)
}

// TestProtectionPlanUnencryptedSamples checks that an isProtected=0 seig entry marks samples as
// unencrypted with no KID, even on an otherwise encrypted track.
func TestProtectionPlanUnencryptedSamples(t *testing.T) {
	kidA := mustUUID(t, "10000000000000000000000000000001")
	const trackID = 1
	tenc := &mp4.TencBox{DefaultIsProtected: 1, DefaultPerSampleIVSize: 8, DefaultKID: kidA}
	entry := unprotectedSeig()
	sgpd := seigSgpd(uint32(entry.Size()), entry)
	sbgp := &mp4.SbgpBox{
		GroupingType: "seig", SampleCounts: []uint32{2},
		GroupDescriptionIndices: []uint32{mp4.SbgpInsideFragmentIndex(1)},
	}
	var builder mp4.ProtectionPlanBuilder
	if err := builder.Init(trackID, tenc); err != nil {
		t.Fatal(err)
	}
	frag := rotationFragment(t, trackID, 4, sbgp, sgpd)
	if err := builder.AddFragment(frag); err != nil {
		t.Fatal(err)
	}
	want := []mp4.SampleProtection{
		{FirstSampleNr: 1, LastSampleNr: 2, IsEncrypted: false},
		{FirstSampleNr: 3, LastSampleNr: 4, IsEncrypted: true, KID: kidA, PerSampleIVSize: 8},
	}
	assertPlan(t, builder.Plan(), want)
}

// TestProtectionPlanConstantIV checks the constant-IV path (perSampleIVSize 0) for both tenc and seig.
func TestProtectionPlanConstantIV(t *testing.T) {
	kidA := mustUUID(t, "10000000000000000000000000000001")
	kidB := mustUUID(t, "20000000000000000000000000000002")
	const trackID = 1
	constIV := []byte{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16}
	tenc := &mp4.TencBox{
		Version: 1, DefaultIsProtected: 1, DefaultPerSampleIVSize: 0,
		DefaultKID: kidA, DefaultConstantIV: constIV,
	}
	var builder mp4.ProtectionPlanBuilder
	if err := builder.Init(trackID, tenc); err != nil {
		t.Fatal(err)
	}
	if err := builder.AddFragment(rotationFragment(t, trackID, 2, nil, nil)); err != nil {
		t.Fatal(err)
	}
	plan := builder.Plan()
	if len(plan) != 1 || !plan[0].IsEncrypted || plan[0].PerSampleIVSize != 0 ||
		!plan[0].KID.Equal(kidA) || !bytes.Equal(plan[0].ConstantIV, constIV) {
		t.Fatalf("constant IV plan wrong: %+v", plan)
	}

	// A seig constant-IV entry with another KID applies to the second sample only.
	entry := constantIVSeig(kidB, constIV)
	sgpd := seigSgpd(uint32(entry.Size()), entry)
	sbgp := &mp4.SbgpBox{
		GroupingType: "seig", SampleCounts: []uint32{1, 1},
		GroupDescriptionIndices: []uint32{0, mp4.SbgpInsideFragmentIndex(1)},
	}
	var builder2 mp4.ProtectionPlanBuilder
	if err := builder2.Init(trackID, tenc); err != nil {
		t.Fatal(err)
	}
	frag2 := rotationFragment(t, trackID, 2, sbgp, sgpd)
	if err := builder2.AddFragment(frag2); err != nil {
		t.Fatal(err)
	}
	if p := builder2.Plan(); len(p) != 2 || !p[0].KID.Equal(kidA) || p[0].PerSampleIVSize != 0 ||
		!p[1].KID.Equal(kidB) || p[1].PerSampleIVSize != 0 ||
		!bytes.Equal(p[1].ConstantIV, constIV) {
		t.Fatalf("seig constant IV plan wrong: %+v", p)
	}
}

// TestProtectionPlanUnprotectedTenc checks a tenc with defaultIsProtected=0.
func TestProtectionPlanUnprotectedTenc(t *testing.T) {
	const trackID = 1
	tenc := &mp4.TencBox{DefaultIsProtected: 0}
	var builder mp4.ProtectionPlanBuilder
	if err := builder.Init(trackID, tenc); err != nil {
		t.Fatal(err)
	}
	if err := builder.AddFragment(rotationFragment(t, trackID, 3, nil, nil)); err != nil {
		t.Fatal(err)
	}
	want := []mp4.SampleProtection{{FirstSampleNr: 1, LastSampleNr: 3, IsEncrypted: false}}
	assertPlan(t, builder.Plan(), want)
}

// TestProtectionPlanErrors covers the malformed declarations the feature must reject explicitly.
func TestProtectionPlanErrors(t *testing.T) {
	kidA := mustUUID(t, "10000000000000000000000000000001")
	kidB := mustUUID(t, "20000000000000000000000000000002")
	const trackID = 1
	goodTenc := func() *mp4.TencBox {
		return &mp4.TencBox{DefaultIsProtected: 1, DefaultPerSampleIVSize: 8, DefaultKID: kidA}
	}
	zeroKID := mp4.UUID(make([]byte, 16))

	cases := []struct {
		name    string
		tenc    *mp4.TencBox
		sbgp    *mp4.SbgpBox
		sgpd    *mp4.SgpdBox
		samples uint32
		wantSub string
	}{
		{
			name:    "tenc invalid isProtected",
			tenc:    &mp4.TencBox{DefaultIsProtected: 2, DefaultPerSampleIVSize: 8, DefaultKID: kidA},
			samples: 1, wantSub: "defaultIsProtected",
		},
		{
			name:    "tenc protected zero KID",
			tenc:    &mp4.TencBox{DefaultIsProtected: 1, DefaultPerSampleIVSize: 8, DefaultKID: zeroKID},
			samples: 1, wantSub: "default KID",
		},
		{
			name:    "tenc bad IV size",
			tenc:    &mp4.TencBox{DefaultIsProtected: 1, DefaultPerSampleIVSize: 7, DefaultKID: kidA},
			samples: 1, wantSub: "IV size",
		},
		{
			name:    "tenc constant IV missing",
			tenc:    &mp4.TencBox{DefaultIsProtected: 1, DefaultPerSampleIVSize: 0, DefaultKID: kidA},
			samples: 1, wantSub: "constant IV",
		},
		{
			name: "missing sgpd",
			tenc: goodTenc(),
			sbgp: &mp4.SbgpBox{
				GroupingType: "seig", SampleCounts: []uint32{1},
				GroupDescriptionIndices: []uint32{mp4.SbgpInsideFragmentIndex(1)},
			},
			samples: 1, wantSub: "missing fragment seig sgpd",
		},
		{
			name: "group index out of range",
			tenc: goodTenc(),
			sbgp: &mp4.SbgpBox{
				GroupingType: "seig", SampleCounts: []uint32{1},
				GroupDescriptionIndices: []uint32{mp4.SbgpInsideFragmentIndex(2)},
			},
			sgpd:    seigSgpd(20, protectedSeig(kidB, 8)),
			samples: 1, wantSub: "no entry",
		},
		{
			name: "reserved fragment index",
			tenc: goodTenc(),
			sbgp: &mp4.SbgpBox{
				GroupingType: "seig", SampleCounts: []uint32{1},
				GroupDescriptionIndices: []uint32{65536},
			},
			sgpd:    seigSgpd(20, protectedSeig(kidB, 8)),
			samples: 1, wantSub: "reserved",
		},
		{
			name: "moov-level index without moov sgpd",
			tenc: goodTenc(),
			sbgp: &mp4.SbgpBox{
				GroupingType: "seig", SampleCounts: []uint32{1},
				GroupDescriptionIndices: []uint32{1},
			},
			sgpd:    seigSgpd(20, protectedSeig(kidB, 8)),
			samples: 1, wantSub: "missing moov-level seig sgpd",
		},
		{
			name: "sample count mismatch",
			tenc: goodTenc(),
			sbgp: &mp4.SbgpBox{
				GroupingType: "seig", SampleCounts: []uint32{5},
				GroupDescriptionIndices: []uint32{mp4.SbgpInsideFragmentIndex(1)},
			},
			sgpd:    seigSgpd(20, protectedSeig(kidB, 8)),
			samples: 2, wantSub: "covers 5 samples",
		},
		{
			name: "zero sample count",
			tenc: goodTenc(),
			sbgp: &mp4.SbgpBox{
				GroupingType: "seig", SampleCounts: []uint32{0},
				GroupDescriptionIndices: []uint32{mp4.SbgpInsideFragmentIndex(1)},
			},
			sgpd:    seigSgpd(20, protectedSeig(kidB, 8)),
			samples: 2, wantSub: "sample count 0",
		},
		{
			name: "bad seig KID",
			tenc: goodTenc(),
			sbgp: &mp4.SbgpBox{
				GroupingType: "seig", SampleCounts: []uint32{1},
				GroupDescriptionIndices: []uint32{mp4.SbgpInsideFragmentIndex(1)},
			},
			sgpd:    seigSgpd(20, protectedSeig(zeroKID, 8)),
			samples: 1, wantSub: "no valid KID",
		},
		{
			name: "seig bad isProtected",
			tenc: goodTenc(),
			sbgp: &mp4.SbgpBox{
				GroupingType: "seig", SampleCounts: []uint32{1},
				GroupDescriptionIndices: []uint32{mp4.SbgpInsideFragmentIndex(1)},
			},
			sgpd: seigSgpd(20, &mp4.SeigSampleGroupEntry{
				IsProtected: 3, PerSampleIVSize: 8, KID: kidB,
			}),
			samples: 1, wantSub: "isProtected",
		},
		{
			name: "seig IV missing",
			tenc: goodTenc(),
			sbgp: &mp4.SbgpBox{
				GroupingType: "seig", SampleCounts: []uint32{1},
				GroupDescriptionIndices: []uint32{mp4.SbgpInsideFragmentIndex(1)},
			},
			sgpd: seigSgpd(20, &mp4.SeigSampleGroupEntry{
				IsProtected: 1, PerSampleIVSize: 0, KID: kidB,
			}),
			samples: 1, wantSub: "constant IV",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var builder mp4.ProtectionPlanBuilder
			err := builder.Init(trackID, c.tenc)
			if err == nil {
				err = builder.AddFragment(rotationFragment(t, trackID, c.samples, c.sbgp, c.sgpd))
			}
			if err == nil || !strings.Contains(err.Error(), c.wantSub) {
				t.Fatalf("got error %v, want one containing %q", err, c.wantSub)
			}
		})
	}
}

// TestProtectionPlanConflictingSbgp checks that two seig sbgp boxes in one traf are rejected.
func TestProtectionPlanConflictingSbgp(t *testing.T) {
	kidA := mustUUID(t, "10000000000000000000000000000001")
	const trackID = 1
	tenc := &mp4.TencBox{DefaultIsProtected: 1, DefaultPerSampleIVSize: 8, DefaultKID: kidA}
	frag := rotationFragment(t, trackID, 2,
		&mp4.SbgpBox{
			GroupingType: "seig", SampleCounts: []uint32{1},
			GroupDescriptionIndices: []uint32{0},
		},
		nil)
	// Add a second seig sbgp straight into the traf children.
	if err := frag.Moof.Traf.AddChild(&mp4.SbgpBox{
		GroupingType: "seig", SampleCounts: []uint32{1},
		GroupDescriptionIndices: []uint32{0},
	}); err != nil {
		t.Fatal(err)
	}
	var builder mp4.ProtectionPlanBuilder
	if err := builder.Init(trackID, tenc); err != nil {
		t.Fatal(err)
	}
	err := builder.AddFragment(frag)
	if err == nil || !strings.Contains(err.Error(), "at most one") {
		t.Fatalf("got error %v, want one about multiple seig sbgp boxes", err)
	}
}

// TestProtectionPlanSkipsOtherTracks checks that fragments without the builder's track add nothing
// and that sample numbering stays continuous across the fragments that do carry the track.
func TestProtectionPlanSkipsOtherTracks(t *testing.T) {
	kidA := mustUUID(t, "10000000000000000000000000000001")
	const trackID = 1
	tenc := &mp4.TencBox{DefaultIsProtected: 1, DefaultPerSampleIVSize: 8, DefaultKID: kidA}
	var builder mp4.ProtectionPlanBuilder
	if err := builder.Init(trackID, tenc); err != nil {
		t.Fatal(err)
	}
	other := rotationFragment(t, 99, 2, nil, nil)
	if err := builder.AddFragment(other); err != nil {
		t.Fatal(err)
	}
	if len(builder.Plan()) != 0 {
		t.Fatalf("plan for absent track should be empty, got %+v", builder.Plan())
	}
	if err := builder.AddFragment(rotationFragment(t, trackID, 2, nil, nil)); err != nil {
		t.Fatal(err)
	}
	want := []mp4.SampleProtection{
		{FirstSampleNr: 1, LastSampleNr: 2, IsEncrypted: true, KID: kidA, PerSampleIVSize: 8},
	}
	assertPlan(t, builder.Plan(), want)
}

// TestProtectionPlanOnRealEncryptedFile runs the plan against an init segment and a segment that
// were encrypted with the library's own FragmentEncryptor, then carries a rotated KID in an seig
// group. It verifies the plan after a full encode/decode round trip, so both real encryption and
// fixed boxes are exercised.
func TestProtectionPlanOnRealEncryptedFile(t *testing.T) {
	kidA := mustUUID(t, "10000000000000000000000000000001")
	kidB := mustUUID(t, "20000000000000000000000000000002")
	key, _ := hex.DecodeString("00112233445566778899aabbccddeeff")
	iv, _ := hex.DecodeString("7766554433221100")

	initFile, err := mp4.DecodeFile(mustOpen(t, "testdata/init.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	ipd, err := mp4.InitProtect(initFile.Init, key, iv, "cenc", kidA, nil)
	if err != nil {
		t.Fatal(err)
	}
	segFile, err := mp4.DecodeFile(mustOpen(t, "testdata/1.m4s"))
	if err != nil {
		t.Fatal(err)
	}
	for _, seg := range segFile.Segments {
		for _, frag := range seg.Fragments {
			if _, err := mp4.EncryptFragment(frag, key, iv, ipd); err != nil {
				t.Fatal(err)
			}
		}
	}
	// The encrypted segment has 60 samples. The first two keep KID A, then rotate to KID B.
	traf := segFile.Segments[0].Fragments[0].Moof.Traf
	sgpd := seigSgpd(20, protectedSeig(kidB, 8))
	sbgp := &mp4.SbgpBox{
		GroupingType: "seig",
		SampleCounts: []uint32{2, 58},
		// First run: tenc default (index 0). Second run: local seig entry 1 (KID B).
		GroupDescriptionIndices: []uint32{0, mp4.SbgpInsideFragmentIndex(1)},
	}
	if err := traf.AddChild(sgpd); err != nil {
		t.Fatal(err)
	}
	if err := traf.AddChild(sbgp); err != nil {
		t.Fatal(err)
	}

	// Combine init and the encrypted segment into one file and round-trip it.
	var combined bytes.Buffer
	if err := initFile.Encode(&combined); err != nil {
		t.Fatal(err)
	}
	if err := segFile.Encode(&combined); err != nil {
		t.Fatal(err)
	}
	decoded, err := mp4.DecodeFile(bytes.NewReader(combined.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	trackID := ipd.Trex.TrackID
	plan, err := decoded.ProtectionPlan(trackID)
	if err != nil {
		t.Fatal(err)
	}
	want := []mp4.SampleProtection{
		{FirstSampleNr: 1, LastSampleNr: 2, IsEncrypted: true, KID: kidA, PerSampleIVSize: 8},
		{FirstSampleNr: 3, LastSampleNr: 60, IsEncrypted: true, KID: kidB, PerSampleIVSize: 8},
	}
	assertPlan(t, plan, want)

	// The SliceReader decode path must give the same plan.
	decodedSR, err := mp4.DecodeFileSR(bits.NewFixedSliceReader(combined.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	planSR, err := decodedSR.ProtectionPlan(trackID)
	if err != nil {
		t.Fatal(err)
	}
	assertPlan(t, planSR, want)
}

// TestProtectionPlanNoTenc checks a plain (unencrypted) track: every sample is unencrypted, and an
// seig entry can still turn individual samples encrypted without a tenc default.
func TestProtectionPlanNoTenc(t *testing.T) {
	kidB := mustUUID(t, "20000000000000000000000000000002")
	const trackID = 1
	var builder mp4.ProtectionPlanBuilder
	if err := builder.Init(trackID, nil); err != nil {
		t.Fatal(err)
	}
	if err := builder.AddFragment(rotationFragment(t, trackID, 3, nil, nil)); err != nil {
		t.Fatal(err)
	}
	want := []mp4.SampleProtection{{FirstSampleNr: 1, LastSampleNr: 3, IsEncrypted: false}}
	assertPlan(t, builder.Plan(), want)

	// An seig entry turns the first sample encrypted even without a tenc default.
	sgpd := seigSgpd(20, protectedSeig(kidB, 8))
	sbgp := &mp4.SbgpBox{
		GroupingType: "seig", SampleCounts: []uint32{1},
		GroupDescriptionIndices: []uint32{mp4.SbgpInsideFragmentIndex(1)},
	}
	var builder2 mp4.ProtectionPlanBuilder
	if err := builder2.Init(trackID, nil); err != nil {
		t.Fatal(err)
	}
	if err := builder2.AddFragment(rotationFragment(t, trackID, 2, sbgp, sgpd)); err != nil {
		t.Fatal(err)
	}
	want2 := []mp4.SampleProtection{
		{FirstSampleNr: 1, LastSampleNr: 1, IsEncrypted: true, KID: kidB, PerSampleIVSize: 8},
		{FirstSampleNr: 2, LastSampleNr: 2, IsEncrypted: false},
	}
	assertPlan(t, builder2.Plan(), want2)
}

// TestProtectionPlanUnknownTrack checks that File.ProtectionPlan rejects an unknown track.
func TestProtectionPlanUnknownTrack(t *testing.T) {
	initFile, err := mp4.DecodeFile(mustOpen(t, "testdata/init.mp4"))
	if err != nil {
		t.Fatal(err)
	}
	var combined bytes.Buffer
	if err := initFile.Encode(&combined); err != nil {
		t.Fatal(err)
	}
	decoded, err := mp4.DecodeFile(bytes.NewReader(combined.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := decoded.ProtectionPlan(4242); err == nil ||
		!strings.Contains(err.Error(), "no track") {
		t.Fatalf("got error %v, want one about an unknown track", err)
	}
}

// TestProtectionPlanWriteInfo checks the human-readable dump.
func TestProtectionPlanWriteInfo(t *testing.T) {
	kidA := mustUUID(t, "10000000000000000000000000000001")
	const trackID = 1
	tenc := &mp4.TencBox{DefaultIsProtected: 1, DefaultPerSampleIVSize: 8, DefaultKID: kidA}
	var builder mp4.ProtectionPlanBuilder
	if err := builder.Init(trackID, tenc); err != nil {
		t.Fatal(err)
	}
	entry := unprotectedSeig()
	sgpd := seigSgpd(uint32(entry.Size()), entry)
	sbgp := &mp4.SbgpBox{
		GroupingType: "seig", SampleCounts: []uint32{1},
		GroupDescriptionIndices: []uint32{mp4.SbgpInsideFragmentIndex(1)},
	}
	if err := builder.AddFragment(rotationFragment(t, trackID, 2, sbgp, sgpd)); err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := builder.WriteInfo(&buf, ""); err != nil {
		t.Fatal(err)
	}
	out := buf.String()
	if !strings.Contains(out, "unencrypted") || !strings.Contains(out, kidA.String()) {
		t.Fatalf("info dump missing entries:\n%s", out)
	}
}

// TestProtectionPlanSbgpSgpdBoxRoundTrip keeps the new test boxes themselves consistent with the
// library's encode/decode conventions.
func TestProtectionPlanSbgpSgpdBoxRoundTrip(t *testing.T) {
	kidB := mustUUID(t, "20000000000000000000000000000002")
	sgpd := seigSgpd(20, protectedSeig(kidB, 16))
	boxDiffAfterEncodeAndDecode(t, sgpd)
	sbgp := &mp4.SbgpBox{
		GroupingType: "seig", SampleCounts: []uint32{1, 2},
		GroupDescriptionIndices: []uint32{mp4.SbgpInsideFragmentIndex(1), 0},
	}
	boxDiffAfterEncodeAndDecode(t, sbgp)
}

func mustOpen(t *testing.T, path string) *os.File {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

// progressiveTrak builds a minimal non-fragmented trak of trackID whose stbl carries the given
// boxes and reports nrSamples in its stsz.
func progressiveTrak(t *testing.T, trackID, nrSamples uint32, stblChildren ...mp4.Box) *mp4.TrakBox {
	t.Helper()
	stbl := mp4.NewStblBox()
	for _, child := range stblChildren {
		stbl.AddChild(child)
	}
	stbl.AddChild(&mp4.StszBox{SampleNumber: nrSamples})
	minf := mp4.NewMinfBox()
	minf.AddChild(stbl)
	mdia := mp4.NewMdiaBox()
	mdia.AddChild(minf)
	trak := mp4.NewTrakBox()
	trak.AddChild(&mp4.TkhdBox{TrackID: trackID})
	trak.AddChild(mdia)
	return trak
}

// TestProtectionPlanMoovAndFragmentSgpd checks both description groups of ISO/IEC 14496-12 8.9.4 in
// one traf: index 1 addresses the moov-level (stbl) sgpd, while index 65537 addresses the traf's own
// sgpd box. Index 0 keeps the tenc default.
func TestProtectionPlanMoovAndFragmentSgpd(t *testing.T) {
	kidA := mustUUID(t, "10000000000000000000000000000001")
	kidB := mustUUID(t, "20000000000000000000000000000002")
	kidC := mustUUID(t, "30000000000000000000000000000003")
	const trackID = 1
	tenc := &mp4.TencBox{DefaultIsProtected: 1, DefaultPerSampleIVSize: 8, DefaultKID: kidA}
	moovSgpd := seigSgpd(20, protectedSeig(kidB, 8))
	fragSgpd := seigSgpd(20, protectedSeig(kidC, 16))
	sbgp := &mp4.SbgpBox{
		GroupingType: "seig",
		SampleCounts: []uint32{1, 1, 1, 1},
		GroupDescriptionIndices: []uint32{
			0,                              // tenc default KID A
			1,                              // moov-level sgpd entry 1: KID B
			mp4.SbgpInsideFragmentIndex(1), // traf sgpd entry 1: KID C
			mp4.SbgpInsideFragmentIndex(1), // KID C again, coalesces
		},
	}
	var builder mp4.ProtectionPlanBuilder
	if err := builder.InitWithSampleTable(trackID, tenc, moovSgpd); err != nil {
		t.Fatal(err)
	}
	if err := builder.AddFragment(rotationFragment(t, trackID, 4, sbgp, fragSgpd)); err != nil {
		t.Fatal(err)
	}
	want := []mp4.SampleProtection{
		{FirstSampleNr: 1, LastSampleNr: 1, IsEncrypted: true, KID: kidA, PerSampleIVSize: 8},
		{FirstSampleNr: 2, LastSampleNr: 2, IsEncrypted: true, KID: kidB, PerSampleIVSize: 8},
		{FirstSampleNr: 3, LastSampleNr: 4, IsEncrypted: true, KID: kidC, PerSampleIVSize: 16},
	}
	assertPlan(t, builder.Plan(), want)
}

// TestProtectionPlanOtherGroupingTypeFirst checks that an seig mapping is found even when another
// grouping type's sbgp/sgpd boxes precede it in the traf, since the traf's Sbgp/Sgpd fields only
// point at the first box of each type.
func TestProtectionPlanOtherGroupingTypeFirst(t *testing.T) {
	kidA := mustUUID(t, "10000000000000000000000000000001")
	kidB := mustUUID(t, "20000000000000000000000000000002")
	const trackID = 1
	tenc := &mp4.TencBox{DefaultIsProtected: 1, DefaultPerSampleIVSize: 8, DefaultKID: kidA}
	frag := rotationFragment(t, trackID, 2, nil, nil)
	traf := frag.Moof.Traf
	// A non-seig pair first, occupying the traf's Sbgp/Sgpd fields.
	if err := traf.AddChild(&mp4.SgpdBox{
		Version: 1, GroupingType: "seam", DefaultLength: 0,
		DescriptionLengths: []uint32{0},
	}); err != nil {
		t.Fatal(err)
	}
	if err := traf.AddChild(&mp4.SbgpBox{
		GroupingType: "seam", SampleCounts: []uint32{2},
		GroupDescriptionIndices: []uint32{1},
	}); err != nil {
		t.Fatal(err)
	}
	// Then the seig pair that carries the key rotation.
	sgpd := seigSgpd(20, protectedSeig(kidB, 8))
	sbgp := &mp4.SbgpBox{
		GroupingType: "seig", SampleCounts: []uint32{1},
		GroupDescriptionIndices: []uint32{mp4.SbgpInsideFragmentIndex(1)},
	}
	if err := traf.AddChild(sgpd); err != nil {
		t.Fatal(err)
	}
	if err := traf.AddChild(sbgp); err != nil {
		t.Fatal(err)
	}
	var builder mp4.ProtectionPlanBuilder
	if err := builder.Init(trackID, tenc); err != nil {
		t.Fatal(err)
	}
	if err := builder.AddFragment(frag); err != nil {
		t.Fatal(err)
	}
	want := []mp4.SampleProtection{
		{FirstSampleNr: 1, LastSampleNr: 1, IsEncrypted: true, KID: kidB, PerSampleIVSize: 8},
		{FirstSampleNr: 2, LastSampleNr: 2, IsEncrypted: true, KID: kidA, PerSampleIVSize: 8},
	}
	assertPlan(t, builder.Plan(), want)
}

// TestProtectionPlanNonFragmentedTrack exercises the stbl path: the moov-level sbgp uses 1-based
// sgpd indices (no 65536 offset), and the plan covers the stsz sample count.
func TestProtectionPlanNonFragmentedTrack(t *testing.T) {
	kidA := mustUUID(t, "10000000000000000000000000000001")
	kidB := mustUUID(t, "20000000000000000000000000000002")
	const trackID = 5
	tenc := &mp4.TencBox{DefaultIsProtected: 1, DefaultPerSampleIVSize: 8, DefaultKID: kidA}
	sgpd := seigSgpd(20, protectedSeig(kidB, 16))
	// stbl indices are 1-based into the stbl sgpd box; index 0 keeps the tenc default.
	sbgp := &mp4.SbgpBox{
		GroupingType: "seig", SampleCounts: []uint32{2, 1},
		GroupDescriptionIndices: []uint32{0, 1},
	}
	trak := progressiveTrak(t, trackID, 4, sgpd, sbgp)

	var builder mp4.ProtectionPlanBuilder
	if err := builder.Init(trackID, tenc); err != nil {
		t.Fatal(err)
	}
	if err := builder.AddNonFragmentedTrack(trak); err != nil {
		t.Fatal(err)
	}
	want := []mp4.SampleProtection{
		{FirstSampleNr: 1, LastSampleNr: 2, IsEncrypted: true, KID: kidA, PerSampleIVSize: 8},
		{FirstSampleNr: 3, LastSampleNr: 3, IsEncrypted: true, KID: kidB, PerSampleIVSize: 16},
		{FirstSampleNr: 4, LastSampleNr: 4, IsEncrypted: true, KID: kidA, PerSampleIVSize: 8},
	}
	assertPlan(t, builder.Plan(), want)
}

// TestProtectionPlanNonFragmentedDefault covers a progressive track without an seig mapping.
func TestProtectionPlanNonFragmentedDefault(t *testing.T) {
	kidA := mustUUID(t, "10000000000000000000000000000001")
	const trackID = 5
	tenc := &mp4.TencBox{DefaultIsProtected: 1, DefaultPerSampleIVSize: 16, DefaultKID: kidA}
	trak := progressiveTrak(t, trackID, 3)
	var builder mp4.ProtectionPlanBuilder
	if err := builder.Init(trackID, tenc); err != nil {
		t.Fatal(err)
	}
	if err := builder.AddNonFragmentedTrack(trak); err != nil {
		t.Fatal(err)
	}
	want := []mp4.SampleProtection{
		{FirstSampleNr: 1, LastSampleNr: 3, IsEncrypted: true, KID: kidA, PerSampleIVSize: 16},
	}
	assertPlan(t, builder.Plan(), want)
}
