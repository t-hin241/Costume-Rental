// Command media-scrub removes camera metadata (EXIF with GPS position, XMP,
// IPTC, comments) from every image already in MEDIA_DIR and its private
// folder of complaint photos (decision D55). Uploads have done it since; run
// it once after deploying, with the server running or not. Files already
// clean are left alone, so running it again changes nothing.
//
//	MEDIA_DIR=/data/media go run ./cmd/media-scrub
package main

import (
	"context"
	"errors"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"syscall"

	"webee_rentor/internal/media/mediaapp"
	"webee_rentor/internal/media/mediafs"
)

func main() {
	dir := os.Getenv("MEDIA_DIR")
	if dir == "" {
		slog.Error("MEDIA_DIR is not set")
		os.Exit(2)
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	failed := false
	for _, d := range []string{dir, filepath.Join(dir, "private")} {
		if err := scrub(ctx, d); err != nil {
			slog.Error("media scrub failed", "dir", d, "error", err)
			failed = true
		}
	}
	if failed {
		os.Exit(1)
	}
}

func scrub(ctx context.Context, dir string) error {
	store, err := mediafs.New(dir)
	if err != nil {
		return err
	}
	res, err := mediaapp.ScrubStore(ctx, store)
	err = errors.Join(err, store.Close())
	slog.Info("media scrubbed", "dir", dir, "checked", res.Checked, "changed", res.Changed, "unreadable", len(res.Failed))
	for _, name := range res.Failed {
		slog.Warn("not an image of its format; left unchanged", "dir", dir, "file", name)
	}
	return err
}
