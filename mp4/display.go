package mp4

import (
	"errors"
	"fmt"
	"math"
)

// clapTolerance is the tolerance for comparing a rational clap value with an integer pixel position.
const clapTolerance = 1e-6

// ImageDisplay is the geometry of the displayed primary image of a HEIF, HEIC or AVIF file: its size in
// pixels and the transformation from the reconstructed image, whose size the ispe property gives, to it.
// The package does not decode the pixels, it only derives the geometry from the properties.
//
// The clap, irot and imir properties apply in the order they are associated with the item. clap crops the
// reconstructed image, and irot and imir rotate and mirror the result, as defined in
// ISO/IEC 23008-12:2025 Sec. 6.5.10 and 6.5.12.
//
// Coordinates are pixel positions in a coordinate system whose origin is the top-left corner, with x to
// the right and y downwards, so that the four corners of an image of width w and height h are (0, 0),
// (w, 0), (0, h) and (w, h). The transformation maps positions in the reconstructed image to positions in
// the displayed image and is an affine map without scaling other than the crop:
//
//	xDisplay = A*xSource + B*ySource + E
//	yDisplay = C*xSource + D*ySource + F
type ImageDisplay struct {
	// Width and Height are the size in pixels of the displayed image.
	Width, Height uint32
	// A, B, C, D, E and F are the coefficients of the affine transformation from source to display
	// coordinates, in the order of the matrix [[A B E], [C D F]]. For a crop they are rational values,
	// for a rotation or a mirror they are integers.
	A, B, C, D, E, F float64
}

// Map returns the display coordinates that the source coordinates (x, y) map to.
func (d *ImageDisplay) Map(x, y float64) (dx, dy float64) {
	return d.A*x + d.B*y + d.E, d.C*x + d.D*y + d.F
}

// transform2D is an affine transformation in the display coordinate system, with width and height the
// size of the image after the transformation.
type transform2D struct {
	width, height    uint32
	a, b, c, d, e, f float64
}

// compose extends t with next, so that next is applied after t.
func (t *transform2D) compose(next *transform2D) {
	// (x', y') = t(x, y), (x'', y'') = next(x', y'). Keep the old coefficients until all are computed.
	oa, ob, oc, od, oe, of := t.a, t.b, t.c, t.d, t.e, t.f
	t.a = next.a*oa + next.b*oc
	t.b = next.a*ob + next.b*od
	t.e = next.a*oe + next.b*of + next.e
	t.c = next.c*oa + next.d*oc
	t.d = next.c*ob + next.d*od
	t.f = next.c*oe + next.d*of + next.f
	t.width, t.height = next.width, next.height
}

// GetPrimaryImageDisplay returns the display geometry of the primary image of the meta box, derived from
// its ispe, clap, irot and imir properties in the order they apply. It does not decode the pixels.
//
// An image without clap, irot or imir keeps its ispe size, with an identity transformation. It returns an
// error if there is no primary item or ispe property, if a clap crop is invalid or goes outside the image,
// or if an item has more than one property of one of these four types.
func (b *MetaBox) GetPrimaryImageDisplay() (*ImageDisplay, error) {
	if b == nil || b.Pitm == nil {
		return nil, errors.New("no primary item (pitm)")
	}
	return b.GetImageDisplay(b.Pitm.ItemID)
}

// GetImageDisplay returns the display geometry of the image item with itemID, derived from its ispe, clap,
// irot and imir properties in the order they apply. See GetPrimaryImageDisplay for the geometry and the
// error cases.
func (b *MetaBox) GetImageDisplay(itemID uint32) (*ImageDisplay, error) {
	if b == nil || b.Iprp == nil {
		return nil, fmt.Errorf("item %d: no item properties box (iprp)", itemID)
	}
	props := b.Iprp.GetItemProperties(itemID)
	if len(props) == 0 {
		return nil, fmt.Errorf("item %d has no properties", itemID)
	}
	var (
		ispe *IspeBox
		clap *ClapBox
		irot *IrotBox
		imir *ImirBox
	)
	for _, p := range props {
		switch prop := p.Property.(type) {
		case *IspeBox:
			if ispe != nil {
				return nil, fmt.Errorf("item %d has more than one ispe property", itemID)
			}
			ispe = prop
		case *ClapBox:
			if clap != nil {
				return nil, fmt.Errorf("item %d has more than one clap property", itemID)
			}
			clap = prop
		case *IrotBox:
			if irot != nil {
				return nil, fmt.Errorf("item %d has more than one irot property", itemID)
			}
			irot = prop
		case *ImirBox:
			if imir != nil {
				return nil, fmt.Errorf("item %d has more than one imir property", itemID)
			}
			imir = prop
		}
	}
	if ispe == nil {
		return nil, fmt.Errorf("item %d has no ispe property with its size", itemID)
	}
	if ispe.ImageWidth == 0 || ispe.ImageHeight == 0 {
		return nil, fmt.Errorf("item %d: ispe size %dx%d is zero", itemID, ispe.ImageWidth, ispe.ImageHeight)
	}

	current := transform2D{
		width: ispe.ImageWidth, height: ispe.ImageHeight,
		a: 1, d: 1,
	}
	// The properties apply in the order they are associated with the item. clap comes first in practice,
	// but any order is handled, since each transformation takes its input size from the one before it.
	for _, p := range props {
		var next *transform2D
		switch prop := p.Property.(type) {
		case *ClapBox:
			t, err := clapTransform(prop, current.width, current.height, itemID)
			if err != nil {
				return nil, err
			}
			next = t
		case *IrotBox:
			next = irotTransform(prop, current.width, current.height)
		case *ImirBox:
			next = imirTransform(prop, current.width, current.height)
		default:
			continue
		}
		current.compose(next)
	}
	return &ImageDisplay{
		Width: current.width, Height: current.height,
		A: current.a, B: current.b, C: current.c, D: current.d, E: current.e, F: current.f,
	}, nil
}

