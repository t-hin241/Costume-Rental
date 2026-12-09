package media

import (
	"bytes"
	"encoding/binary"
)

// StripMetadata returns the image without the data a camera or editor adds
// about it (EXIF with GPS position, XMP, IPTC, comments, timestamps), and
// without anything appended after its end. Pixels are not decoded and
// re-encoded, so quality and colour profiles are kept; only the parts the
// picture needs to display are copied (an allowlist). The JPEG orientation
// survives as a minimal EXIF block, or phone photos taken upright would show
// on their side. A file whose structure does not parse is ErrUnsupportedImage.
func StripMetadata(data []byte, f Format) ([]byte, error) {
	var out []byte
	var ok bool
	switch f {
	case jpegFormat:
		out, ok = stripJPEG(data)
	case pngFormat:
		out, ok = stripPNG(data)
	case webpFormat:
		out, ok = stripWebP(data)
	}
	if !ok {
		return nil, ErrUnsupportedImage
	}
	return out, nil
}

// JPEG markers.
const (
	markerSOI  = 0xD8
	markerEOI  = 0xD9
	markerSOS  = 0xDA
	markerAPP0 = 0xE0
	markerAPP1 = 0xE1
	markerAPP2 = 0xE2
	markerAP14 = 0xEE
	markerCOM  = 0xFE
)

var (
	exifHeader = []byte("Exif\x00\x00")
	jfifHeader = []byte("JFIF\x00")
	iccHeader  = []byte("ICC_PROFILE\x00")
	adobe      = []byte("Adobe")
)

// keepJPEGSegment: every non-APP segment is image data or tables; of the
// APP segments only JFIF, the ICC colour profile and Adobe's colour
// transform matter for display.
func keepJPEGSegment(marker byte, payload []byte) bool {
	switch {
	case marker == markerCOM:
		return false
	case marker == markerAPP0:
		return bytes.HasPrefix(payload, jfifHeader)
	case marker == markerAPP2:
		return bytes.HasPrefix(payload, iccHeader)
	case marker == markerAP14:
		return bytes.HasPrefix(payload, adobe)
	case marker >= markerAPP0 && marker <= 0xEF:
		return false
	}
	return true
}

func stripJPEG(data []byte) ([]byte, bool) {
	if len(data) < 4 || data[0] != 0xFF || data[1] != markerSOI {
		return nil, false
	}
	out := make([]byte, 0, len(data))
	out = append(out, 0xFF, markerSOI)
	var orientation uint16
	// Where the orientation block goes: after SOI, or after JFIF if it leads.
	insertAt := len(out)
	i := 2
	for {
		// Fill bytes (0xFF) may precede a marker.
		if i >= len(data) || data[i] != 0xFF {
			return nil, false
		}
		for i < len(data) && data[i] == 0xFF {
			i++
		}
		if i >= len(data) {
			return nil, false
		}
		marker := data[i]
		i++
		switch {
		case marker == markerEOI:
			// Anything after the end, such as the extra pictures phones append
			// (each with its own EXIF), is dropped.
			out = append(out, 0xFF, markerEOI)
			return withOrientation(out, insertAt, orientation), true
		case marker == 0x01 || (marker >= 0xD0 && marker <= 0xD7) || marker == markerSOI:
			// Markers without a length; RST only belongs inside scan data.
			if marker != 0x01 {
				return nil, false
			}
			out = append(out, 0xFF, marker)
			continue
		}
		if i+2 > len(data) {
			return nil, false
		}
		n := int(binary.BigEndian.Uint16(data[i:]))
		if n < 2 || i+n > len(data) {
			return nil, false
		}
		payload := data[i+2 : i+n]
		segment := data[i-2 : i+n]
		i += n
		if marker == markerAPP1 && bytes.HasPrefix(payload, exifHeader) && orientation == 0 {
			orientation = exifOrientation(payload[len(exifHeader):])
		}
		if keepJPEGSegment(marker, payload) {
			out = append(out, segment...)
			if marker == markerAPP0 && insertAt == 2 && len(out) == 2+len(segment) {
				insertAt = len(out)
			}
		}
		if marker != markerSOS {
			continue
		}
		// Entropy-coded data runs to the next marker that is neither a
		// stuffed 0xFF00 nor a restart marker. A run of 0xFF is fill: the
		// last one starts the marker, the others are copied as they are.
		start := i
		for {
			if i+1 >= len(data) {
				return nil, false
			}
			if data[i] != 0xFF {
				i++
				continue
			}
			next := data[i+1]
			if next == 0xFF {
				i++
				continue
			}
			if next == 0x00 || (next >= 0xD0 && next <= 0xD7) {
				i += 2
				continue
			}
			break
		}
		out = append(out, data[start:i]...)
	}
}

