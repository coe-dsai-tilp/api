package bundle

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/rand/v2"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coe-dsai-tilp/api/internal/scan"
	"github.com/coe-dsai-tilp/api/internal/web"
)

type entry struct {
	name, body string
	change     func(*zip.FileHeader)
}

const oneItem = `{"items": [{"path": "a.html", "title": "A", "kind": "page"}]}`

func pack(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name, Method: zip.Deflate}
		if e.change != nil {
			e.change(h)
		}
		f, err := w.CreateHeader(h)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := f.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func good(more ...entry) []entry {
	return append([]entry{{name: "manifest.json", body: oneItem}, {name: "a.html", body: "<p>A</p>"}}, more...)
}

func open(raw []byte, l Limits) (*Bundle, error) {
	return Open(context.Background(), bytes.NewReader(raw), int64(len(raw)), l)
}

// refused checks that err is for the author, and says what.
func refused(t *testing.T, err error, what string) {
	t.Helper()
	var p *web.Error
	if !errors.As(err, &p) {
		t.Fatalf("got %v, want a problem with %q", err, what)
	}
	said, _ := json.Marshal(p.Body())
	var plain any
	json.Unmarshal(said, &plain)
	if !strings.Contains(fmt.Sprint(plain), what) {
		t.Fatalf("got %v, want %q in it", plain, what)
	}
}

func TestRefused(t *testing.T) {
	long := strings.Repeat("क", 90) + ".html" // 275 bytes
	for name, c := range map[string]struct {
		entries []entry
		what    string
	}{
		"parent":        {good(entry{name: "../b.html"}), "empty parts, . or .."},
		"inner parent":  {good(entry{name: "x/../../b.html"}), "empty parts, . or .."},
		"root":          {good(entry{name: "/etc/b.html"}), "root of a disk"},
		"drive":         {good(entry{name: "C:/b.html"}), "root of a disk"},
		"backslash":     {good(entry{name: `x\b.html`}), `\ in it`},
		"control":       {good(entry{name: "b\n.html"}), "control character"},
		"no utf-8":      {good(entry{name: "b\xff.html"}), "not UTF-8"},
		"long part":     {good(entry{name: long}), "too long"},
		"symlink":       {good(entry{name: "b.html", body: "/etc/passwd", change: func(h *zip.FileHeader) { h.SetMode(fs.ModeSymlink | 0o777) }}), "links and special"},
		"encrypted":     {good(entry{name: "b.html", change: func(h *zip.FileHeader) { h.Flags |= 1 }}), "encrypted"},
		"kind":          {good(entry{name: "b.exe"}), "of this kind"},
		"long name":     {good(entry{name: strings.Repeat("a/", 10) + strings.Repeat(strings.Repeat("b", 240)+"/", 2) + "b.html"}), "too long"},
		"longer in NFC": {good(entry{name: strings.Repeat("\u0958", 60) + ".html"}), "too long"},
		"deep":          {good(entry{name: strings.Repeat("a/", 21) + "b.html"}), "too many folders"},
		"no kind":       {good(entry{name: "Makefile"}), "of this kind"},
		"twice":         {good(entry{name: "a.html"}), "twice"},
		"twice, NFD":    {good(entry{name: "e\u0301.html"}, entry{name: "\u00e9.html"}), "twice"},
		"file, folder":  {good(entry{name: "a.html/b.html"}), "a file and a folder"},
		"schedule":      {good(entry{name: "schedule.yaml"}), "not read yet"},
		"no manifest":   {[]entry{{name: "a.html"}}, "no manifest.json"},
		"empty":         {nil, "no manifest.json"},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := open(pack(t, c.entries...), DefaultLimits)
			refused(t, err, c.what)
		})
	}
	_, err := open([]byte("hello"), DefaultLimits)
	refused(t, err, "not a ZIP")
	_, err = open(stated(pack(t, good(entry{name: "b/"})...), 5), DefaultLimits)
	refused(t, err, "not a folder")
	raw := pack(t, good()...)
	lzma := bytes.Clone(raw)
	lzma[bytes.LastIndex(lzma, []byte("PK\x01\x02"))+10] = 14
	_, err = open(lzma, DefaultLimits)
	refused(t, err, "compression")
	_, err = open(raw[:len(raw)-30], DefaultLimits)
	refused(t, err, "not a ZIP")
	// All faults at once, and never more than maxFaults.
	_, err = open(pack(t, good(entry{name: "../b.html"}, entry{name: "c.exe"})...), DefaultLimits)
	refused(t, err, "../b.html")
	refused(t, err, "c.exe")
	many := good()
	for i := range 200 {
		many = append(many, entry{name: fmt.Sprintf("%d.exe", i)})
	}
	_, err = open(pack(t, many...), DefaultLimits)
	var p *web.Error
	if !errors.As(err, &p) {
		t.Fatalf("got %v", err)
	}
	if n := len(p.Extra["errors"].([]web.FieldError)); n != maxFaults {
		t.Fatalf("%d faults", n)
	}
}

