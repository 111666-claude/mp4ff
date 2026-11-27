package mp4_test

import (
	"bytes"
	"math"
	"os"
	"testing"

	"github.com/go-test/deep"

	"github.com/Eyevinn/mp4ff/bits"
	"github.com/Eyevinn/mp4ff/mp4"
)

// metaWithProperties builds a meta box whose primary item itemID has the given properties in order.
func metaWithProperties(itemID uint32, props ...mp4.Box) *mp4.MetaBox {
	ipco := &mp4.IpcoBox{}
	var associations []mp4.IpmaAssociation
	for i, p := range props {
		ipco.AddChild(p)
		associations = append(associations, mp4.IpmaAssociation{PropertyIndex: uint16(i + 1)})
	}
	iprp := &mp4.IprpBox{}
	iprp.AddChild(ipco)
	iprp.AddChild(&mp4.IpmaBox{Entries: []mp4.IpmaEntry{
		{ItemID: itemID, Associations: associations},
	}})
	hdlr, err := mp4.CreateHdlr("pict")
	if err != nil {
		panic(err)
	}
	meta := mp4.CreateMetaBox(0, hdlr)
	meta.AddChild(&mp4.PitmBox{ItemID: itemID})
	iinf := &mp4.IinfBox{}
	iinf.AddChild(&mp4.InfeBox{Version: 2, ItemID: itemID, ItemType: "hvc1", ItemName: "primary"})
	meta.AddChild(iinf)
	meta.AddChild(iprp)
	return meta
}

// displayCorners returns where the four corners of the source image of width w and height h land in the
// displayed image. The corner names are TL (top-left), TR (top-right), BL (bottom-left) and BR
// (bottom-right), and mark the image like the four corners of a printed photograph.
func displayCorners(d *mp4.ImageDisplay, w, h uint32) map[string][2]float64 {
	corners := map[string][2]float64{
		"TL": {0, 0},
		"TR": {float64(w), 0},
		"BL": {0, float64(h)},
		"BR": {float64(w), float64(h)},
	}
	for name, p := range corners {
		x, y := d.Map(p[0], p[1])
		corners[name] = [2]float64{x, y}
	}
	return corners
}

