package forumworker

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/coe-dsai-tilp/api/internal/forum"
)

var quiet = slog.New(slog.NewTextHandler(io.Discard, nil))

type done struct {
	id, err string
	giveUp  bool
}

type fakeDB struct {
	msgs     []Message
	done     []done
	fanned   map[string][]string
	cleanups int
}

func (f *fakeDB) Take(_ context.Context, limit int) ([]Message, error) {
	n := min(limit, len(f.msgs))
	out := f.msgs[:n]
	f.msgs = f.msgs[n:]
	return out, nil
}

func (f *fakeDB) Done(ctx context.Context, id, errText string, giveUp bool) (bool, error) {
	f.done = append(f.done, done{id, errText, giveUp})
	return true, ctx.Err()
}

func (f *fakeDB) FanOut(_ context.Context, m Message, users []string) (bool, error) {
	if f.fanned == nil {
		f.fanned = map[string][]string{}
	}
	f.fanned[m.ID] = users
	return true, nil
}

func (f *fakeDB) Cleanup(context.Context) (int, error) { f.cleanups++; return 1, nil }

type fakeCore struct {
	sent    [][3]string // key, user, ref
	err     error
	during  func()
	holders []string
	asked   []any
}

func (f *fakeCore) SendNotice(_ context.Context, key, user, ref string) (forum.Notice, error) {
	if f.during != nil {
		f.during()
	}
	if f.err != nil {
		return forum.Notice{}, f.err
	}
	f.sent = append(f.sent, [3]string{key, user, ref})
	return forum.Notice{}, nil
}

func (f *fakeCore) PermissionHolders(_ context.Context, permission string, runID, courseID, orgID *string) ([]string, error) {
	f.asked = []any{permission, runID, courseID, orgID}
	return f.holders, f.err
}

type fakeStore struct{ deleted []string }

func (f *fakeStore) DeleteObject(_ context.Context, key string) error {
	f.deleted = append(f.deleted, key)
	return nil
}

func ptr(s string) *string { return &s }

func notice(id string, attempts int) Message {
	return Message{ID: id, Kind: "thread.reply", UserID: ptr("u1"), Ref: ptr("DIS-1"), Payload: json.RawMessage(`{}`), Attempts: attempts}
}

