package mediaapp_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"slices"
	"testing"

	"webee_rentor/internal/media/mediaapp"
	"webee_rentor/internal/media/mediafs"
)

const gps = "GPS 10.7769N 106.7009E"

// Decision D55: files stored before uploads stripped metadata are cleaned
// once; clean files are not rewritten and a second run changes nothing.
func TestScrubCleansOldFilesOnce(t *testing.T) {
	ctx := context.Background()
	store, err := mediafs.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close() })

	var j, p bytes.Buffer
	if err := jpeg.Encode(&j, image.NewRGBA(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	if err := png.Encode(&p, image.NewRGBA(image.Rect(0, 0, 8, 8))); err != nil {
		t.Fatal(err)
	}
	payload := append([]byte("Exif\x00\x00II*\x00\x08\x00\x00\x00\x00\x00"), gps...)
	app1 := binary.BigEndian.AppendUint16([]byte{0xFF, 0xE1}, uint16(len(payload)+2))
	photo := slices.Concat(j.Bytes()[:2], app1, payload, j.Bytes()[2:])

	const (
		withGPS = "11111111-1111-1111-1111-111111111111.jpg"
		clean   = "22222222-2222-2222-2222-222222222222.png"
		broken  = "33333333-3333-3333-3333-333333333333.jpg"
	)
	files := map[string][]byte{withGPS: photo, clean: p.Bytes(), broken: []byte("\xFF\xD8\xFF not a picture"), "notes.txt": []byte(gps)}
	for name, data := range files {
		if err := store.Put(ctx, name, data); err != nil {
			t.Fatal(err)
		}
	}

	got, err := mediaapp.ScrubStore(ctx, store)
	if err != nil || got.Checked != 3 || got.Changed != 1 || !slices.Equal(got.Failed, []string{broken}) {
		t.Fatalf("scrub = %+v, %v", got, err)
	}
	read := func(name string) []byte {
		t.Helper()
		f, err := store.Open(ctx, name)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		data, err := io.ReadAll(f)
		if err != nil {
			t.Fatal(err)
		}
		return data
	}
	if bytes.Contains(read(withGPS), []byte(gps)) {
		t.Fatal("the position is still in the photo")
	}
	if _, err := jpeg.Decode(bytes.NewReader(read(withGPS))); err != nil {
		t.Fatalf("scrubbed photo no longer decodes: %v", err)
	}
	if !bytes.Equal(read(clean), p.Bytes()) || !bytes.Equal(read("notes.txt"), []byte(gps)) {
		t.Fatal("files that need nothing, or are not ours, must be left alone")
	}
	if again, err := mediaapp.ScrubStore(ctx, store); err != nil || again.Changed != 0 {
		t.Fatalf("second run = %+v, %v", again, err)
	}
}