func TestLimits(t *testing.T) {
	l := DefaultLimits
	l.Files = 2
	_, err := open(pack(t, good(entry{name: "b.html"})...), l)
	refused(t, err, "more than 2 files")
	l = DefaultLimits
	l.File = 1 << 20
	_, err = open(pack(t, good(entry{name: "b.txt", body: strings.Repeat("a", 1<<20+1)})...), l)
	refused(t, err, "larger than 1 MB")
	l = DefaultLimits
	l.Total = 1 << 20
	_, err = open(pack(t, good(entry{name: "b.txt", body: strings.Repeat("a", 1<<20)})...), l)
	refused(t, err, "together")
	_, err = open(stated(pack(t, good(entry{name: "b.pdf"})...), 101<<20), DefaultLimits)
	refused(t, err, "100 times larger")
	l = DefaultLimits
	l.Text = 1 << 20
	_, err = open(stated(pack(t, good(entry{name: "b.HTML"})...), 1<<20+1), l)
	refused(t, err, "limit for pages")
	_, err = open(stated(pack(t, good(entry{name: "b.txt"})...), 1<<20+1), l)
	refused(t, err, "limit for pages")
	if _, err = open(stated(pack(t, good(entry{name: "b.pdf"})...), 1<<20+1), l); err != nil {
		t.Fatal(err)
	}
	folders := good()
	for i := range maxFolders/19 + 1 {
		folders = append(folders, entry{name: fmt.Sprintf("%d/%sb.txt", i, strings.Repeat("a/", 19))})
	}
	_, err = open(pack(t, folders...), DefaultLimits)
	refused(t, err, "folders")
	// A list of files that would fill the memory.
	many := make([]entry, 90_000)
	for i := range many {
		many[i].name = fmt.Sprintf("%0200d.txt", i)
		many[i].change = func(h *zip.FileHeader) { h.Method = zip.Store }
	}
	_, err = open(pack(t, many...), DefaultLimits)
	refused(t, err, "lists too many files")
}

// stated changes the size that the ZIP states for its last file.
func stated(raw []byte, by int) []byte {
	raw = bytes.Clone(raw)
	at := bytes.LastIndex(raw, []byte("PK\x01\x02")) + 24
	binary.LittleEndian.PutUint32(raw[at:], uint32(int(binary.LittleEndian.Uint32(raw[at:]))+by))
	return raw
}

func TestUnpack(t *testing.T) {
	try := func(raw []byte) (string, *Bundle, error) {
		b, err := open(raw, DefaultLimits)
		if err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		return dir, b, b.Unpack(context.Background(), dir)
	}
	text := strings.Repeat("some text ", 1000)
	raw := pack(t, good(entry{name: "w1/"}, entry{name: "w1/x/b.txt", body: text}, entry{name: "__MACOSX/._a.html"}, entry{name: "w1/.DS_Store"})...)
	dir, b, err := try(raw)
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "w1/x/b.txt")); string(got) != text {
		t.Fatal("another text came out")
	}
	if len(b.Files) != 3 || b.Files[2].SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(text))) {
		t.Fatalf("got %+v", b.Files)
	}
	last := pack(t, good(entry{name: "b.txt", body: text})...)
	for _, by := range []int{-5000, 5000} {
		_, _, err = try(stated(last, by))
		var p *web.Error
		if !errors.As(err, &p) {
			t.Fatalf("a false size, %d: %v", by, err)
		}
	}
	stored := pack(t, good(entry{name: "b.txt", body: text, change: func(h *zip.FileHeader) { h.Method = zip.Store }})...)
	i := bytes.Index(stored, []byte(text))
	stored[i] = 'X'
	_, _, err = try(stored)
	refused(t, err, "damaged")
	_, _, err = try(pack(t, good(entry{name: "b.png", body: "\x7fELF and more"})...))
	refused(t, err, "a program")
	_, _, err = try(pack(t, good(entry{name: "b.png", body: "PK\x03\x04 and more"})...))
	refused(t, err, "an archive")
	if _, _, err = try(pack(t, good(entry{name: "b.csv", body: "MZN,country"})...)); err != nil {
		t.Fatal(err)
	}
	_, _, err = try(pack(t, good(entry{name: "b.png", body: "MZ\x00\x00"})...))
	refused(t, err, "a program")

	b, _ = open(last, DefaultLimits)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := b.Unpack(ctx, t.TempDir()); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped: %v", err)
	}
}

