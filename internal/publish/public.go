package publish

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/coe-dsai-tilp/api/internal/access"
	"github.com/coe-dsai-tilp/api/internal/catalogue"
	"github.com/coe-dsai-tilp/api/internal/jobs"
	"github.com/coe-dsai-tilp/api/internal/uploads"
	"github.com/coe-dsai-tilp/api/internal/worker"
)

// PublicCopy does the Jobs run.rebuild_public and run.purge: it makes the files below
// public/ match what anyone may read of the Run (api.md flow 3, Public copy, and flow 5).
//
// Both kinds do the same, and look at the Run as it is now. So it does not matter in which
// order a takedown and a restore are worked on, nor how often.
type PublicCopy struct {
	Pool  *pgxpool.Pool
	Store Store
}

// rounds is how often the Run may change while its files are put right.
const rounds = 10

// state is what public_copy_input() returns.
type state struct {
	run      catalogue.Run
	revision *access.Revision
	raw      []byte   // the revision
	building []string // folders of builds that are in work
}

func (p PublicCopy) state(ctx context.Context, job worker.Job) (state, error) {
	var s state
	err := p.Pool.QueryRow(ctx, `SELECT run_id::text, run_status, access_mode, access_audience, revision, building
		FROM public_copy_input($1, $2)`, job.ID, job.Attempt).
		Scan(&s.run.ID, &s.run.Status, &s.run.AccessMode, &s.run.AccessAudience, &s.raw, &s.building)
	if err == nil && s.raw != nil {
		s.revision, err = access.ParseRevision(s.raw)
	}
	return s, err
}

// same says whether the files that s asks for are those that t asks for. A build that
// ends asks for a Job of its own, so building does not matter.
func (s state) same(t state) bool {
	return reflect.DeepEqual(s.run, t.run) && string(s.raw) == string(t.raw)
}

// Handle is a worker.Handler.
func (p PublicCopy) Handle(ctx context.Context, job worker.Job) (worker.Save, error) {
	if job.RunID == nil {
		return nil, errors.New("the job has no run")
	}
	// The files are listed before the Run is read. A build that began in between is then
	// either in work, and its folder stays, or its files are not in the list.
	var done *state
	for range rounds {
		have, err := p.Store.List(ctx, "public/runs/"+*job.RunID+"/")
		if err != nil {
			return nil, err
		}
		now, err := p.state(ctx, job)
		if err != nil {
			return nil, err
		}
		// Someone may have narrowed the access, or taken the Run down, after it was read,
		// and the Job for that may be done already. So the Run has to be the same still
		// when all is in place.
		if done != nil && done.same(now) {
			return p.save(job, now), nil
		}
		if err := p.match(ctx, now, have); err != nil {
			return nil, err
		}
		done = &now
	}
	return nil, errors.New("the run kept changing while its public files were put right")
}

// folderOfRun is the public folder of a Run, or is in it.
var folderOfRun = regexp.MustCompile(`^public/runs/[0-9a-f-]{36}/`)