func TestGetImageDisplay(t *testing.T) {
	const itemID = 1
	cases := []struct {
		desc       string
		props      []mp4.Box
		wantSize   [2]uint32
		wantCorner map[string][2]float64
	}{
		{
			desc:     "no transform keeps the ispe size",
			props:    []mp4.Box{&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2}},
			wantSize: [2]uint32{4, 2},
			wantCorner: map[string][2]float64{
				"TL": {0, 0}, "TR": {4, 0}, "BL": {0, 2}, "BR": {4, 2},
			},
		},
		{
			desc: "4x2 image rotated 90 degrees displays as 2x4",
			props: []mp4.Box{
				&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2}, &mp4.IrotBox{Angle: 1},
			},
			wantSize: [2]uint32{2, 4},
			wantCorner: map[string][2]float64{
				"TL": {0, 4}, "TR": {0, 0}, "BL": {2, 4}, "BR": {2, 0},
			},
		},
		{
			desc: "180 degrees",
			props: []mp4.Box{
				&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2}, &mp4.IrotBox{Angle: 2},
			},
			wantSize: [2]uint32{4, 2},
			wantCorner: map[string][2]float64{
				"TL": {4, 2}, "TR": {0, 2}, "BL": {4, 0}, "BR": {0, 0},
			},
		},
		{
			desc: "270 degrees anti-clockwise displays as 2x4",
			props: []mp4.Box{
				&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2}, &mp4.IrotBox{Angle: 3},
			},
			wantSize: [2]uint32{2, 4},
			wantCorner: map[string][2]float64{
				"TL": {2, 0}, "TR": {2, 4}, "BL": {0, 0}, "BR": {0, 4},
			},
		},
		{
			desc: "angle 0 is the identity",
			props: []mp4.Box{
				&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2}, &mp4.IrotBox{Angle: 0},
			},
			wantSize: [2]uint32{4, 2},
			wantCorner: map[string][2]float64{
				"TL": {0, 0}, "TR": {4, 0}, "BL": {0, 2}, "BR": {4, 2},
			},
		},
		{
			desc: "horizontal mirror exchanges left and right",
			props: []mp4.Box{
				&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2}, &mp4.ImirBox{Axis: mp4.ImirAxisHorizontal},
			},
			wantSize: [2]uint32{4, 2},
			wantCorner: map[string][2]float64{
				"TL": {4, 0}, "TR": {0, 0}, "BL": {4, 2}, "BR": {0, 2},
			},
		},
		{
			desc: "vertical mirror exchanges top and bottom",
			props: []mp4.Box{
				&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2}, &mp4.ImirBox{Axis: mp4.ImirAxisVertical},
			},
			wantSize: [2]uint32{4, 2},
			wantCorner: map[string][2]float64{
				"TL": {0, 2}, "TR": {4, 2}, "BL": {0, 0}, "BR": {4, 0},
			},
		},
		{
			desc: "centred crop keeps the middle 2x2 of a 4x2 image",
			props: []mp4.Box{
				&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2},
				&mp4.ClapBox{
					CleanApertureWidthN: 2, CleanApertureWidthD: 1,
					CleanApertureHeightN: 2, CleanApertureHeightD: 1,
					HorizOffN: 0, HorizOffD: 1, VertOffN: 0, VertOffD: 1,
				},
			},
			wantSize: [2]uint32{2, 2},
			wantCorner: map[string][2]float64{
				"TL": {-1, 0}, "TR": {3, 0}, "BL": {-1, 2}, "BR": {3, 2},
			},
		},
		{
			desc: "crop then 90 degrees rotation, applied in declaration order",
			props: []mp4.Box{
				&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2},
				&mp4.ClapBox{
					CleanApertureWidthN: 2, CleanApertureWidthD: 1,
					CleanApertureHeightN: 2, CleanApertureHeightD: 1,
					HorizOffN: 0, HorizOffD: 1, VertOffN: 0, VertOffD: 1,
				},
				&mp4.IrotBox{Angle: 1},
			},
			wantSize: [2]uint32{2, 2},
			// Composite (x, y) -> (y, 3-x). The corners outside the crop map outside the display.
			wantCorner: map[string][2]float64{
				"TL": {0, 3}, "TR": {0, -1}, "BL": {2, 3}, "BR": {2, -1},
			},
		},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			meta := metaWithProperties(itemID, c.props...)
			d, err := meta.GetPrimaryImageDisplay()
			if err != nil {
				t.Fatal(err)
			}
			if d.Width != c.wantSize[0] || d.Height != c.wantSize[1] {
				t.Errorf("display size %dx%d, want %dx%d", d.Width, d.Height, c.wantSize[0], c.wantSize[1])
			}
			ispe := c.props[0].(*mp4.IspeBox)
			if diff := deep.Equal(displayCorners(d, ispe.ImageWidth, ispe.ImageHeight), c.wantCorner); diff != nil {
				t.Errorf("corners: %v", diff)
			}
			if t.Failed() {
				t.Logf("transform A=%v B=%v C=%v D=%v E=%v F=%v", d.A, d.B, d.C, d.D, d.E, d.F)
			}
		})
	}
}

func TestPropertyOrderMatters(t *testing.T) {
	// The same two transformations give different geometry depending on their declaration order.
	mirrorThenRotate := metaWithProperties(1,
		&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2},
		&mp4.ImirBox{Axis: mp4.ImirAxisHorizontal},
		&mp4.IrotBox{Angle: 1},
	)
	rotateThenMirror := metaWithProperties(1,
		&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2},
		&mp4.IrotBox{Angle: 1},
		&mp4.ImirBox{Axis: mp4.ImirAxisHorizontal},
	)
	d1, err := mirrorThenRotate.GetPrimaryImageDisplay()
	if err != nil {
		t.Fatal(err)
	}
	d2, err := rotateThenMirror.GetPrimaryImageDisplay()
	if err != nil {
		t.Fatal(err)
	}
	// Both end up 2x4, but the source corners land in different places.
	if d1.Width != 2 || d1.Height != 4 || d2.Width != 2 || d2.Height != 4 {
		t.Fatalf("sizes %dx%d and %dx%d, want 2x4 for both", d1.Width, d1.Height, d2.Width, d2.Height)
	}
	// Mirror then rotate: (x, y) -> (y, x). Rotate then mirror: (x, y) -> (2-y, 4-x).
	if x, y := d1.Map(4, 0); x != 0 || y != 4 {
		t.Errorf("mirror then rotate: (4, 0) -> (%g, %g), want (0, 4)", x, y)
	}
	if x, y := d2.Map(4, 0); x != 2 || y != 0 {
		t.Errorf("rotate then mirror: (4, 0) -> (%g, %g), want (2, 0)", x, y)
	}
}

