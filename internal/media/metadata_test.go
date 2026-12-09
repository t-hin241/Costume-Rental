package media_test

import (
	"bytes"
	"encoding/binary"
	"errors"
	"hash/crc32"
	"image"
	"image/color"
	"image/jpeg"
	"image/png"
	"testing"

	"webee_rentor/internal/media"
)

// secret stands for what a phone writes about where a photo was taken.
const secret = "GPS 10.7769N 106.7009E"

var (
	jpegFormat, _ = media.FormatOf("00000000-0000-0000-0000-000000000000.jpg")
	pngFormat, _  = media.FormatOf("00000000-0000-0000-0000-000000000000.png")
	webpFormat, _ = media.FormatOf("00000000-0000-0000-0000-000000000000.webp")
)

// noisy is a picture whose JPEG scan data has stuffed 0xFF bytes.
func noisy() image.Image {
	img := image.NewRGBA(image.Rect(0, 0, 32, 24))
	for x := range 32 {
		for y := range 24 {
			img.Set(x, y, color.RGBA{uint8(x * 37), uint8(y * 91), uint8(x * y), 255})
		}
	}
	return img
}

func encodeJPEG(t *testing.T, img image.Image) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, img, &jpeg.Options{Quality: 95}); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func segment(marker byte, payload []byte) []byte {
	out := []byte{0xFF, marker, 0, 0}
	binary.BigEndian.PutUint16(out[2:], uint16(len(payload)+2))
	return append(out, payload...)
}

// exifWith is an EXIF APP1 payload (little-endian, as most phones write it)
// holding an orientation and a description carrying the secret.
func exifWith(orientation uint16) []byte {
	tiff := []byte{'I', 'I', 42, 0, 8, 0, 0, 0}
	le := binary.LittleEndian
	tiff = le.AppendUint16(tiff, 2)
	// Orientation, SHORT, 1, value.
	tiff = le.AppendUint16(tiff, 0x0112)
	tiff = le.AppendUint16(tiff, 3)
	tiff = le.AppendUint32(tiff, 1)
	tiff = le.AppendUint16(tiff, orientation)
	tiff = le.AppendUint16(tiff, 0)
	// ImageDescription, ASCII, pointing after the IFD.
	desc := secret + "\x00"
	tiff = le.AppendUint16(tiff, 0x010E)
	tiff = le.AppendUint16(tiff, 2)
	tiff = le.AppendUint32(tiff, uint32(len(desc)))
	tiff = le.AppendUint32(tiff, uint32(8+2+2*12+4))
	tiff = le.AppendUint32(tiff, 0) // no next IFD
	tiff = append(tiff, desc...)
	return append([]byte("Exif\x00\x00"), tiff...)
}

// withSegments puts segments right after SOI.
func withSegments(jpg []byte, segs ...[]byte) []byte {
	out := append([]byte{}, jpg[:2]...)
	for _, s := range segs {
		out = append(out, s...)
	}
	return append(out, jpg[2:]...)
}

func decode(t *testing.T, data []byte) image.Image {
	t.Helper()
	img, _, err := image.Decode(bytes.NewReader(data))
	if err != nil {
		t.Fatal(err)
	}
	return img
}

func samePixels(t *testing.T, a, b image.Image) {
	t.Helper()
	if a.Bounds() != b.Bounds() {
		t.Fatalf("bounds %v != %v", a.Bounds(), b.Bounds())
	}
	for x := a.Bounds().Min.X; x < a.Bounds().Max.X; x++ {
		for y := a.Bounds().Min.Y; y < a.Bounds().Max.Y; y++ {
			if a.At(x, y) != b.At(x, y) {
				t.Fatalf("pixel %d,%d differs: the picture must not be re-encoded", x, y)
			}
		}
	}
}

func strip(t *testing.T, data []byte, f media.Format) []byte {
	t.Helper()
	out, err := media.StripMetadata(data, f)
	if err != nil {
		t.Fatal(err)
	}
	again, err := media.StripMetadata(out, f)
	if err != nil || !bytes.Equal(again, out) {
		t.Fatalf("stripping twice must change nothing: %v", err)
	}
	return out
}