func TestOneFolderAround(t *testing.T) {
	b, err := open(pack(t, entry{name: "course/"}, entry{name: "course/manifest.json", body: oneItem}, entry{name: "course/a.html"}, entry{name: "__MACOSX/course/._a.html"}), DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if b.Files[1].Path != "a.html" {
		t.Fatalf("got %+v", b.Files)
	}
}

func TestManifest(t *testing.T) {
	item := func(more string) string {
		return `{"items": [{"path": "a.html", "title": "A", "kind": "page"` + more + `}]}`
	}
	for body, what := range map[string]string{
		`{"items": []}`:              "no items",
		`{"items": [}`:               "cannot be read",
		`{"items": 5}`:               "must be a list",
		`{"items": [5]}`:             "wrong kind of value (number",
		item(`, "was": 5`):           "(number, was)",
		`{"items": [], "items": []}`: "twice",
		`{"items": [` + strings.Repeat("{},", 256) + `{}]}`:                                        "too many items",
		`{"items": [{"path": "a.html", "title": "A", "kind": "` + strings.Repeat("क", 41) + `"}]}`: "1 to 40 characters",
		oneItem + strings.Repeat(" ", 1<<20):                                                       "larger than 1 MB",
		oneItem + `{}`:                                                                             "after its end",
		`{"modules": [], "items": []}`:                                                             "modules",
		item(`, "titel": "x"`):                                                                     "titel",
		item(`, "starts_at": "2027-01-11"`):                                                        "Write it like",
		item(`, "starts_at": "2027-01-11T09:00:00+05:30", "ends_at": "2027-01-11T09:00:00+05:30"`):                                       "after starts_at",
		`{"items": [{"path": "b.html", "title": "A", "kind": "page"}]}`:                                                                  "not in the ZIP",
		`{"items": [{"path": "w1", "title": "A", "kind": "page"}]}`:                                                                      "is a folder",
		`{"items": [{"path": "manifest.json", "title": "A", "kind": "page"}]}`:                                                           "no lesson",
		`{"items": [{"title": " ", "kind": ""}]}`:                                                                                        "path is required",
		`{"items": [{"path": "a.html", "title": "A\u0000", "kind": "page"}]}`:                                                            "on one line",
		`{"items": [{"path": "a.html", "title": "A", "kind": "p"}, {"path": "a.html", "title": "A", "kind": "p"}]}`:                      "same path",
		`{"items": [{"path": "a.html", "title": "A", "kind": "p", "was": "x"}, {"path": "w1/", "title": "A", "kind": "p", "was": "x"}]}`: "was that one too",
		"\xff":                     "not UTF-8",
		item(`, "was": "x\u0000"`): "control character",
		item(`, "ends_at": "9999-12-31T23:59:59-10:00"`): "is in the year",
		item(`, "ends_at": "tomorrow"`):                  "Write it like",
	} {
		_, err := open(pack(t, entry{name: "manifest.json", body: body}, entry{name: "a.html"}, entry{name: "w1/b.txt"}), DefaultLimits)
		t.Run(what, func(t *testing.T) { refused(t, err, what) })
	}
	b, err := open(pack(t, entry{name: "manifest.json", body: "\uFEFF" + item(`, "flags": {"teaser": true}, "starts_at": "2027-01-11T09:00:00+05:30", "ends_at": "2027-01-12T09:00:00+05:30"`)}, entry{name: "a.html"}), DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	out, err := b.Number("a3f-0b2", nil, nil)
	if err != nil || !out[0].Flags.Teaser || out[0].StartsAt.Day() != 11 || out[0].EndsAt.Day() != 12 || out[0].ItemID != "a3f-0b2-00" {
		t.Fatalf("got %+v, %v", out, err)
	}
	// A Mac writes the name in two characters, the author's editor in one.
	if _, err := open(pack(t, entry{name: "manifest.json", body: `{"items": [{"path": "é.html", "title": "A", "kind": "page"}]}`}, entry{name: "e\u0301.html"}), DefaultLimits); err != nil {
		t.Fatal(err)
	}
}

// Steps that a wrong guess would get wrong.
func TestNumberRenames(t *testing.T) {
	for _, c := range []struct{ uploads, want string }{
		{"a d|a<d d<a|a d|a<d d<a", "a=00 d=01"}, // how to undo a swap
		{"b|a b c<b|b<a c<b", ""},                // is c the one before, or the b of the last upload?
		{"a b|c<a a b|c<a a<b", ""},
		{"a b c|b<a c<b a<c", "b=00 c=01 a=02"},
		{"e\u0301|x<\u00e9", "x=00"}, // the was of a manifest in another form
	} {
		var before []Lesson
		var err error
		for _, up := range strings.Split(c.uploads, "|") {
			b := &Bundle{}
			var m []map[string]string
			for _, l := range strings.Fields(up) {
				p, was, _ := strings.Cut(l, "<")
				m = append(m, map[string]string{"path": p + ".html", "title": p, "kind": "page"})
				if was != "" {
					m[len(m)-1]["was"] = was + ".html"
				}
			}
			body, _ := json.Marshal(map[string]any{"items": m})
			files := []entry{{name: "manifest.json", body: string(body)}}
			for _, l := range m {
				files = append(files, entry{name: l["path"]})
			}
			if b, err = open(pack(t, files...), DefaultLimits); err != nil {
				t.Fatal(err)
			}
			// used stays empty: the ids of before count without it.
			if before, err = b.Number("a3f-0b2", before, nil); err != nil {
				break
			}
		}
		if c.want == "" {
			refused(t, err, "this rename already")
			continue
		}
		var got []string
		for _, l := range before {
			got = append(got, strings.TrimSuffix(l.Path, ".html")+"="+strings.TrimPrefix(l.ItemID, "a3f-0b2-"))
		}
		if err != nil || strings.Join(got, " ") != c.want {
			t.Fatalf("%s: got %s, %v, want %s", c.uploads, got, err, c.want)
		}
	}
}

func TestNumber(t *testing.T) {
	var before []Lesson
	var used []string
	// next uploads lessons, written as path or path<was, and returns path=number.
	next := func(lessons ...string) (string, error) {
		b := &Bundle{}
		for _, l := range lessons {
			p, was, _ := strings.Cut(l, "<")
			b.Manifest.Items = append(b.Manifest.Items, Item{Path: p, Was: was, Title: p, Kind: "page"})
		}
		out, err := b.Number("a3f-0b2", before, used)
		if err != nil {
			return "", err
		}
		// As it comes back from the database.
		raw, _ := json.Marshal(out)
		before = nil
		if err := json.Unmarshal(raw, &before); err != nil {
			t.Fatal(err)
		}
		var got []string
		seen := map[string]bool{}
		for _, l := range before {
			if seen[l.ItemID] {
				t.Fatalf("%s was given twice", l.ItemID)
			}
			seen[l.ItemID] = true
			used = append(used, l.ItemID)
			got = append(got, l.Path+"="+strings.TrimPrefix(l.ItemID, "a3f-0b2-"))
		}
		return strings.Join(got, " "), nil
	}
	for _, c := range []struct{ upload, want string }{
		{"a b<gone", "a=00 b=01"},     // the first revision: nothing to keep
		{"b a c", "b=01 a=00 c=02"},   // another order
		{"a d<b c", "a=00 d=01 c=02"}, // renamed
		{"a d<b c", "a=00 d=01 c=02"}, // the same again
		{"a<d d<a c", "a=01 d=00 c=02"},
		{"a<d d<a c", "a=01 d=00 c=02"}, // a swap is not undone
		{"a d", "a=01 d=00"},
		{"a d c", "a=01 d=00 c=03"},   // a number is never used again
		{"e<a a d", "e=01 a=04 d=00"}, // a new lesson at the old path
		{"e<a a d", "e=01 a=04 d=00"},
		{"f<e e a", "f=01 e=05 a=04"}, // a new lesson again
		{"g<f f<a a", "g=01 f=04 a=06"},
		{"g f<a", ""}, // is f the same as before, or a renamed again?
		{"g f", "g=01 f=04"},
	} {
		got, err := next(strings.Fields(c.upload)...)
		if c.want == "" {
			refused(t, err, "this rename already")
			continue
		}
		if err != nil || got != c.want {
			t.Fatalf("%s: got %s, %v, want %s", c.upload, got, err, c.want)
		}
	}
	_, err := next("x<nowhere")
	refused(t, err, "no lesson at")
	if _, err = next("g", "f<g", "a"); err != nil {
		t.Fatal(err)
	}
	_, err = next("h<f", "f<g", "g", "a")
	refused(t, err, "this rename already")
	for i := range 256 {
		used = append(used, fmt.Sprintf("a3f-0b2-%02x", i))
	}
	if _, err := next("a"); err != nil {
		t.Fatal(err)
	}
	_, err = next("a", "new")
	refused(t, err, "all 256 item numbers")
}

type scanner func(body string) (string, error)

func (s scanner) File(_ context.Context, r io.Reader) (string, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return "", err
	}
	return s(string(b))
}

func TestScan(t *testing.T) {
	ctx, dir := context.Background(), t.TempDir()
	b, err := open(pack(t, good(entry{name: "w1/bad.pdf", body: "bad"}, entry{name: "w1/large.pdf", body: "large"}, entry{name: "w1/locked.pdf", body: "locked"}, entry{name: "w1/deep.pdf", body: "deep"})...), DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Unpack(ctx, dir); err != nil {
		t.Fatal(err)
	}
	seen := 0
	if err := b.Scan(ctx, dir, scanner(func(string) (string, error) { seen++; return "", nil })); err != nil || seen != len(b.Files) {
		t.Fatalf("clean: %v, %d files", err, seen)
	}
	err = b.Scan(ctx, dir, scanner(func(body string) (string, error) {
		switch body {
		case "bad":
			return "Some.Virus", nil
		case "large":
			return "", scan.ErrTooLarge
		case "locked":
			return "", scan.ErrEncrypted
		case "deep":
			return "", fmt.Errorf("%w (x)", scan.ErrIncomplete)
		}
		return "", nil
	}))
	refused(t, err, "w1/bad.pdf\": malware was found (Some.Virus)")
	refused(t, err, "w1/deep.pdf\": it could not be checked")
	refused(t, err, "w1/large.pdf\": it could not be checked")
	refused(t, err, "w1/locked.pdf\": it has a password")
	// Each file at a limit can take long, so it does not go on for ever.
	many := good()
	for i := range 20 {
		many = append(many, entry{name: fmt.Sprintf("%d.pdf", i)})
	}
	b2, err := open(pack(t, many...), DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	dir2 := t.TempDir()
	if err := b2.Unpack(ctx, dir2); err != nil {
		t.Fatal(err)
	}
	seen = 0
	refused(t, b2.Scan(ctx, dir2, scanner(func(string) (string, error) { seen++; return "", scan.ErrIncomplete })), "could not be checked")
	if seen != maxScanFaults {
		t.Fatalf("%d files were scanned", seen)
	}
	// The scanner is down: that is no fault of the author, and never "clean".
	down := errors.New("down")
	err = b.Scan(ctx, dir, scanner(func(string) (string, error) { return "", down }))
	var p *web.Error
	if !errors.Is(err, down) || errors.As(err, &p) {
		t.Fatalf("down: %v", err)
	}
}

// slow is a ZIP on a disk or in a store that fails.
type slow struct {
	io.ReaderAt
	err   error
	after int // so many reads go well
}

func (s *slow) ReadAt(p []byte, off int64) (int, error) {
	if s.after--; s.err != nil && s.after < 0 {
		return 0, s.err
	}
	return s.ReaderAt.ReadAt(p, off)
}

// Our faults are tried again, the author's are not, so they must not be mixed up.
func TestWhoseFault(t *testing.T) {
	ctx := context.Background()
	raw := pack(t, good(entry{name: "b.txt", body: strings.Repeat("some text ", 9000)})...)
	for _, ours := range []error{errors.New("disk"), io.ErrUnexpectedEOF, io.EOF} {
		var p *web.Error
		if _, err := Open(ctx, &slow{err: ours}, int64(len(raw)), DefaultLimits); !errors.Is(err, ours) || errors.As(err, &p) {
			t.Fatalf("Open, %v: %v", ours, err)
		}
		// At every read, so also in the manifest.
		for n := range 100 {
			_, err := Open(ctx, &slow{ReaderAt: bytes.NewReader(raw), err: ours, after: n}, int64(len(raw)), DefaultLimits)
			if err == nil {
				break
			}
			if !errors.Is(err, ours) || errors.As(err, &p) {
				t.Fatalf("Open, read %d, %v: %v", n, ours, err)
			}
		}
		src := &slow{ReaderAt: bytes.NewReader(raw)}
		b, err := Open(ctx, src, int64(len(raw)), DefaultLimits)
		if err != nil {
			t.Fatal(err)
		}
		src.err = ours
		if err := b.Unpack(ctx, t.TempDir()); !errors.Is(err, ours) || errors.As(err, &p) {
			t.Fatalf("Unpack, %v: %v", ours, err)
		}
		src.err = nil
		if err := b.Unpack(ctx, t.TempDir()); err != nil {
			t.Fatalf("Unpack again: %v", err)
		}
	}
	// Whatever is damaged is the author's.
	r := rand.New(rand.NewPCG(1, 2))
	for range 20_000 {
		bad := bytes.Clone(raw)
		tail := max(0, len(bad)-300)
		for range 1 + r.IntN(4) {
			bad[tail+r.IntN(len(bad)-tail)] = byte(r.Uint32())
		}
		b, err := open(bad, DefaultLimits)
		if err == nil {
			err = b.Unpack(ctx, t.TempDir())
		}
		var p *web.Error
		if err != nil && !errors.As(err, &p) {
			t.Fatalf("ours: %v", err)
		}
	}
}

// Empty blocks that unpack to nothing: no read returns, so only the input sees ctx.
func TestStopsInside(t *testing.T) {
	blocks := bytes.Repeat([]byte{0, 0, 0, 0xff, 0xff}, 20<<20)
	blocks = append(blocks, 1, 0, 0, 0xff, 0xff)
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	for _, e := range good() {
		f, _ := w.Create(e.name)
		f.Write([]byte(e.body))
	}
	f, err := w.CreateRaw(&zip.FileHeader{Name: "b.txt", Method: zip.Deflate, CompressedSize64: uint64(len(blocks))})
	if err != nil {
		t.Fatal(err)
	}
	f.Write(blocks)
	w.Close()
	b, err := open(buf.Bytes(), DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if err := b.Unpack(ctx, t.TempDir()); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
	// The same bytes for two files.
	raw := buf.Bytes()
	end := bytes.LastIndex(raw, []byte("PK\x05\x06"))
	last := bytes.LastIndex(raw[:end], []byte("PK\x01\x02"))
	again := bytes.Clone(raw[last:end])
	copy(again[46:], "c.txt")
	twice := append(append(bytes.Clone(raw[:end]), again...), raw[end:]...)
	at := end + len(again)
	binary.LittleEndian.PutUint16(twice[at+8:], 4)
	binary.LittleEndian.PutUint16(twice[at+10:], 4)
	binary.LittleEndian.PutUint32(twice[at+12:], binary.LittleEndian.Uint32(twice[at+12:])+uint32(len(again)))
	_, err = open(twice, DefaultLimits)
	refused(t, err, "overlap")
}

// What computers and people really put into a ZIP.
func TestOrdinary(t *testing.T) {
	b, err := open(pack(t, entry{name: "./"}, entry{name: "./manifest.json", body: oneItem}, entry{name: "./a.html"}, entry{name: "./1: Intro.PDF"},
		entry{name: "./._a.html"}, entry{name: "./.git/config"}, entry{name: "./.gitignore"}, entry{name: "./Icon\r"}, entry{name: "./Thumbs.db"}), DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Files) != 3 || b.Files[1].Path != "a.html" {
		t.Fatalf("got %+v", b.Files)
	}
}
