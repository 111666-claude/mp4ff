package mp4_test

import (
	"os"
	"strings"
	"testing"

	"github.com/Eyevinn/mp4ff/mp4"
)

const (
	testAlphaURN = mp4.AuxTypeAlphaHEVC
	testDepthURN = "urn:mpeg:mpegB:cicp:systems:auxiliary:depth"
)

// alphaTestMeta builds a meta box with a 1024x64 primary image item and one alpha auxiliary item of
// the same size, where an auxl reference goes from the alpha item to the primary item. Both items are
// hvc1 images whose data is in the file according to iloc.
func alphaTestMeta() *mp4.MetaBox {
	const (
		primaryID uint32 = 1
		alphaID   uint32 = 2
	)
	hdlr, err := mp4.CreateHdlr("pict")
	if err != nil {
		panic(err)
	}
	meta := mp4.CreateMetaBox(0, hdlr)
	meta.AddChild(&mp4.PitmBox{ItemID: primaryID})

	iinf := &mp4.IinfBox{Version: 2}
	for _, id := range []uint32{primaryID, alphaID} {
		iinf.AddChild(&mp4.InfeBox{Version: 2, ItemID: id, ItemType: "hvc1", ItemName: ""})
	}
	meta.AddChild(iinf)

	iref := &mp4.IrefBox{Version: 0}
	iref.AddChild(&mp4.IrefTypeBox{Name: "auxl", FromItemID: alphaID, ToItemIDs: []uint32{primaryID}})
	meta.AddChild(iref)

	ipco := &mp4.IpcoBox{}
	ipco.AddChild(&mp4.IspeBox{ImageWidth: 1024, ImageHeight: 64}) // index 1, primary
	ipco.AddChild(&mp4.IspeBox{ImageWidth: 1024, ImageHeight: 64}) // index 2, alpha
	ipco.AddChild(&mp4.AuxCBox{AuxType: testAlphaURN})             // index 3, alpha only
	iprp := &mp4.IprpBox{}
	iprp.AddChild(ipco)
	ipma := &mp4.IpmaBox{Version: 0}
	ipma.Entries = []mp4.IpmaEntry{
		{ItemID: primaryID, Associations: []mp4.IpmaAssociation{{PropertyIndex: 1, Essential: true}}},
		{ItemID: alphaID, Associations: []mp4.IpmaAssociation{
			{PropertyIndex: 2, Essential: true}, {PropertyIndex: 3, Essential: true},
		}},
	}
	iprp.AddChild(ipma)
	meta.AddChild(iprp)

	iloc := &mp4.IlocBox{Version: 1, OffsetSize: 4, LengthSize: 4}
	for _, id := range []uint32{primaryID, alphaID} {
		iloc.Items = append(iloc.Items, mp4.IlocItem{
			ItemID:  id,
			Extents: []mp4.IlocExtent{{Offset: uint64(id) * 100, Length: 50}},
		})
	}
	meta.AddChild(iloc)
	return meta
}

// addAuxiliaryItem adds an auxiliary image item of itemType with the given auxType, referring to
// primaryID through an auxl reference, and with an ispe property of the given size.
func addAuxiliaryItem(meta *mp4.MetaBox, itemID uint32, itemType, auxType string, width, height uint32) {
	meta.Iinf.AddChild(&mp4.InfeBox{Version: 2, ItemID: itemID, ItemType: itemType, ItemName: ""})
	ipco := meta.Iprp.Ipco
	ispeIndex := uint16(len(ipco.Children) + 1)
	ipco.AddChild(&mp4.IspeBox{ImageWidth: width, ImageHeight: height})
	auxIndex := uint16(len(ipco.Children) + 1)
	ipco.AddChild(&mp4.AuxCBox{AuxType: auxType})
	ipma := meta.Iprp.Ipmas[0]
	ipma.Entries = append(ipma.Entries, mp4.IpmaEntry{
		ItemID: itemID,
		Associations: []mp4.IpmaAssociation{
			{PropertyIndex: ispeIndex, Essential: true},
			{PropertyIndex: auxIndex, Essential: true},
		},
	})
	meta.Iref.AddChild(&mp4.IrefTypeBox{Name: "auxl", FromItemID: itemID, ToItemIDs: []uint32{1}})
	meta.Iloc.Items = append(meta.Iloc.Items, mp4.IlocItem{
		ItemID:  itemID,
		Extents: []mp4.IlocExtent{{Offset: uint64(itemID) * 100, Length: 50}},
	})
}