func TestJPEGLosesCameraDataButKeepsPixelsColourAndOrientation(t *testing.T) {
	plain := encodeJPEG(t, noisy())
	icc := segment(0xE2, append([]byte("ICC_PROFILE\x00\x01\x01"), "profile"...))
	phone := withSegments(plain,
		segment(0xE1, exifWith(6)),
		segment(0xE1, []byte("http://ns.adobe.com/xap/1.0/\x00<x:xmpmeta>"+secret+"</x:xmpmeta>")),
		segment(0xED, []byte("Photoshop 3.0\x00"+secret)), // IPTC
		segment(0xFE, []byte(secret)),                     // comment
		icc,
	)
	// Phones append further pictures (previews, depth) after the end.
	phone = append(phone, withSegments(plain, segment(0xE1, exifWith(1)))...)

	out := strip(t, phone, jpegFormat)
	if bytes.Contains(out, []byte(secret)) || bytes.Contains(out, []byte("xmpmeta")) || bytes.Contains(out, []byte("Photoshop")) {
		t.Fatal("camera data left in the file")
	}
	if !bytes.Contains(out, icc) {
		t.Fatal("the colour profile must stay")
	}
	if bytes.Count(out, []byte{0xFF, 0xD8}) != 1 || !bytes.HasSuffix(out, []byte{0xFF, 0xD9}) {
		t.Fatal("anything after the end of the picture must go")
	}
	// Only the orientation is left, big-endian, value 6.
	want := []byte("Exif\x00\x00MM\x00\x2A\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06")
	if !bytes.Contains(out, want) || bytes.Count(out, []byte("Exif\x00\x00")) != 1 {
		t.Fatal("the orientation must survive in a minimal EXIF block")
	}
	samePixels(t, decode(t, plain), decode(t, out))
	if f, err := media.DetectImage(out); err != nil || f != jpegFormat {
		t.Fatalf("stripped file = %v, %v", f, err)
	}
}

func TestUprightJPEGKeepsNoEXIFAtAll(t *testing.T) {
	plain := encodeJPEG(t, noisy())
	jfif := segment(0xE0, []byte("JFIF\x00\x01\x01\x00\x00\x01\x00\x01\x00\x00"))
	out := strip(t, withSegments(plain, jfif, segment(0xE1, exifWith(1))), jpegFormat)
	if bytes.Contains(out, []byte("Exif")) || !bytes.HasPrefix(out, append([]byte{0xFF, 0xD8}, jfif...)) {
		t.Fatal("upright photo: JFIF stays first, no EXIF")
	}
	// A rotated photo with JFIF gets its orientation right after JFIF.
	out = strip(t, withSegments(plain, jfif, segment(0xE1, exifWith(8))), jpegFormat)
	if !bytes.HasPrefix(out[2+len(jfif):], []byte{0xFF, 0xE1, 0x00, 0x22, 'E', 'x', 'i', 'f'}) {
		t.Fatal("orientation block belongs after JFIF")
	}
	if !bytes.Equal(strip(t, plain, jpegFormat), plain) {
		t.Fatal("a clean file is left byte for byte")
	}
}

// pngChunk builds a chunk with its CRC.
func pngChunk(kind string, data []byte) []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(len(data)))
	out = append(out, kind...)
	out = append(out, data...)
	return binary.BigEndian.AppendUint32(out, crc32.ChecksumIEEE(append([]byte(kind), data...)))
}

func TestPNGLosesTextEXIFAndTimeButKeepsDisplayChunks(t *testing.T) {
	var b bytes.Buffer
	if err := png.Encode(&b, noisy()); err != nil {
		t.Fatal(err)
	}
	plain := b.Bytes()
	ihdrEnd := 8 + 12 + 13
	gama := pngChunk("gAMA", []byte{0, 0, 0xB1, 0x8F})
	var extra []byte
	extra = append(extra, gama...)
	extra = append(extra, pngChunk("eXIf", exifWith(1)[6:])...)
	extra = append(extra, pngChunk("tEXt", []byte("Comment\x00"+secret))...)
	extra = append(extra, pngChunk("iTXt", []byte("XML:com.adobe.xmp\x00\x00\x00\x00\x00"+secret))...)
	extra = append(extra, pngChunk("tIME", []byte{0x07, 0xEA, 12, 9, 10, 0, 0})...)
	extra = append(extra, pngChunk("prVt", []byte(secret))...) // a private chunk
	phone := append(append(append([]byte{}, plain[:ihdrEnd]...), extra...), plain[ihdrEnd:]...)
	phone = append(phone, secret...) // trailing bytes

	out := strip(t, phone, pngFormat)
	if bytes.Contains(out, []byte(secret)) || bytes.Contains(out, []byte("eXIf")) || bytes.Contains(out, []byte("tIME")) {
		t.Fatal("metadata left in the PNG")
	}
	if !bytes.Contains(out, gama) {
		t.Fatal("gamma changes how it displays and must stay")
	}
	samePixels(t, decode(t, plain), decode(t, out))
}