// exifOrientation reads tag 0x0112 of IFD0 from a TIFF block; 0 when absent,
// unreadable or not one of the eight defined values.
func exifOrientation(tiff []byte) uint16 {
	if len(tiff) < 8 {
		return 0
	}
	var order binary.ByteOrder
	switch string(tiff[:2]) {
	case "II":
		order = binary.LittleEndian
	case "MM":
		order = binary.BigEndian
	default:
		return 0
	}
	if order.Uint16(tiff[2:]) != 42 {
		return 0
	}
	ifd := int(order.Uint32(tiff[4:]))
	if ifd < 8 || ifd+2 > len(tiff) {
		return 0
	}
	count := int(order.Uint16(tiff[ifd:]))
	for k := range count {
		e := ifd + 2 + 12*k
		if e+12 > len(tiff) {
			return 0
		}
		const tagOrientation, typeShort = 0x0112, 3
		if order.Uint16(tiff[e:]) == tagOrientation && order.Uint16(tiff[e+2:]) == typeShort && order.Uint32(tiff[e+4:]) == 1 {
			if v := order.Uint16(tiff[e+8:]); v >= 1 && v <= 8 {
				return v
			}
			return 0
		}
	}
	return 0
}

// withOrientation inserts an EXIF block holding only the orientation, when
// the picture is not upright as stored.
func withOrientation(out []byte, at int, orientation uint16) []byte {
	if orientation <= 1 {
		return out
	}
	block := []byte{
		0xFF, markerAPP1, 0x00, 0x22, // length 34
		'E', 'x', 'i', 'f', 0, 0,
		'M', 'M', 0x00, 0x2A, 0x00, 0x00, 0x00, 0x08, // big-endian TIFF, IFD0 at 8
		0x00, 0x01, // one entry
		0x01, 0x12, 0x00, 0x03, 0x00, 0x00, 0x00, 0x01, // orientation, SHORT, count 1
		byte(orientation >> 8), byte(orientation), 0x00, 0x00,
		0x00, 0x00, 0x00, 0x00, // no next IFD
	}
	res := make([]byte, 0, len(out)+len(block))
	res = append(res, out[:at]...)
	res = append(res, block...)
	return append(res, out[at:]...)
}

const pngSignature = "\x89PNG\r\n\x1a\n"

// pngKeep: ancillary chunks that change how the picture displays (colour,
// transparency, density, animation). Text, EXIF, time and private chunks go.
var pngKeep = map[string]bool{
	"tRNS": true, "gAMA": true, "cHRM": true, "sRGB": true, "iCCP": true, "cICP": true, "mDCV": true, "cLLI": true,
	"sBIT": true, "bKGD": true, "pHYs": true, "hIST": true, "sPLT": true, "acTL": true, "fcTL": true, "fdAT": true,
}

func stripPNG(data []byte) ([]byte, bool) {
	if !bytes.HasPrefix(data, []byte(pngSignature)) {
		return nil, false
	}
	out := make([]byte, 0, len(data))
	out = append(out, pngSignature...)
	i := len(pngSignature)
	for i+12 <= len(data) {
		n := int(binary.BigEndian.Uint32(data[i:]))
		if n > len(data)-i-12 {
			return nil, false
		}
		kind := string(data[i+4 : i+8])
		chunk := data[i : i+12+n]
		i += 12 + n
		// An upper-case first letter marks a critical chunk, needed to decode.
		if critical := kind[0] >= 'A' && kind[0] <= 'Z'; critical || pngKeep[kind] {
			out = append(out, chunk...)
		}
		if kind == "IEND" {
			return out, true
		}
	}
	return nil, false
}

// webpKeep: the chunks of the WebP container that carry the picture, its
// colour profile or its animation. EXIF and XMP go.
var webpKeep = map[string]bool{"VP8 ": true, "VP8L": true, "VP8X": true, "ALPH": true, "ANIM": true, "ANMF": true, "ICCP": true}

func stripWebP(data []byte) ([]byte, bool) {
	if len(data) < 12 || string(data[:4]) != "RIFF" || string(data[8:12]) != "WEBP" {
		return nil, false
	}
	size := int(binary.LittleEndian.Uint32(data[4:]))
	if size < 4 || size > len(data)-8 {
		return nil, false
	}
	data = data[:8+size] // anything after the RIFF container is dropped
	out := make([]byte, 12, len(data))
	copy(out, data[:12])
	picture := false
	for i := 12; i < len(data); {
		if i+8 > len(data) {
			return nil, false
		}
		kind := string(data[i : i+4])
		n := int(binary.LittleEndian.Uint32(data[i+4:]))
		padded := n + n&1
		if padded > len(data)-i-8 {
			return nil, false
		}
		chunk := data[i : i+8+padded]
		i += 8 + padded
		if !webpKeep[kind] {
			continue
		}
		start := len(out)
		out = append(out, chunk...)
		switch kind {
		case "VP8X":
			if n < 10 {
				return nil, false
			}
			const flagEXIF, flagXMP = 0x08, 0x04
			out[start+8] &^= flagEXIF | flagXMP
		case "VP8 ", "VP8L", "ANMF":
			picture = true
		}
	}
	if !picture {
		return nil, false
	}
	binary.LittleEndian.PutUint32(out[4:], uint32(len(out)-8))
	return out, true
}