// TestGetAlphaAssociationPair checks that a primary image and its alpha plane pair when both are
// 1024x64 and an auxl reference goes from the alpha item to the primary item.
func TestGetAlphaAssociationPair(t *testing.T) {
	meta := alphaTestMeta()
	pair, err := meta.GetAlphaAssociation(1)
	if err != nil {
		t.Fatalf("got error %q, want a pair", err)
	}
	if pair.PrimaryItemID != 1 || pair.AlphaItemID != 2 {
		t.Errorf("got item IDs primary=%d alpha=%d, want 1 and 2", pair.PrimaryItemID, pair.AlphaItemID)
	}
	for name, info := range map[string]*mp4.ItemImageInfo{"primary": pair.Primary, "alpha": pair.Alpha} {
		if info.ItemType != "hvc1" {
			t.Errorf("%s item type is %q, want hvc1", name, info.ItemType)
		}
		if info.Width != 1024 || info.Height != 64 {
			t.Errorf("%s size is %dx%d, want 1024x64", name, info.Width, info.Height)
		}
		if info.Location == nil || len(info.Location.Extents) != 1 || info.Location.Extents[0].Length != 50 {
			t.Errorf("%s item lacks its iloc data location: %+v", name, info.Location)
		}
	}
}

// TestGetAlphaAssociationSizeConflict checks that an alpha plane of 1023x64 reports a size conflict.
func TestGetAlphaAssociationSizeConflict(t *testing.T) {
	meta := alphaTestMeta()
	meta.Iprp.Ipco.Children[1].(*mp4.IspeBox).ImageWidth = 1023
	_, err := meta.GetAlphaAssociation(1)
	if err == nil {
		t.Fatal("got no error, want size conflict")
	}
	assertAlphaError(t, err, "size conflict")
}

// TestGetAlphaAssociationMultipleCandidates checks that two alpha planes of the primary item are
// reported instead of picking one.
func TestGetAlphaAssociationMultipleCandidates(t *testing.T) {
	meta := alphaTestMeta()
	addAuxiliaryItem(meta, 3, "hvc1", testAlphaURN, 1024, 64)
	_, err := meta.GetAlphaAssociation(1)
	if err == nil {
		t.Fatal("got no error, want multiple candidates")
	}
	assertAlphaError(t, err, "alpha candidates")
}

// TestGetAlphaAssociationCycle checks that auxl references which loop back to an earlier auxiliary
// item are reported.
func TestGetAlphaAssociationCycle(t *testing.T) {
	meta := alphaTestMeta()
	// A second auxiliary item on the chain alpha(2) -> 3 -> 2 closes a cycle.
	meta.Iinf.AddChild(&mp4.InfeBox{Version: 2, ItemID: 3, ItemType: "hvc1", ItemName: ""})
	meta.Iloc.Items = append(meta.Iloc.Items, mp4.IlocItem{
		ItemID: 3, Extents: []mp4.IlocExtent{{Offset: 300, Length: 50}},
	})
	meta.Iref.AddChild(&mp4.IrefTypeBox{Name: "auxl", FromItemID: 2, ToItemIDs: []uint32{3}})
	meta.Iref.AddChild(&mp4.IrefTypeBox{Name: "auxl", FromItemID: 3, ToItemIDs: []uint32{2}})
	_, err := meta.GetAlphaAssociation(1)
	if err == nil {
		t.Fatal("got no error, want a cycle")
	}
	assertAlphaError(t, err, "cycle")
}

// TestGetAlphaAssociationPrimaryAuxl checks that an auxl reference starting at the primary item is
// rejected as pointing in the wrong direction, even though its target carries an alpha auxC.
func TestGetAlphaAssociationPrimaryAuxl(t *testing.T) {
	meta := alphaTestMeta()
	meta.Iref.AddChild(&mp4.IrefTypeBox{Name: "auxl", FromItemID: 1, ToItemIDs: []uint32{2}})
	_, err := meta.GetAlphaAssociation(1)
	if err == nil {
		t.Fatal("got no error, want a wrong-direction reference")
	}
	assertAlphaError(t, err, "wrong direction")
}

// TestGetAlphaAssociationDangling checks that an auxl reference to an item missing from iinf fails.
func TestGetAlphaAssociationDangling(t *testing.T) {
	meta := alphaTestMeta()
	meta.Iref.Refs[0].FromItemID = 99
	_, err := meta.GetAlphaAssociation(1)
	if err == nil {
		t.Fatal("got no error, want a dangling reference")
	}
	assertAlphaError(t, err, "dangling")
}

// TestGetAlphaAssociationMissingDimensions checks that an alpha item without an ispe property fails.
func TestGetAlphaAssociationMissingDimensions(t *testing.T) {
	meta := alphaTestMeta()
	alphaEntry := &meta.Iprp.Ipmas[0].Entries[1]
	alphaEntry.Associations = []mp4.IpmaAssociation{{PropertyIndex: 3, Essential: true}}
	_, err := meta.GetAlphaAssociation(1)
	if err == nil {
		t.Fatal("got no error, want missing dimensions")
	}
	assertAlphaError(t, err, "no ispe property")
}

