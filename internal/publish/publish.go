// Package publish does the Jobs that make a course readable: revision.build turns an
// uploaded ZIP into a revision of a Run (commons docs/api.md flow 2, steps 4 to 7), and
// run.rebuild_public and run.purge keep the public copy of its files right (flows 3 and 5).
//
// Switch on all three or none: a build writes public files, and only the other two
// take them away again.
package publish

import (
	"context"
	"path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coe-dsai-tilp/api/internal/uploads"
)

// Store is the bucket of the course files. uploads.S3 is one.
type Store interface {
	Put(ctx context.Context, key string, size int64, sha256 string, meta uploads.Meta, open uploads.Opener) error
	Copy(ctx context.Context, from, to string, meta uploads.Meta) error
	List(ctx context.Context, prefix string) ([]uploads.Object, error)
	Delete(ctx context.Context, keys []string) error
}

const (
	// publicFor is how long a cache may keep a public file _(assumed)_. commons wants them
	// kept long, and the CDN purged at a takedown. Nothing can purge it yet, so this is
	// how long a file can stay after a takedown.
	publicFor = 5 * time.Minute
	// atOnce is how many files are sent or copied at a time.
	atOnce = 8
)

func seconds(d time.Duration) string { return strconv.Itoa(int(d.Seconds())) }

// sideBySide calls f for every entry, some at a time, and stops at the first error.
func sideBySide[K comparable, V any](ctx context.Context, all map[K]V, f func(context.Context, K, V) error) error {
	ctx, stop := context.WithCancelCause(ctx)
	defer stop(nil)
	type entry struct {
		k K
		v V
	}
	next := make(chan entry)
	var workers sync.WaitGroup
	for range min(atOnce, len(all)) {
		workers.Go(func() {
			for e := range next {
				if err := f(ctx, e.k, e.v); err != nil {
					stop(err)
					return
				}
			}
		})
	}
	for k, v := range all {
		select {
		case next <- entry{k, v}:
			continue
		case <-ctx.Done():
		}
		break
	}
	close(next)
	workers.Wait()
	return context.Cause(ctx)
}

// types are the kinds of files that package bundle lets in. They are written here as the
// mime package asks the computer, and each one answers something else.
var types = map[string]string{
	".html": "text/html; charset=utf-8", ".htm": "text/html; charset=utf-8", ".css": "text/css; charset=utf-8",
	".js": "text/javascript; charset=utf-8", ".mjs": "text/javascript; charset=utf-8",
	".json": "application/json", ".ipynb": "application/json", ".xml": "application/xml",
	".txt": "text/plain; charset=utf-8", ".md": "text/markdown; charset=utf-8", ".csv": "text/csv; charset=utf-8",
	".yaml": "text/plain; charset=utf-8", ".yml": "text/plain; charset=utf-8", ".py": "text/plain; charset=utf-8",
	".r": "text/plain; charset=utf-8", ".c": "text/plain; charset=utf-8", ".h": "text/plain; charset=utf-8",
	".cpp": "text/plain; charset=utf-8", ".java": "text/plain; charset=utf-8", ".sql": "text/plain; charset=utf-8", ".tex": "text/plain; charset=utf-8",
	".vtt": "text/vtt; charset=utf-8", ".srt": "text/plain; charset=utf-8", ".pdf": "application/pdf",
	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif", ".svg": "image/svg+xml",
	".webp": "image/webp", ".avif": "image/avif", ".ico": "image/x-icon",
	".mp4": "video/mp4", ".webm": "video/webm", ".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".ogg": "audio/ogg", ".wav": "audio/wav",
	".woff": "font/woff", ".woff2": "font/woff2", ".ttf": "font/ttf", ".otf": "font/otf",
}

// contentType is what a browser is told. It downloads a file of a kind that is not known.
func contentType(name string) string {
	if t, ok := types[strings.ToLower(path.Ext(name))]; ok {
		return t
	}
	return "application/octet-stream"
}