func TestClapCropDetails(t *testing.T) {
	// A 6x4 image cropped to a 4x2 clean aperture whose centre is one pixel right and down.
	meta := metaWithProperties(1,
		&mp4.IspeBox{ImageWidth: 6, ImageHeight: 4},
		&mp4.ClapBox{
			CleanApertureWidthN: 4, CleanApertureWidthD: 1,
			CleanApertureHeightN: 2, CleanApertureHeightD: 1,
			HorizOffN: 1, HorizOffD: 1, VertOffN: 1, VertOffD: 1,
		},
	)
	d, err := meta.GetPrimaryImageDisplay()
	if err != nil {
		t.Fatal(err)
	}
	if d.Width != 4 || d.Height != 2 {
		t.Fatalf("display size %dx%d, want 4x2", d.Width, d.Height)
	}
	// The clean aperture spans source x in [2, 6] and y in [2, 4].
	for _, c := range []struct {
		sx, sy, dx, dy float64
	}{
		{2, 2, 0, 0}, {6, 2, 4, 0}, {2, 4, 0, 2}, {6, 4, 4, 2},
	} {
		if dx, dy := d.Map(c.sx, c.sy); dx != c.dx || dy != c.dy {
			t.Errorf("source (%g, %g) -> (%g, %g), want (%g, %g)", c.sx, c.sy, dx, dy, c.dx, c.dy)
		}
	}

	// A rational offset of half a pixel gives a rational translation.
	meta = metaWithProperties(1,
		&mp4.IspeBox{ImageWidth: 4, ImageHeight: 4},
		&mp4.ClapBox{
			CleanApertureWidthN: 2, CleanApertureWidthD: 1,
			CleanApertureHeightN: 2, CleanApertureHeightD: 1,
			HorizOffN: 1, HorizOffD: 2, VertOffN: 0, VertOffD: 1,
		},
	)
	d, err = meta.GetPrimaryImageDisplay()
	if err != nil {
		t.Fatal(err)
	}
	if d.Width != 2 || d.Height != 2 {
		t.Fatalf("display size %dx%d, want 2x2", d.Width, d.Height)
	}
	if dx, dy := d.Map(1.5, 1); dx != 0 || dy != 0 {
		t.Errorf("aperture corner (1.5, 1) -> (%g, %g), want (0, 0)", dx, dy)
	}
	if dx, dy := d.Map(3.5, 3); dx != 2 || dy != 2 {
		t.Errorf("aperture corner (3.5, 3) -> (%g, %g), want (2, 2)", dx, dy)
	}
}

