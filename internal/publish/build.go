package publish

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/access"
	"github.com/coe-dsai-tilp/api/internal/bundle"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/db"
	"github.com/coe-dsai-tilp/api/internal/uploads"
	"github.com/coe-dsai-tilp/api/internal/web"
	"github.com/coe-dsai-tilp/api/internal/worker"
)

// Source is where the uploaded ZIPs are. uploads.S3 is one.
type Source interface {
	Read(ctx context.Context, key string, size int64, w io.Writer) error
}

// Scanner looks for malware. scan.Clamd is one.
type Scanner interface {
	bundle.Scanner
	// Ready says whether it works, and is quick.
	Ready(ctx context.Context) error
}

// Builder does the Job revision.build.
type Builder struct {
	Pool    *pgxpool.Pool
	Log     *slog.Logger
	Uploads Source
	Store   Store
	Scanner Scanner
	Limits  bundle.Limits
	// Dir is where the ZIP is unpacked. It needs room for the ZIP and all its files.
	Dir string
}

const (
	// waitForScanner is how long a build waits for a scanner that does not answer, so that
	// a short stop of it fails nobody's upload _(assumed)_.
	waitForScanner = 15 * time.Minute
	// cleanUp is for removing what a try left behind, also while the worker shuts down.
	cleanUp = 30 * time.Second
)

// input is what build_input() returns.
type input struct {
	run       catalogue.Run
	short     string
	revisions []revision
	prefix    string // the folder for the files of this try
	key, sha  *string
	size      *int64
}

func readInput(ctx context.Context, q db.Q, job worker.Job) (input, error) {
	var in input
	var raw []byte
	err := q.QueryRow(ctx, `SELECT run_id::text, run_short, run_status, access_mode, access_audience, revisions,
		s3_prefix, upload_key, upload_sha256, upload_bytes FROM build_input($1, $2)`, job.ID, job.Attempt).
		Scan(&in.run.ID, &in.short, &in.run.Status, &in.run.AccessMode, &in.run.AccessAudience, &raw,
			&in.prefix, &in.key, &in.sha, &in.size)
	if err != nil {
		return in, err
	}
	if err := json.Unmarshal(raw, &in.revisions); err != nil {
		return in, fmt.Errorf("the revisions of the run: %w", err)
	}
	return in, nil
}

// Handle is a worker.Handler.
func (b Builder) Handle(ctx context.Context, job worker.Job) (save worker.Save, err error) {
	in, err := readInput(ctx, b.Pool, job)
	if err != nil {
		return nil, err
	}
	if in.key == nil || in.sha == nil || in.size == nil {
		// A build of a commit has none, as the forge is not there yet.
		return nil, web.Problem(web.UploadUnusable, "There is no uploaded file to build from. Upload the course as a ZIP.")
	}
	// Someone queued a Job again by hand that is done. Its files are in use.
	for _, r := range in.revisions {
		if strings.HasPrefix(r.S3Prefix, "runs/"+in.run.ID+"/"+job.ID+"-") {
			return nil, web.Problem(web.UploadUnusable, "This upload is published already.")
		}
	}
	// A worker that was killed left the files of its try. Nobody uses them.
	for try := 1; try < job.Attempt; try++ {
		if folder, ok := strings.CutSuffix(in.prefix, fmt.Sprintf("-%d/", job.Attempt)); ok {
			b.remove(ctx, fmt.Sprintf("%s-%d/", folder, try))
		}
	}
	if err := b.waitReady(ctx); err != nil {
		return nil, err
	}

	dir, err := os.MkdirTemp(b.Dir, "build-")
	if err != nil {
		return nil, err
	}
	defer func() {
		if err := os.RemoveAll(dir); err != nil {
			b.Log.Error("cannot remove the files of a build", "dir", dir, "err", err)
		}
	}()
	zip, err := os.Create(filepath.Join(dir, "course.zip"))
	if err != nil {
		return nil, err
	}
	defer zip.Close()
	if err := b.fetch(ctx, in, zip); err != nil {
		return nil, err
	}

	course, err := bundle.Open(ctx, zip, *in.size, b.Limits)
	if err != nil {
		return nil, err
	}
	// Only to tell the author now, and not after the scan. The ids are given at the end.
	if _, err := course.Number(in.short, lessonsOf(in.revisions)); err != nil {
		return nil, err
	}
	files := filepath.Join(dir, "files")
	if err := os.Mkdir(files, 0o700); err != nil {
		return nil, err
	}
	if err := course.Unpack(ctx, files); err != nil {
		return nil, err
	}
	if err := course.Scan(ctx, files, b.Scanner); err != nil {
		return nil, err
	}

	// A try has a folder of its own, so nobody else uses what is removed here. Once the
	// transaction has ended nothing is removed: even if it ended with an error, the
	// revision may be there, with these files.
	defer func() {
		if err != nil {
			b.remove(ctx, in.prefix)
		}
	}()
	if err := b.send(ctx, files, in.prefix, course.Files); err != nil {
		return nil, err
	}
	// Before the revision is there, so that no link leads to a file that is missing.
	// The access may have changed meanwhile. It can change again after this, so
	// publish_revision() also queues run.rebuild_public.
	now, err := readInput(ctx, b.Pool, job)
	if err != nil {
		return nil, err // in still has the folder to remove
	}
	if err := b.publicCopy(ctx, now, course); err != nil {
		return nil, err
	}
	return func(ctx context.Context, tx pgx.Tx) (any, []any, error) {
		result, warnings, err := b.publish(ctx, tx, job, course)
		if err != nil {
			// The transaction will not be committed.
			b.remove(ctx, in.prefix)
		}
		return result, warnings, err
	}, nil
}