// TestGetAlphaAssociationNonAlpha checks that a non-alpha auxiliary image is not taken for the alpha
// plane, leaving the primary item without one.
func TestGetAlphaAssociationNonAlpha(t *testing.T) {
	meta := alphaTestMeta()
	meta.Iprp.Ipco.Children[2].(*mp4.AuxCBox).AuxType = testDepthURN
	_, err := meta.GetAlphaAssociation(1)
	if err == nil {
		t.Fatal("got no error, want no alpha plane")
	}
	assertAlphaError(t, err, "no alpha plane")
}

// TestGetAlphaAssociationWrongDirection checks that an auxl reference from the primary item is
// rejected even if it points at an item carrying an alpha auxC.
func TestGetAlphaAssociationWrongDirection(t *testing.T) {
	meta := alphaTestMeta()
	meta.Iref.Refs[0].FromItemID = 1
	meta.Iref.Refs[0].ToItemIDs = []uint32{2}
	_, err := meta.GetAlphaAssociation(1)
	if err == nil {
		t.Fatal("got no error, want a wrong-direction reference")
	}
	assertAlphaError(t, err, "wrong direction")
}

// TestGetAlphaAssociationMissingLocation checks that an alpha item without an iloc entry fails.
func TestGetAlphaAssociationMissingLocation(t *testing.T) {
	meta := alphaTestMeta()
	meta.Iloc.Items = meta.Iloc.Items[:1]
	_, err := meta.GetAlphaAssociation(1)
	if err == nil {
		t.Fatal("got no error, want a missing data location")
	}
	assertAlphaError(t, err, "no iloc entry")
}

// TestGetAlphaAssociationRotation checks that an irot rotation of 90 degrees swaps the displayed
// dimensions and therefore conflicts with the primary item.
func TestGetAlphaAssociationRotation(t *testing.T) {
	meta := alphaTestMeta()
	meta.Iprp.Ipco.AddChild(&mp4.IrotBox{Angle: 1}) // index 4
	meta.Iprp.Ipmas[0].Entries[1].Associations = append(
		meta.Iprp.Ipmas[0].Entries[1].Associations, mp4.IpmaAssociation{PropertyIndex: 4})
	_, err := meta.GetAlphaAssociation(1)
	if err == nil {
		t.Fatal("got no error, want a size conflict after rotation")
	}
	assertAlphaError(t, err, "size conflict")
}

// TestGetAlphaAssociationUnknownPrimary checks that an item missing from iinf fails.
func TestGetAlphaAssociationUnknownPrimary(t *testing.T) {
	meta := alphaTestMeta()
	if _, err := meta.GetAlphaAssociation(42); err == nil {
		t.Fatal("got no error, want an unknown item")
	}
}

// TestGetAlphaAssociationHEICFile checks the lookup on a real HEIC file whose primary item is a grid
// with a hidden alpha grid of the same displayed size.
func TestGetAlphaAssociationHEICFile(t *testing.T) {
	raw, err := os.ReadFile("testdata/gradient_grid_alpha.heic")
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range fileDecoders(raw) {
		t.Run(d.name, func(t *testing.T) {
			f, err := d.decode()
			if err != nil {
				t.Fatal(err)
			}
			meta := imageMeta(t, f)
			pair, err := meta.GetAlphaAssociation(3)
			if err != nil {
				t.Fatalf("got error %q, want the alpha grid pair", err)
			}
			if pair.PrimaryItemID != 3 || pair.AlphaItemID != 6 {
				t.Errorf("got item IDs primary=%d alpha=%d, want 3 and 6", pair.PrimaryItemID, pair.AlphaItemID)
			}
			if pair.Primary.ItemType != "grid" || pair.Alpha.ItemType != "grid" {
				t.Errorf("got item types %q and %q, want grid and grid", pair.Primary.ItemType, pair.Alpha.ItemType)
			}
			if pair.Primary.Width != 1024 || pair.Primary.Height != 64 ||
				pair.Alpha.Width != 1024 || pair.Alpha.Height != 64 {
				t.Errorf("got sizes primary=%dx%d alpha=%dx%d, want 1024x64 for both",
					pair.Primary.Width, pair.Primary.Height, pair.Alpha.Width, pair.Alpha.Height)
			}
			if pair.Alpha.Location == nil || pair.Alpha.Location.ConstructionMethod != mp4.IlocConstructionIdat {
				t.Errorf("alpha data is not located in idat: %+v", pair.Alpha.Location)
			}
		})
	}
}

func assertAlphaError(t *testing.T, err error, want string) {
	t.Helper()
	if !strings.Contains(err.Error(), want) {
		t.Errorf("error %q does not mention %q", err.Error(), want)
	}
}