func TestProcess(t *testing.T) {
	toHolders := Message{ID: "m", Kind: "thread.created", Ref: ptr("GRV-1"), Attempts: 1,
		Payload: json.RawMessage(`{"permission": "grievance.handle", "run_id": null, "excluded_id": "u2"}`)}
	purge := Message{ID: "m", Kind: "attachment.purge", Payload: json.RawMessage(`{"storage_key": "k"}`), Attempts: 1}
	noRef := notice("m", 1)
	noRef.Ref = nil
	for name, c := range map[string]struct {
		msg       Message
		coreErr   error
		holders   []string
		noStore   bool
		sent      int
		deleted   int
		fanned    []string
		wantErr   bool
		wantFinal bool // given up at once
	}{
		"a notice":            {msg: notice("m", 1), sent: 1},
		"Core is away":        {msg: notice("m", 1), coreErr: forum.ErrCoreUnavailable, wantErr: true},
		"not found":           {msg: notice("m", 1), coreErr: &forum.CoreError{Status: 404, Kind: "not-found"}, wantErr: true},
		"the User is erased":  {msg: notice("m", 1), coreErr: forum.ErrCoreUserErased, wantErr: true, wantFinal: true},
		"the tenth try":       {msg: notice("m", 10), sent: 1},
		"it crashes us":       {msg: notice("m", 11), wantErr: true, wantFinal: true},
		"no ref":              {msg: noRef, wantErr: true, wantFinal: true},
		"for nobody":          {msg: Message{ID: "m", Kind: "thread.reply", Ref: ptr("DIS-1"), Payload: json.RawMessage(`{}`)}, wantErr: true, wantFinal: true},
		"a file":              {msg: purge, deleted: 1},
		"a file, no store":    {msg: purge, noStore: true, wantErr: true},
		"a file without name": {msg: Message{ID: "m", Kind: "attachment.purge", Payload: json.RawMessage(`{}`)}, wantErr: true, wantFinal: true},
		"holders":             {msg: toHolders, holders: []string{"u1", "U2", "U1", "u3"}, fanned: []string{"u1", "u3"}},
		"no holder":           {msg: toHolders, wantErr: true},
		"no other holder":     {msg: toHolders, holders: []string{"u2"}, wantErr: true},
		"holders, Core away":  {msg: toHolders, holders: []string{"u1"}, coreErr: forum.ErrCoreUnavailable, wantErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			db, core, store := &fakeDB{msgs: []Message{c.msg}}, &fakeCore{err: c.coreErr, holders: c.holders}, &fakeStore{}
			w := &Worker{DB: db, Core: core, Holders: core, Cfg: DefaultConfig(), Log: quiet}
			if !c.noStore {
				w.Storage = store
			}
			if n, err := w.ProcessOnce(t.Context()); n != 1 || err != nil {
				t.Fatalf("handled %d, %v", n, err)
			}
			if len(core.sent) != c.sent || len(store.deleted) != c.deleted || !slices.Equal(db.fanned["m"], c.fanned) {
				t.Fatalf("sent %v, deleted %v, fanned out %v", core.sent, store.deleted, db.fanned)
			}
			if c.sent == 1 && core.sent[0] != [3]string{"m", "u1", "DIS-1"} {
				t.Fatalf("sent %v", core.sent)
			}
			if c.fanned != nil {
				if run, _ := core.asked[1].(*string); core.asked[0] != "grievance.handle" || run != nil {
					t.Fatalf("asked %v", core.asked)
				}
				if len(db.done) != 0 {
					t.Fatalf("ended twice: %v", db.done)
				}
				return
			}
			if len(db.done) != 1 || (db.done[0].err != "") != c.wantErr || db.done[0].giveUp != c.wantFinal {
				t.Fatalf("done = %+v", db.done)
			}
		})
	}
}

// Told to stop during a call, the worker records what was sent, does not count what
// was cut off as a failure, and leaves the rest for later.
func TestStopHalfway(t *testing.T) {
	for name, c := range map[string]struct {
		err  error
		want int
	}{"sent": {nil, 1}, "cut off": {context.Canceled, 0}} {
		t.Run(name, func(t *testing.T) {
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			db := &fakeDB{msgs: []Message{notice("a", 1), notice("b", 1)}}
			w := &Worker{DB: db, Core: &fakeCore{err: c.err, during: stop}, Cfg: DefaultConfig(), Log: quiet}
			if n, err := w.ProcessOnce(ctx); n != 1 || err != nil {
				t.Fatalf("handled %d, %v", n, err)
			}
			if len(db.done) != c.want {
				t.Fatalf("done = %+v, want %d", db.done, c.want)
			}
		})
	}
}

// Run cleans up at once, and takes the next batch without waiting while there is more.
func TestRun(t *testing.T) {
	ctx, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	db := &fakeDB{msgs: []Message{notice("a", 1), notice("b", 1), notice("c", 1)}}
	core := &fakeCore{}
	n := 0
	core.during = func() {
		if n++; n == 3 {
			stop()
		}
	}
	w := &Worker{DB: db, Core: core, Cfg: Config{BatchSize: 1, PollInterval: time.Hour, CleanupInterval: time.Hour}, Log: quiet}
	if err := w.Run(ctx); err != nil {
		t.Fatal(err)
	}
	if errors.Is(ctx.Err(), context.DeadlineExceeded) || len(core.sent) != 3 || db.cleanups != 1 {
		t.Fatalf("sent %d, cleaned up %d times", len(core.sent), db.cleanups)
	}
}