// waitReady waits for the scanner. The Job stays in work meanwhile.
func (b Builder) waitReady(ctx context.Context) error {
	until := time.Now().Add(waitForScanner)
	for {
		err := b.Scanner.Ready(ctx)
		if err == nil || ctx.Err() != nil || time.Now().After(until) {
			return err
		}
		b.Log.Warn("the scanner does not answer, so the build waits", "err", err)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(30 * time.Second):
		}
	}
}

// fetch writes the uploaded ZIP to w, and checks that it is what the author announced.
func (b Builder) fetch(ctx context.Context, in input, w io.Writer) error {
	sum := sha256.New()
	err := b.Uploads.Read(ctx, *in.key, *in.size, io.MultiWriter(w, sum))
	if errors.Is(err, uploads.ErrNotFound) {
		return web.Problem(web.UploadUnusable, "The uploaded file is no longer there.")
	}
	if err != nil {
		return err
	}
	if hex.EncodeToString(sum.Sum(nil)) != *in.sha {
		return web.InvalidField("/sha256", "The uploaded file does not have the SHA-256 that was announced, so it was damaged on the way.")
	}
	return nil
}

// send stores the unpacked files below prefix.
func (b Builder) send(ctx context.Context, dir, prefix string, files []bundle.File) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	all := map[string]bundle.File{}
	for _, f := range files {
		all[prefix+f.Path] = f
	}
	return sideBySide(ctx, all, func(ctx context.Context, key string, f bundle.File) error {
		return b.Store.Put(ctx, key, f.Size, f.SHA256, metaOf(f.Path, false), func() (io.ReadCloser, error) { return root.Open(f.Path) })
	})
}

// publicCopy copies what anyone may read to public/.
func (b Builder) publicCopy(ctx context.Context, in input, course *bundle.Bundle) error {
	rv := access.Revision{}
	for _, it := range course.Manifest.Items {
		rv.Items = append(rv.Items, access.Item{Path: it.Path, Flags: it.Flags})
	}
	want := map[string]string{}
	for _, f := range course.Files {
		if isPublic(&in.run, rv.FindByPath(f.Path)) {
			want["public/"+in.prefix+f.Path] = in.prefix + f.Path
		}
	}
	return copyAll(ctx, b.Store, want)
}

// folderOfTry is runs/<run>/<job>-<attempt>/.
var folderOfTry = regexp.MustCompile(`^runs/[0-9a-f-]{36}/[0-9a-f-]{36}-[1-9][0-9]*/$`)

// remove takes away the files of a try that did not work. It touches nothing else, whatever
// prefix it gets: an empty one would be the whole bucket.
func (b Builder) remove(ctx context.Context, prefix string) {
	if !folderOfTry.MatchString(prefix) {
		b.Log.Error("not the folder of a build, so nothing is removed", "prefix", prefix)
		return
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanUp)
	defer cancel()
	// The public ones first.
	for _, p := range []string{"public/" + prefix, prefix} {
		files, err := b.Store.List(ctx, p)
		if err == nil {
			keys := make([]string, len(files))
			for i, f := range files {
				keys[i] = f.Key
			}
			err = b.Store.Delete(ctx, keys)
		}
		if err != nil {
			b.Log.Error("cannot remove the files of a failed build", "prefix", p, "err", err)
		}
	}
}

// publish gives the lessons their ids and adds the revision. Someone may have added one
// since, such as new dates. Then the ids and dates are worked out again from there. The
// files stay as they are, since they do not depend on these.
func (b Builder) publish(ctx context.Context, tx pgx.Tx, job worker.Job, course *bundle.Bundle) (any, []any, error) {
	for range 5 {
		in, err := readInput(ctx, tx, job)
		if err != nil {
			return nil, nil, err
		}
		lessons, err := course.Number(in.short, lessonsOf(in.revisions))
		if err != nil {
			return nil, nil, err
		}
		schedule, warnings := datesOf(in.revisions, lessons)
		ids := make([]string, len(lessons))
		for i, l := range lessons {
			ids[i] = l.ItemID
		}
		build, err := json.Marshal(map[string]any{
			"item_ids": ids, "schedule": schedule,
			"manifest": map[string]any{"version": course.Manifest.Version, "items": lessons},
		})
		if err != nil {
			return nil, nil, err
		}

		var number int
		err = pgx.BeginFunc(ctx, tx, func(inner pgx.Tx) error { // a savepoint
			return inner.QueryRow(ctx, `SELECT publish_revision($1, $2, $3, $4)`, job.ID, job.Attempt, len(in.revisions), build).Scan(&number)
		})
		if err == nil {
			items, gone := changes(in.revisions, lessons)
			return map[string]any{"rev_no": number, "items": items}, append(warnings, gone...), nil
		}
		var pe *pgconn.PgError
		if !errors.As(err, &pe) {
			return nil, nil, err
		}
		switch pe.Message {
		case "revision-moved":
			continue
		case "newer-published":
			return nil, nil, web.Problem(web.UploadUnusable, "A version that was sent later is published already.")
		case "item ids in use":
			p := db.MapError(err)
			if e, ok := p.(*web.Error); ok {
				ids, _ := e.Extra["item_ids"].([]string)
				e.Detail = inUse(in.revisions, ids)
			}
			return nil, nil, p
		}
		if pe.Detail != "" {
			err = fmt.Errorf("%w (%s)", err, pe.Detail)
		}
		return nil, nil, err
	}
	return nil, nil, errors.New("the revisions of the run kept changing")
}