func TestGetImageDisplayErrors(t *testing.T) {
	clap := func(apWN, apWD, apHN, apHD, offXN, offXD, offYN, offYD uint32) *mp4.ClapBox {
		return &mp4.ClapBox{
			CleanApertureWidthN: apWN, CleanApertureWidthD: apWD,
			CleanApertureHeightN: apHN, CleanApertureHeightD: apHD,
			HorizOffN: offXN, HorizOffD: offXD, VertOffN: offYN, VertOffD: offYD,
		}
	}
	cases := []struct {
		desc    string
		meta    *mp4.MetaBox
		wantErr string
	}{
		{desc: "nil meta box", meta: nil, wantErr: "no primary item (pitm)"},
		{desc: "no pitm", meta: mp4.CreateMetaBox(0, mustHdlr()), wantErr: "no primary item (pitm)"},
		{
			desc: "no iprp",
			meta: func() *mp4.MetaBox {
				m := mp4.CreateMetaBox(0, mustHdlr())
				m.AddChild(&mp4.PitmBox{ItemID: 1})
				return m
			}(),
			wantErr: "item 1: no item properties box (iprp)",
		},
		{
			desc:    "item without properties",
			meta:    metaWithProperties(1),
			wantErr: "item 1 has no properties",
		},
		{
			desc:    "no ispe",
			meta:    metaWithProperties(1, &mp4.IrotBox{Angle: 1}),
			wantErr: "item 1 has no ispe property with its size",
		},
		{
			desc:    "zero ispe size",
			meta:    metaWithProperties(1, &mp4.IspeBox{ImageWidth: 0, ImageHeight: 2}),
			wantErr: "item 1: ispe size 0x2 is zero",
		},
		{
			desc: "duplicate ispe",
			meta: metaWithProperties(1,
				&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2}, &mp4.IspeBox{ImageWidth: 4, ImageHeight: 2}),
			wantErr: "item 1 has more than one ispe property",
		},
		{
			desc: "duplicate irot",
			meta: metaWithProperties(1,
				&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2},
				&mp4.IrotBox{Angle: 1}, &mp4.IrotBox{Angle: 2}),
			wantErr: "item 1 has more than one irot property",
		},
		{
			desc: "duplicate imir",
			meta: metaWithProperties(1,
				&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2},
				&mp4.ImirBox{}, &mp4.ImirBox{}),
			wantErr: "item 1 has more than one imir property",
		},
		{
			desc: "duplicate clap",
			meta: metaWithProperties(1,
				&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2},
				clap(2, 1, 2, 1, 0, 1, 0, 1), clap(2, 1, 2, 1, 0, 1, 0, 1)),
			wantErr: "item 1 has more than one clap property",
		},
		{
			desc: "clap zero denominator",
			meta: metaWithProperties(1,
				&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2},
				clap(4, 0, 2, 1, 0, 1, 0, 1)),
			wantErr: "item 1: clap clean aperture width has a zero denominator",
		},
		{
			desc: "clap aperture larger than the image",
			meta: metaWithProperties(1,
				&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2},
				clap(8, 1, 4, 1, 0, 1, 0, 1)),
			wantErr: "item 1: clap clean aperture 8x4 does not fit in the 4x2 image",
		},
		{
			desc: "clap crop outside the image",
			meta: metaWithProperties(1,
				&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2},
				clap(2, 1, 2, 1, 5, 1, 0, 1)),
			wantErr: "item 1: clap crop from (6, 0) to (8, 2) goes outside the 4x2 image",
		},
		{
			desc: "clap aperture with a non-integer width",
			meta: metaWithProperties(1,
				&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2},
				clap(5, 2, 2, 1, 0, 1, 0, 1)),
			wantErr: "item 1: clap clean aperture width 2.5 is not an integer pixel size",
		},
		{
			desc: "clap with a zero aperture",
			meta: metaWithProperties(1,
				&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2},
				clap(0, 1, 2, 1, 0, 1, 0, 1)),
			wantErr: "item 1: clap clean aperture 0x2 is not positive",
		},
		{
			desc: "clap with an integer aperture below one pixel",
			meta: metaWithProperties(1,
				&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2},
				clap(1, 1000000000, 2, 1, 0, 1, 0, 1)),
			wantErr: "item 1: clap clean aperture width 1e-09 does not fit in 4 pixels",
		},
	}
	for _, c := range cases {
		t.Run(c.desc, func(t *testing.T) {
			_, err := c.meta.GetPrimaryImageDisplay()
			if err == nil || err.Error() != c.wantErr {
				t.Errorf("got error %q, want %q", err, c.wantErr)
			}
		})
	}
}

func mustHdlr() *mp4.HdlrBox {
	hdlr, err := mp4.CreateHdlr("pict")
	if err != nil {
		panic(err)
	}
	return hdlr
}

// TestDisplayOfImageFiles checks the primary image display of the two test image files, decoded on both
// decode paths. Neither file rotates its primary image, so the display size is the ispe size.
func TestDisplayOfImageFiles(t *testing.T) {
	cases := []struct {
		name         string
		path         string
		wantW, wantH uint32
	}{
		{"HEIC grid", "testdata/gradient_grid_alpha.heic", 1024, 64},
		{"AVIF", "testdata/ex60.avif", 600, 338},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			raw, err := os.ReadFile(c.path)
			if err != nil {
				t.Fatal(err)
			}
			for _, d := range []struct {
				name   string
				decode func() (*mp4.File, error)
			}{
				{"DecodeFile", func() (*mp4.File, error) { return mp4.DecodeFile(bytes.NewReader(raw)) }},
				{"DecodeFileSR", func() (*mp4.File, error) {
					return mp4.DecodeFileSR(bits.NewFixedSliceReader(raw))
				}},
			} {
				t.Run(d.name, func(t *testing.T) {
					f, err := d.decode()
					if err != nil {
						t.Fatal(err)
					}
					display, err := f.Meta.GetPrimaryImageDisplay()
					if err != nil {
						t.Fatal(err)
					}
					if display.Width != c.wantW || display.Height != c.wantH {
						t.Errorf("display size %dx%d, want %dx%d", display.Width, display.Height, c.wantW, c.wantH)
					}
				})
			}
		})
	}
}

