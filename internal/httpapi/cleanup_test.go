package httpapi_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"image"
	"image/jpeg"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"webee_rentor/internal/media/mediaapp"
	"webee_rentor/internal/media/mediafs"
)

// gps stands for the position a phone writes into a photo.
const gps = "GPS 10.7769N 106.7009E"

// phonePhoto is a JPEG with an EXIF block holding a position and the
// orientation "rotate 90°" (6), as a phone writes it.
func phonePhoto(t *testing.T) string {
	t.Helper()
	var b bytes.Buffer
	if err := jpeg.Encode(&b, image.NewRGBA(image.Rect(0, 0, 8, 8)), nil); err != nil {
		t.Fatal(err)
	}
	le := binary.LittleEndian
	tiff := []byte{'I', 'I', 42, 0, 8, 0, 0, 0, 1, 0}
	tiff = le.AppendUint16(tiff, 0x0112)
	tiff = le.AppendUint16(tiff, 3)
	tiff = le.AppendUint32(tiff, 1)
	tiff = le.AppendUint32(tiff, 6)
	tiff = le.AppendUint32(tiff, 0)
	payload := append(append([]byte("Exif\x00\x00"), tiff...), gps...)
	app1 := binary.BigEndian.AppendUint16([]byte{0xFF, 0xE1}, uint16(len(payload)+2))
	data := b.Bytes()
	return string(data[:2]) + string(app1) + string(payload) + string(data[2:])
}

// Decision D55: what is stored keeps no camera data, but keeps its
// orientation; a broken picture is still refused.
func TestUploadsKeepNoCameraData(t *testing.T) {
	s := newShop(t)
	upload := func(path string, who *http.Cookie, body string) *httptest.ResponseRecorder {
		return s.do(call{method: "POST", path: path, body: body, cookie: who, header: map[string]string{"Content-Type": "image/jpeg"}})
	}
	url := s.upload(s.a, phonePhoto(t))
	w := s.do(call{method: "GET", path: url})
	if w.Code != http.StatusOK || strings.Contains(w.Body.String(), gps) {
		t.Fatalf("served %d, position kept: %t", w.Code, strings.Contains(w.Body.String(), gps))
	}
	if !strings.Contains(w.Body.String(), "Exif\x00\x00MM\x00\x2A\x00\x00\x00\x08\x00\x01\x01\x12\x00\x03\x00\x00\x00\x01\x00\x06") {
		t.Fatal("the orientation must survive")
	}
	if _, err := jpeg.Decode(w.Body); err != nil {
		t.Fatalf("stored file is no longer a JPEG: %v", err)
	}

	w = upload("/api/v1/evidence", s.customer, phonePhoto(t))
	s.expect(w, http.StatusCreated, "")
	photo := decode[struct{ Name string }](t, w).Name
	raw, err := os.ReadFile(filepath.Join(s.mediaDir, "private", photo))
	if err != nil || bytes.Contains(raw, []byte(gps)) {
		t.Fatalf("private photo keeps the position (%v)", err)
	}

	cut := phonePhoto(t)
	cut = cut[:len(cut)-40]
	s.expect(upload(uploadPath, s.a, cut), http.StatusBadRequest, "media.unsupported_image")
}

// Decision D55: a file nothing uses goes once the grace period is over;
// one used by a product (archived too), a bundle, a category or a complaint
// stays, as does a recent one. Running again deletes nothing more.
func TestTheSweepDeletesOnlyOldUnusedFiles(t *testing.T) {
	ctx := context.Background()
	s := newShop(t)
	s.f.Assets(s.c.JacketM, 1)
	name := func(url string) string { return url[strings.LastIndex(url, "/")+1:] }
	img := func() string { return name(s.upload(s.a, pngImage(t))) }
	onItem, onBundle, onCategory, orphan, recent := img(), img(), img(), img(), img()
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := s.f.Pool.Exec(ctx, q, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`UPDATE catalog_items SET status = 'ARCHIVED', images = jsonb_build_array(jsonb_build_object('URL', '/api/v1/media/' || $1::text, 'Alt', '')) WHERE id = $2`,
		onItem, string(s.c.Belt.ID))
	exec(`UPDATE bundles SET images = jsonb_build_array(jsonb_build_object('URL', 'https://shop.example/api/v1/media/' || $1::text, 'Alt', '')) WHERE id = $2`,
		onBundle, string(s.c.Set.ID))
	exec(`INSERT INTO catalog_categories (id, slug, name, image, updated_at) VALUES ($1, $1, 'Danh mục', jsonb_build_object('URL', '/api/v1/media/' || $2::text, 'Alt', ''), now())`,
		s.f.Prefix+"-cat", onCategory)

	booking, asset := s.delivered()
	attached, loose := s.evidence(s.customer), s.evidence(s.customer)
	s.send(s.customer, "POST", "/bookings/"+booking+"/delivery-complaints", complaint("DAMAGED_ON_ARRIVAL", asset, "rách", attached), http.StatusCreated)

	// Eight days on; one file was uploaded since.
	later := time.Now().Add(8 * 24 * time.Hour).Truncate(time.Second)
	fresh := later.Add(-time.Hour)
	if err := os.Chtimes(filepath.Join(s.mediaDir, recent), fresh, fresh); err != nil {
		t.Fatal(err)
	}
	images, err := mediafs.New(s.mediaDir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = images.Close() })
	private, err := mediafs.New(filepath.Join(s.mediaDir, "private"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = private.Close() })
	sweeper := mediaapp.New(s.f.Pool, images, testImageLimit, mediaapp.WithEvidence(private), mediaapp.WithClock(func() time.Time { return later }))

	got, err := sweeper.SweepOrphans(ctx, 100)
	if err != nil || got != (mediaapp.Swept{Images: 1, Evidence: 1}) {
		t.Fatalf("swept %+v, %v", got, err)
	}
	exists := func(dir, file string) bool {
		_, err := os.Stat(filepath.Join(dir, file))
		return err == nil
	}
	for _, kept := range []string{onItem, onBundle, onCategory, recent} {
		if !exists(s.mediaDir, kept) {
			t.Errorf("%s is in use or recent and was deleted", kept)
		}
	}
	if exists(s.mediaDir, orphan) || exists(filepath.Join(s.mediaDir, "private"), loose) {
		t.Error("unused old files must go")
	}
	if !exists(filepath.Join(s.mediaDir, "private"), attached) {
		t.Error("a complaint photo was deleted")
	}
	if n := s.count(`SELECT count(*) FROM evidence_files WHERE name = $1`, loose); n != 0 {
		t.Error("the row of a deleted photo must go with it")
	}
	if w := s.do(call{method: "GET", path: "/api/v1/media/" + onBundle}); w.Code != http.StatusOK {
		t.Fatalf("used image no longer served: %d", w.Code)
	}

	if again, err := sweeper.SweepOrphans(ctx, 100); err != nil || again != (mediaapp.Swept{}) {
		t.Fatalf("second sweep %+v, %v", again, err)
	}
	// Audit records are written by this sweeper alone in this test's window.
	var refs string
	if err := s.f.Pool.QueryRow(ctx, `SELECT refs::text FROM audit_events WHERE action = 'media.orphans_purged' AND occurred_at = $1`, later.UTC()).Scan(&refs); err != nil {
		t.Fatalf("one audit record per pass that deleted something: %v", err)
	}
	if !strings.Contains(refs, `"images": "1"`) || !strings.Contains(refs, `"evidence": "1"`) {
		t.Fatalf("audit refs = %s", refs)
	}
}