// irotTransform returns the transformation of an image of width w and height h by an irot property.
// The angle counts 90-degree steps anti-clockwise, as ISO/IEC 23008-12:2025 Sec. 6.5.10 defines.
func irotTransform(irot *IrotBox, w, h uint32) *transform2D {
	t := transform2D{width: w, height: h, a: 1, d: 1}
	switch irot.Angle {
	case 1: // 90 degrees anti-clockwise: (x, y) -> (y, w-x)
		t = transform2D{width: h, height: w, b: 1, c: -1, f: float64(w)}
	case 2: // 180 degrees: (x, y) -> (w-x, h-y)
		t = transform2D{width: w, height: h, a: -1, d: -1, e: float64(w), f: float64(h)}
	case 3: // 270 degrees anti-clockwise: (x, y) -> (h-y, x)
		t = transform2D{width: h, height: w, b: -1, c: 1, e: float64(h)}
	}
	return &t
}

// imirTransform returns the transformation of an image of width w and height h by an imir property.
// A vertical axis exchanges top and bottom, a horizontal axis left and right, as
// ISO/IEC 23008-12:2025 Sec. 6.5.12 defines.
func imirTransform(imir *ImirBox, w, h uint32) *transform2D {
	if imir.Axis == ImirAxisHorizontal {
		// Left and right exchanged: (x, y) -> (w-x, y)
		return &transform2D{width: w, height: h, a: -1, d: 1, e: float64(w)}
	}
	// Top and bottom exchanged: (x, y) -> (x, h-y)
	return &transform2D{width: w, height: h, a: 1, d: -1, f: float64(h)}
}

// clapTransform returns the crop of an image of width w and height h by a clap property. The clean
// aperture is centred on the point that the offsets give, and its size and position are rational values
// of the four-character type, as ISO/IEC 14496-12:2026 Sec. 12.1.4 defines.
func clapTransform(clap *ClapBox, w, h uint32, itemID uint32) (*transform2D, error) {
	apW, err := clapRatio(clap.CleanApertureWidthN, clap.CleanApertureWidthD, itemID, "clean aperture width")
	if err != nil {
		return nil, err
	}
	apH, err := clapRatio(clap.CleanApertureHeightN, clap.CleanApertureHeightD, itemID, "clean aperture height")
	if err != nil {
		return nil, err
	}
	offX, err := clapRatio(clap.HorizOffN, clap.HorizOffD, itemID, "horizontal offset")
	if err != nil {
		return nil, err
	}
	offY, err := clapRatio(clap.VertOffN, clap.VertOffD, itemID, "vertical offset")
	if err != nil {
		return nil, err
	}
	if apW <= 0 || apH <= 0 {
		return nil, fmt.Errorf("item %d: clap clean aperture %gx%g is not positive", itemID, apW, apH)
	}
	if apW > float64(w) || apH > float64(h) {
		return nil, fmt.Errorf("item %d: clap clean aperture %gx%g does not fit in the %dx%d image",
			itemID, apW, apH, w, h)
	}
	// A clean aperture spans whole pixels, so its width and height are integer pixel positions.
	dw, err := clapPixelSize(apW, w, itemID, "width")
	if err != nil {
		return nil, err
	}
	dh, err := clapPixelSize(apH, h, itemID, "height")
	if err != nil {
		return nil, err
	}
	// The centre of the clean aperture is the image centre plus the offset, counted in pixel positions.
	centerX, centerY := float64(w)/2+offX, float64(h)/2+offY
	left, top := centerX-apW/2, centerY-apH/2
	right, bottom := left+apW, top+apH
	if left < -clapTolerance || top < -clapTolerance ||
		right > float64(w)+clapTolerance || bottom > float64(h)+clapTolerance {
		return nil, fmt.Errorf("item %d: clap crop from (%g, %g) to (%g, %g) goes outside the %dx%d image",
			itemID, left, top, right, bottom, w, h)
	}
	// The displayed image is the clean aperture, so source position (left, top) maps to (0, 0).
	return &transform2D{
		width: dw, height: dh,
		a: 1, d: 1, e: -left, f: -top,
	}, nil
}

// clapRatio returns the value n/d of a clap field, or an error for a zero denominator.
func clapRatio(n, d uint32, itemID uint32, name string) (float64, error) {
	if d == 0 {
		return 0, fmt.Errorf("item %d: clap %s has a zero denominator", itemID, name)
	}
	return float64(n) / float64(d), nil
}

// clapPixelSize returns the integer pixel size of a clean-aperture dimension, which must be within
// tolerance of an integer and not larger than the source dimension.
func clapPixelSize(aperture float64, source uint32, itemID uint32, name string) (uint32, error) {
	rounded := math.Round(aperture)
	if math.Abs(aperture-rounded) > clapTolerance {
		return 0, fmt.Errorf("item %d: clap clean aperture %s %g is not an integer pixel size",
			itemID, name, aperture)
	}
	if rounded < 1 || rounded > float64(source) {
		return 0, fmt.Errorf("item %d: clap clean aperture %s %g does not fit in %d pixels",
			itemID, name, aperture, source)
	}
	return uint32(rounded), nil
}
