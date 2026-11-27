package mp4

import (
	"fmt"
)

// AuxTypeAlphaHEVC is the AuxType URN of an HEVC alpha plane, ISO/IEC 23008-12:2025 Sec. B.2.3.
const AuxTypeAlphaHEVC = "urn:mpeg:hevc:2015:auxid:1"

// AuxTypeAlpha is the codec-independent AuxType URN of an alpha plane,
// ISO/IEC 23008-12:2025 Sec. 6.5.8.
const AuxTypeAlpha = "urn:mpeg:mpegB:cicp:systems:auxiliary:alpha"

// alphaAuxTypes are the AuxType values that mark an auxiliary image item as an alpha plane.
var alphaAuxTypes = map[string]bool{
	AuxTypeAlphaHEVC: true,
	AuxTypeAlpha:     true,
}

// AlphaImagePair is a primary image item and the alpha plane that belongs to it.
//
// It gives the item IDs and the image information of both items, but no pixels: the caller reads and
// decodes the coded image data itself from the data locations.
type AlphaImagePair struct {
	PrimaryItemID uint32
	AlphaItemID   uint32
	Primary       *ItemImageInfo
	Alpha         *ItemImageInfo
}

// ItemImageInfo describes one image item of an [AlphaImagePair].
//
// ItemType is the type of the item, such as "hvc1", "av01" or "grid". Width and Height are the
// displayed pixel dimensions, taken from its ispe property after an irot rotation of 90 or 270 degrees.
// Location is the entry of iloc that tells where the coded image data is stored, without the data
// itself: construction method 0 points into the file or a referenced data source, method 1 into the
// idat box of the same meta box, and method 2 into another item.
type ItemImageInfo struct {
	ItemType string
	Width    uint32
	Height   uint32
	Location *IlocItem
}

// GetAlphaAssociation looks up the alpha plane that belongs to the primary image item primaryItemID.
//
// It follows auxl item references from auxiliary images to their primary image, as defined in
// ISO/IEC 23008-12:2025 Sec. 6.4.5, and only accepts auxiliary items whose auxC property carries an
// alpha AuxType. It is read-only and neither decodes nor composes pixels.
//
// It returns an error when primaryItemID is not an image item, when an auxl reference is dangling or
// points in the wrong direction, when an alpha candidate lacks display dimensions or a data location,
// when the displayed dimensions of the two items differ, when auxl references form a cycle, or when
// more than one alpha candidate remains. Auxiliary images of another kind, such as a depth map, are
// skipped. With no error, exactly one alpha plane is associated with the primary item.
func (m *MetaBox) GetAlphaAssociation(primaryItemID uint32) (*AlphaImagePair, error) {
	if m.Iinf == nil || m.Iloc == nil || m.Iprp == nil {
		return nil, fmt.Errorf("alpha association: meta box lacks iinf, iloc or iprp")
	}
	primaryInfe := m.Iinf.GetInfe(primaryItemID)
	if primaryInfe == nil {
		return nil, fmt.Errorf("alpha association: no item %d in iinf", primaryItemID)
	}
	primaryWidth, primaryHeight, err := m.displaySize(primaryItemID)
	if err != nil {
		return nil, fmt.Errorf("alpha association: %w", err)
	}
	primaryLocation := m.getIlocItem(primaryItemID)
	if primaryLocation == nil {
		return nil, fmt.Errorf("alpha association: primary item %d has no iloc entry", primaryItemID)
	}

	var candidates []uint32
	var invalidRefs []string
	if m.Iref != nil {
		for _, ref := range m.Iref.Refs {
			if ref.Name != "auxl" {
				continue
			}
			// The reference must go from an auxiliary item to its primary item. An auxl that starts
			// at the primary item points in the wrong direction.
			if ref.FromItemID == primaryItemID {
				invalidRefs = append(invalidRefs,
					fmt.Sprintf("auxl reference from primary item %d to %v points in the wrong direction, "+
						"the auxiliary item must refer to its primary item", primaryItemID, ref.ToItemIDs))
				continue
			}
			pointsAtPrimary := false
			for _, toID := range ref.ToItemIDs {
				if toID == primaryItemID {
					pointsAtPrimary = true
					break
				}
			}
			if !pointsAtPrimary {
				continue
			}
			if err := m.checkAuxlNoCycle(ref.FromItemID); err != nil {
				invalidRefs = append(invalidRefs, err.Error())
				continue
			}
			if m.Iinf.GetInfe(ref.FromItemID) == nil {
				invalidRefs = append(invalidRefs,
					fmt.Sprintf("auxl from item %d to item %d is dangling: item %d is not in iinf",
						ref.FromItemID, primaryItemID, ref.FromItemID))
				continue
			}
			auxC := m.auxC(ref.FromItemID)
			if auxC == nil || !alphaAuxTypes[auxC.AuxType] {
				continue // Another kind of auxiliary image, such as a depth map.
			}
			candidates = append(candidates, ref.FromItemID)
		}
	}
	if len(invalidRefs) > 0 {
		return nil, fmt.Errorf("alpha association: %s", joinMessages(invalidRefs))
	}
	if len(candidates) == 0 {
		return nil, fmt.Errorf("alpha association: primary item %d has no alpha plane", primaryItemID)
	}
	if len(candidates) > 1 {
		return nil, fmt.Errorf("alpha association: primary item %d has %d alpha candidates %v, want one",
			primaryItemID, len(candidates), candidates)
	}

	alphaItemID := candidates[0]
	alphaWidth, alphaHeight, err := m.displaySize(alphaItemID)
	if err != nil {
		return nil, fmt.Errorf("alpha association: %w", err)
	}
	if alphaWidth != primaryWidth || alphaHeight != primaryHeight {
		return nil, fmt.Errorf("alpha association: size conflict, primary item %d is %dx%d but alpha item %d is %dx%d",
			primaryItemID, primaryWidth, primaryHeight, alphaItemID, alphaWidth, alphaHeight)
	}
	alphaLocation := m.getIlocItem(alphaItemID)
	if alphaLocation == nil {
		return nil, fmt.Errorf("alpha association: alpha item %d has no iloc entry", alphaItemID)
	}
	alphaInfe := m.Iinf.GetInfe(alphaItemID)
	return &AlphaImagePair{
		PrimaryItemID: primaryItemID,
		AlphaItemID:   alphaItemID,
		Primary: &ItemImageInfo{
			ItemType: primaryInfe.ItemType,
			Width:    primaryWidth,
			Height:   primaryHeight,
			Location: primaryLocation,
		},
		Alpha: &ItemImageInfo{
			ItemType: alphaInfe.ItemType,
			Width:    alphaWidth,
			Height:   alphaHeight,
			Location: alphaLocation,
		},
	}, nil
}