// match removes what the public may not read, and copies what is missing.
func (p PublicCopy) match(ctx context.Context, s state, have []uploads.Object) error {
	root := "public/runs/" + s.run.ID + "/"
	want := map[string]string{} // by public key, where it comes from
	size := map[string]int64{}
	missing, foreign := false, false // the revision has no files, or a folder that is not its own
	if s.revision != nil {
		from := catalogue.RevisionPrefix(s.run.ID, s.revision.RevNo, s.revision.S3Prefix)
		to := catalogue.PublicPrefix(s.run.ID, s.revision.RevNo, s.revision.S3Prefix)
		if !strings.HasPrefix(to, root) { // one that was put in by hand
			if foreign = strings.Count(to, "/") < 4 || folderOfRun.MatchString(to); !foreign {
				more, err := p.Store.List(ctx, to)
				if err != nil {
					return err
				}
				have = append(have, more...)
			}
		}
		if !foreign && anyPublic(&s.run, s.revision) {
			files, err := p.Store.List(ctx, from)
			if err != nil {
				return err
			}
			missing = len(files) == 0
			for _, f := range files {
				if name := f.Key[len(from):]; isPublic(&s.run, s.revision.FindByPath(name)) {
					want[to+name], size[to+name] = f.Key, f.Size
				}
			}
		}
	}
	var gone []string
	for _, f := range have {
		if _, ok := want[f.Key]; ok && size[f.Key] == f.Size {
			delete(want, f.Key) // it is there
		} else if missing && s.publicName(f.Key) {
			continue // the last copy that is left
		} else if !ok && !(catalogue.IsPublicStatus(s.run.Status) && inOne(f.Key, s.building)) {
			gone = append(gone, f.Key)
		}
	}
	// This comes first, as a takedown is more urgent than anything.
	if err := p.Store.Delete(ctx, gone); err != nil {
		return err
	}
	// Not before the files of this Run are gone that nobody may read.
	if foreign && anyPublic(&s.run, s.revision) {
		return fmt.Errorf("revision %d has the folder %q, which may hold files of other runs", s.revision.RevNo, s.revision.S3Prefix)
	}
	if missing {
		return fmt.Errorf("revision %d has no files in the store, so its public copy cannot be made", s.revision.RevNo)
	}
	return copyAll(ctx, p.Store, want)
}

// publicName says whether the key is of a file that the public may read now.
func (s state) publicName(key string) bool {
	name, ok := strings.CutPrefix(key, catalogue.PublicPrefix(s.run.ID, s.revision.RevNo, s.revision.S3Prefix))
	return ok && isPublic(&s.run, s.revision.FindByPath(name))
}

// inOne says whether the public file is a copy of one in these folders.
func inOne(key string, folders []string) bool {
	for _, f := range folders {
		if strings.HasPrefix(key, "public/"+f) {
			return true
		}
	}
	return false
}

func (p PublicCopy) save(job worker.Job, s state) worker.Save {
	return func(context.Context, pgx.Tx) (any, []any, error) {
		if job.Kind == jobs.RunPurge {
			// commons also wants the CDN purged. None is connected yet.
			return map[string]any{"purged": true}, []any{warning{"", "Files that someone opened may stay in a cache for " + publicFor.String() + "."}}, nil
		}
		if s.revision == nil {
			return map[string]any{"rev_no": nil}, nil, nil
		}
		return map[string]any{"rev_no": s.revision.RevNo}, nil, nil
	}
}

// isPublic says whether anyone may read the item without signing in. The decision is the
// one of package access, which also makes the links.
func isPublic(run *catalogue.Run, it *access.Item) bool {
	return it != nil && catalogue.IsPublicStatus(run.Status) &&
		access.Decide(access.Caller{Anonymous: true}, run, it, time.Now()).Via == access.Public
}

func anyPublic(run *catalogue.Run, rv *access.Revision) bool {
	for i := range rv.Items {
		if isPublic(run, &rv.Items[i]) {
			return true
		}
	}
	return false
}

// metaOf is for the private files and for their public copies.
func metaOf(name string, public bool) uploads.Meta {
	m := uploads.Meta{ContentType: contentType(name)}
	if public {
		m.CacheControl = "public, max-age=" + seconds(publicFor)
	}
	return m
}

// copyAll copies the files of want, by public key.
func copyAll(ctx context.Context, store Store, want map[string]string) error {
	return sideBySide(ctx, want, func(ctx context.Context, to, from string) error {
		return store.Copy(ctx, from, to, metaOf(to, true))
	})
}

// warning is one entry of the warnings of a Job. commons does not give its form, so it is
// that of the errors of a problem _(assumed)_.
type warning struct {
	Pointer string `json:"pointer"`
	Message string `json:"message"`
}