// TestDisplayAfterEncodeAndDecode builds a 4x2 image with a 90-degree rotation and a mirror, writes it as
// a complete HEIF-like file, and checks the display geometry and the four marked corners after both
// decode paths.
func TestDisplayAfterEncodeAndDecode(t *testing.T) {
	meta := metaWithProperties(1,
		&mp4.IspeBox{ImageWidth: 4, ImageHeight: 2},
		&mp4.IrotBox{Angle: 1},
		&mp4.ImirBox{Axis: mp4.ImirAxisHorizontal},
	)
	// Locate one byte of item data in an idat box, so that the file is complete.
	const payload = "x"
	meta.AddChild(&mp4.IdatBox{Data: []byte(payload)})
	meta.AddChild(&mp4.IlocBox{
		Version: 1, OffsetSize: 4, LengthSize: 4,
		Items: []mp4.IlocItem{{
			ItemID: 1, ConstructionMethod: mp4.IlocConstructionIdat,
			Extents: []mp4.IlocExtent{{Offset: 0, Length: uint64(len(payload))}},
		}},
	})
	f := mp4.NewFile()
	f.AddChild(mp4.NewFtyp("heic", 0, []string{"heic"}), 0)
	f.AddChild(meta, 0)

	var buf bytes.Buffer
	if err := f.Encode(&buf); err != nil {
		t.Fatal(err)
	}
	wantCorner := map[string][2]float64{
		// Rotation first: (x, y) -> (y, 4-x), then a horizontal mirror in the 2x4 rotated image.
		"TL": {2, 4}, "TR": {2, 0}, "BL": {0, 4}, "BR": {0, 0},
	}
	for _, d := range []struct {
		name   string
		decode func() (*mp4.File, error)
	}{
		{"DecodeFile", func() (*mp4.File, error) { return mp4.DecodeFile(bytes.NewReader(buf.Bytes())) }},
		{"DecodeFileSR", func() (*mp4.File, error) {
			return mp4.DecodeFileSR(bits.NewFixedSliceReader(buf.Bytes()))
		}},
	} {
		t.Run(d.name, func(t *testing.T) {
			decoded, err := d.decode()
			if err != nil {
				t.Fatal(err)
			}
			display, err := decoded.Meta.GetPrimaryImageDisplay()
			if err != nil {
				t.Fatal(err)
			}
			if display.Width != 2 || display.Height != 4 {
				t.Fatalf("display size %dx%d, want 2x4", display.Width, display.Height)
			}
			if diff := deep.Equal(displayCorners(display, 4, 2), wantCorner); diff != nil {
				t.Errorf("corners: %v", diff)
			}
			// The item data still round-trips next to the derived geometry.
			data, err := decoded.Meta.GetItemData(1, decoded.Mdat, nil)
			if err != nil {
				t.Fatal(err)
			}
			if string(data) != payload {
				t.Errorf("item data %q, want %q", data, payload)
			}
		})
	}
}

// TestDisplayMatrixIsInvertible checks that each pure rotation and mirror maps the four corners onto the
// four corners of the displayed image without overlap.
func TestDisplayMatrixIsInvertible(t *testing.T) {
	const w, h = uint32(4), uint32(2)
	for _, prop := range []mp4.Box{
		&mp4.IrotBox{Angle: 1}, &mp4.IrotBox{Angle: 2}, &mp4.IrotBox{Angle: 3},
		&mp4.ImirBox{Axis: mp4.ImirAxisHorizontal}, &mp4.ImirBox{Axis: mp4.ImirAxisVertical},
	} {
		meta := metaWithProperties(1, &mp4.IspeBox{ImageWidth: w, ImageHeight: h}, prop)
		display, err := meta.GetPrimaryImageDisplay()
		if err != nil {
			t.Fatal(err)
		}
		seen := map[[2]float64]bool{}
		for _, p := range displayCorners(display, w, h) {
			seen[p] = true
			if math.Abs(p[0]-math.Round(p[0])) > 1e-9 || math.Abs(p[1]-math.Round(p[1])) > 1e-9 {
				t.Errorf("%s: corner lands on a non-integer point %v", prop.Type(), p)
			}
			if p[0] < 0 || p[0] > float64(display.Width) || p[1] < 0 || p[1] > float64(display.Height) {
				t.Errorf("%s: corner %v is outside the %dx%d display", prop.Type(), p, display.Width, display.Height)
			}
		}
		if len(seen) != 4 {
			t.Errorf("%s: the four corners map onto %d distinct points, want 4", prop.Type(), len(seen))
		}
	}
}