// webp builds a RIFF WebP from chunks.
func webp(chunks ...[]byte) []byte {
	var body []byte
	for _, c := range chunks {
		body = append(body, c...)
	}
	out := []byte("RIFF")
	out = binary.LittleEndian.AppendUint32(out, uint32(4+len(body)))
	out = append(out, "WEBP"...)
	return append(out, body...)
}

func riffChunk(kind string, data []byte) []byte {
	out := append([]byte(kind), binary.LittleEndian.AppendUint32(nil, uint32(len(data)))...)
	out = append(out, data...)
	if len(data)%2 == 1 {
		out = append(out, 0)
	}
	return out
}

func TestWebPLosesEXIFAndXMPChunks(t *testing.T) {
	const flagICC, flagEXIF, flagXMP = 0x20, 0x08, 0x04
	vp8x := riffChunk("VP8X", []byte{flagICC | flagEXIF | flagXMP, 0, 0, 0, 3, 0, 0, 2, 0, 0})
	iccp := riffChunk("ICCP", []byte("profile"))
	frame := riffChunk("VP8 ", []byte("not really a frame"))
	phone := webp(vp8x, iccp, frame, riffChunk("EXIF", exifWith(6)), riffChunk("XMP ", []byte(secret)))
	phone = append(phone, secret...) // after the RIFF container

	out := strip(t, phone, webpFormat)
	if bytes.Contains(out, []byte(secret)) || bytes.Contains(out, []byte("EXIF")) || bytes.Contains(out, []byte("XMP ")) {
		t.Fatal("metadata left in the WebP")
	}
	clean := append([]byte{}, vp8x...)
	clean[8] = flagICC
	if !bytes.Equal(out, webp(clean, iccp, frame)) {
		t.Fatalf("stripped WebP = %q", out)
	}
	if f, err := media.DetectImage(out); err != nil || f != webpFormat {
		t.Fatalf("stripped WebP is no longer a WebP: %v", err)
	}
}

func TestBrokenFilesAreRefused(t *testing.T) {
	plain := encodeJPEG(t, noisy())
	var b bytes.Buffer
	if err := png.Encode(&b, noisy()); err != nil {
		t.Fatal(err)
	}
	pngFile := b.Bytes()
	cases := map[string]struct {
		data []byte
		f    media.Format
	}{
		"jpeg cut in the scan":     {plain[:len(plain)/2], jpegFormat},
		"jpeg without its end":     {plain[:len(plain)-2], jpegFormat},
		"jpeg segment overrunning": {[]byte{0xFF, 0xD8, 0xFF, 0xE1, 0xFF, 0xFF, 0}, jpegFormat},
		"jpeg restart outside":     {[]byte{0xFF, 0xD8, 0xFF, 0xD0, 0xFF, 0xD9}, jpegFormat},
		"png without IEND":         {pngFile[:len(pngFile)-12], pngFormat},
		"png chunk overrunning":    {append([]byte("\x89PNG\r\n\x1a\n"), 0x7F, 0xFF, 0xFF, 0xFF, 'I', 'H', 'D', 'R', 0, 0, 0, 0), pngFormat},
		"webp without picture":     {webp(riffChunk("EXIF", []byte(secret))), webpFormat},
		"webp size beyond file":    {[]byte("RIFF\x24\x00\x00\x00WEBPVP8 \x18\x00\x00\x00"), webpFormat},
		"webp chunk overrunning":   {webp([]byte("VP8 \xFF\x00\x00\x00abc")), webpFormat},
		"webp short VP8X":          {webp(riffChunk("VP8X", []byte{0}), riffChunk("VP8 ", []byte("x"))), webpFormat},
	}
	for name, c := range cases {
		if _, err := media.StripMetadata(c.data, c.f); !errors.Is(err, media.ErrUnsupportedImage) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func FuzzStripMetadata(f *testing.F) {
	f.Add([]byte{0xFF, 0xD8, 0xFF, 0xD9}, 0)
	f.Add([]byte("\x89PNG\r\n\x1a\n"), 1)
	f.Add(webp(riffChunk("VP8 ", []byte("x"))), 2)
	formats := []media.Format{jpegFormat, pngFormat, webpFormat}
	f.Fuzz(func(t *testing.T, data []byte, which int) {
		format := formats[(which%3+3)%3]
		out, err := media.StripMetadata(data, format)
		if err != nil {
			return
		}
		// Whatever was accepted strips to itself.
		if again, err := media.StripMetadata(out, format); err != nil || !bytes.Equal(again, out) {
			t.Fatalf("not stable: %v", err)
		}
	})
}