// getIlocItem returns the iloc entry of itemID, or nil if there is none.
func (m *MetaBox) getIlocItem(itemID uint32) *IlocItem {
	for i := range m.Iloc.Items {
		if m.Iloc.Items[i].ItemID == itemID {
			return &m.Iloc.Items[i]
		}
	}
	return nil
}

// itemProperties returns the ipco properties associated with itemID, or nil if the item has no ipma entry.
func (m *MetaBox) itemProperties(itemID uint32) []Box {
	if m.Iprp == nil || m.Iprp.Ipco == nil {
		return nil
	}
	for _, ipma := range m.Iprp.Ipmas {
		for _, entry := range ipma.Entries {
			if entry.ItemID != itemID {
				continue
			}
			properties := make([]Box, 0, len(entry.Associations))
			for _, association := range entry.Associations {
				if property := m.Iprp.Ipco.GetProperty(association.PropertyIndex); property != nil {
					properties = append(properties, property)
				}
			}
			return properties
		}
	}
	return nil
}

// displaySize returns the displayed width and height in pixels of itemID, applying an irot rotation
// of 90 or 270 degrees to the dimensions of the ispe property.
func (m *MetaBox) displaySize(itemID uint32) (width, height uint32, err error) {
	var ispe *IspeBox
	var irot *IrotBox
	for _, property := range m.itemProperties(itemID) {
		switch p := property.(type) {
		case *IspeBox:
			ispe = p
		case *IrotBox:
			irot = p
		}
	}
	if ispe == nil {
		return 0, 0, fmt.Errorf("item %d has no ispe property with display dimensions", itemID)
	}
	width, height = ispe.ImageWidth, ispe.ImageHeight
	if irot != nil && irot.Angle%2 == 1 {
		width, height = height, width
	}
	return width, height, nil
}

// auxC returns the auxC property of itemID, or nil if the item has none.
func (m *MetaBox) auxC(itemID uint32) *AuxCBox {
	for _, property := range m.itemProperties(itemID) {
		if auxC, ok := property.(*AuxCBox); ok {
			return auxC
		}
	}
	return nil
}

// checkAuxlNoCycle follows all auxl references starting at itemID and returns an error if they loop
// back to an item on the current reference chain.
func (m *MetaBox) checkAuxlNoCycle(startID uint32) error {
	const (
		white = iota
		gray  // on the current reference chain
		black // fully explored
	)
	color := map[uint32]int{}
	type frame struct {
		id      uint32
		targets []uint32
		index   int
	}
	color[startID] = gray
	stack := []frame{{id: startID, targets: m.auxlTargets(startID)}}
	for len(stack) > 0 {
		top := &stack[len(stack)-1]
		if top.index >= len(top.targets) {
			color[top.id] = black
			stack = stack[:len(stack)-1]
			continue
		}
		target := top.targets[top.index]
		top.index++
		switch color[target] {
		case gray:
			return fmt.Errorf("auxl references form a cycle at item %d", target)
		case black:
			continue
		default:
			color[target] = gray
			stack = append(stack, frame{id: target, targets: m.auxlTargets(target)})
		}
	}
	return nil
}

// auxlTargets returns the items that itemID refers to with auxl references.
func (m *MetaBox) auxlTargets(itemID uint32) []uint32 {
	if m.Iref == nil {
		return nil
	}
	var targets []uint32
	for _, ref := range m.Iref.Refs {
		if ref.Name == "auxl" && ref.FromItemID == itemID {
			targets = append(targets, ref.ToItemIDs...)
		}
	}
	return targets
}

// joinMessages joins error messages with "; ".
func joinMessages(messages []string) string {
	result := ""
	for i, message := range messages {
		if i > 0 {
			result += "; "
		}
		result += message
	}
	return result
}
