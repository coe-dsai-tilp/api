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
	"slices"
	"strconv"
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

const oneItem = `{"version": 1, "items": [{"path": "a.html", "title": "A", "kind": "page"}]}`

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

// good is a course of a.html and more, each of them a lesson.
func good(more ...entry) []entry {
	items := []map[string]string{{"path": "a.html", "title": "A", "kind": "page"}}
	for _, e := range more {
		if e.name != "a.html" && !strings.HasSuffix(e.name, "/") && !junk(e.name) && len(items) < maxItems {
			items = append(items, map[string]string{"path": e.name, "title": "B", "kind": "pdf"})
		}
	}
	body, _ := json.Marshal(map[string]any{"version": 1, "items": items})
	return append([]entry{{name: "manifest.json", body: string(body)}, {name: "a.html", body: "<p>A</p>"}}, more...)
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
		"parent":        {good(entry{name: "../b.html"}), "not have .. in it"},
		"inner parent":  {good(entry{name: "x/../../b.html"}), "not have .. in it"},
		"root":          {good(entry{name: "/etc/b.html"}), "root of a disk"},
		"drive":         {good(entry{name: "C:/b.html"}), "root of a disk"},
		"backslash":     {good(entry{name: `x\b.html`}), `\ in it`},
		"control":       {good(entry{name: "b\n.html"}), "control character"},
		"dots":          {good(entry{name: "notes..v2.pdf"}), "not have .. in it"},
		"no char":       {good(entry{name: "a\uffffb.html"}), "that is none"},
		"no char 2":     {good(entry{name: "\ufffe.html"}), "that is none"},
		"direction":     {good(entry{name: "a\u202egpj.html"}), "direction"},
		"dot":           {good(entry{name: "x/./b.html"}), "a single ."},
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
	if len(b.Files) != 2 || b.Files[1].SHA256 != fmt.Sprintf("%x", sha256.Sum256([]byte(text))) {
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
	if b.Files[0].Path != "a.html" {
		t.Fatalf("got %+v", b.Files)
	}
}

func TestDeepManifest(t *testing.T) {
	_, err := open(pack(t, entry{name: "Manifest.json", body: oneItem}, entry{name: "a.html"}), DefaultLimits)
	refused(t, err, "in small letters")
	// A file two folders below its lesson, and one that is not in the folder of the others.
	if _, err = open(pack(t, entry{name: "w/x/y/b.txt"}, entry{name: "w/index.html"}, entry{name: "manifest.json", body: `{"version": 1, "items": [{"path": "w/", "title": "A", "kind": "page"}]}`}), DefaultLimits); err != nil {
		t.Fatal(err)
	}
	_, err = open(pack(t, entry{name: "x/y/manifest.json", body: oneItem}, entry{name: "x/y/a.html"}), DefaultLimits)
	refused(t, err, "is in the folder \"y\"")
}

func TestManifest(t *testing.T) {
	item := func(more string) string {
		return `{"version": 1, "items": [{"path": "a.html", "title": "A", "kind": "page"` + more + `}]}`
	}
	for body, what := range map[string]string{
		`{"version": 1, "items": []}`:                         "no items",
		`{"version": 1, "items": [}`:                          "cannot be read",
		`{"version": 1, "items": 5}`:                          "must be a list",
		`{"version": 1, "items": [5]}`:                        "wrong kind of value (number",
		item(`, "was": 5`):                                    "(number, was)",
		`{"version": 1, "items": [], "items": []}`:            "twice",
		"{\"version\": 1, \"items\": [], \"item\u017f\": []}": "is not known",
		item(`, "starts_at": 5`):                              "must be text",
		`{"version": 1, "items": [{"path": "w1/", "title": "A", "kind": "page"}, {"path": "w1/b.txt", "title": "A", "kind": "page"}]}`: "is inside of item 0",
		`{"version": 1, "items": [], "Items": []}`:                                                  "small letters",
		item(`, "flags": {"hidden": true, "Hidden": false}`):                                        "small letters",
		item(`, "flags": {"hidden": true, "hidden": false}`):                                        "twice",
		item(`, "was": "b.html"`):                                                                   "was_in is the number",
		`{"version": 1, "was_in": -1, "items": [{"path": "a.html", "title": "A", "kind": "page"}]}`: "was_in is the number",
		`{"version": 1, "items": [{"path": "a.html", "title": "A", "kind": "vidoe"}]}`:              "one of page, pdf",
		`{"version": 1, "items": [{"path": "a.html", "title": "Only A", "kind": "page"}]}`:          "w1/b.txt\": it belongs to no lesson",
		`{"version": 1, "items": [` + strings.Repeat("{},", 256) + `{}]}`:                           "too many items",
		oneItem + strings.Repeat(" ", 1<<20):                                                        "larger than 1 MB",
		oneItem + `{}`:                                                                              "after its end",
		`{"version": 1, "modules": [], "items": []}`:                                                "modules are not supported yet",
		// These once had no end, or took minutes.
		`{"version": 1, "items": [{"path": "/a.html", "title": "A", "kind": "page"}]}`:                               "root of a disk",
		`{"version": 1, "items": [{"path": "//", "title": "A", "kind": "page"}]}`:                                    "root of a disk",
		`{"version": 1, "items": [{"path": "` + strings.Repeat("b/", 400_000) + `", "title": "A", "kind": "page"}]}`: "too long",
		item(`, "titel": "x"`):              "titel",
		item(`, "starts_at": "2027-01-11"`): "Write it like",
		item(`, "starts_at": "2027-01-11T09:00:00+05:30", "ends_at": "2027-01-11T09:00:00+05:30"`):                                                     "after starts_at",
		`{"version": 1, "items": [{"path": "b.html", "title": "A", "kind": "page"}]}`:                                                                  "not in the ZIP",
		`{"version": 1, "items": [{"path": "w1", "title": "A", "kind": "page"}]}`:                                                                      "is a folder",
		`{"version": 1, "items": [{"path": "manifest.json", "title": "A", "kind": "page"}]}`:                                                           "not in the ZIP",
		`{"version": 1, "items": [{"title": " ", "kind": ""}]}`:                                                                                        "path is required",
		`{"version": 1, "items": [{"path": "a.html", "title": "A\u0000", "kind": "page"}]}`:                                                            "on one line",
		`{"version": 1, "items": [{"path": "a.html", "title": "A", "kind": "p"}, {"path": "a.html", "title": "A", "kind": "p"}]}`:                      "same path",
		`{"version": 1, "items": [{"path": "a.html", "title": "A", "kind": "p", "was": "x"}, {"path": "w1/", "title": "A", "kind": "p", "was": "x"}]}`: "was that one too",
		"\xff":                        "not UTF-8",
		`{"items": []}`:               "version must be 1",
		`{"version": 2, "items": []}`: "version must be 1",
		item(`, "was": "x\u0000"`):    "control character",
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
	out, err := b.Number("a3f-0b2", nil)
	if err != nil || !out[0].Flags.Teaser || out[0].StartsAt.Day() != 11 || out[0].EndsAt.Day() != 12 || out[0].ItemID != "a3f-0b2-00" {
		t.Fatalf("got %+v, %v", out, err)
	}
	// A Mac writes the name in two characters, the author's editor in one.
	if _, err := open(pack(t, entry{name: "manifest.json", body: `{"version": 1, "items": [{"path": "é.html", "title": "A", "kind": "page"}]}`}, entry{name: "e\u0301.html"}), DefaultLimits); err != nil {
		t.Fatal(err)
	}
}

// story uploads one manifest after the other to a run. Each is "was_in lesson lesson...",
// with a lesson as path or path<was. It returns path=number of the last revision.
func story(t *testing.T, uploads ...string) (string, error) {
	t.Helper()
	var revisions [][]Lesson
	for _, up := range uploads {
		if up == "dates" { // a change of dates copies the revision
			revisions = append(revisions, revisions[len(revisions)-1])
			continue
		}
		words := strings.Fields(up)
		m := map[string]any{"version": 1}
		if n, _ := strconv.Atoi(words[0]); n > 0 {
			m["was_in"] = n
		}
		var items []map[string]string
		var files []entry
		for _, l := range words[1:] {
			p, was, _ := strings.Cut(l, "<")
			it := map[string]string{"path": p + ".html", "title": p, "kind": "page"}
			if was != "" {
				it["was"] = was + ".html"
			}
			items = append(items, it)
			files = append(files, entry{name: p + ".html"})
		}
		m["items"] = items
		body, _ := json.Marshal(m)
		b, err := open(pack(t, append(files, entry{name: "manifest.json", body: string(body)})...), DefaultLimits)
		if err != nil {
			t.Fatal(err)
		}
		out, err := b.Number("a3f-0b2", revisions)
		if err != nil {
			return "", err
		}
		// As it comes back from the database.
		raw, _ := json.Marshal(out)
		var back []Lesson
		if err := json.Unmarshal(raw, &back); err != nil {
			t.Fatal(err)
		}
		revisions = append(revisions, back)
	}
	var got []string
	seen := map[string]bool{}
	for _, l := range revisions[len(revisions)-1] {
		if seen[l.ItemID] {
			t.Fatalf("%s was given twice", l.ItemID)
		}
		seen[l.ItemID] = true
		got = append(got, strings.TrimSuffix(l.Path, ".html")+"="+strings.TrimPrefix(l.ItemID, "a3f-0b2-"))
	}
	return strings.Join(got, " "), nil
}

func TestNumber(t *testing.T) {
	const none, nothing, already, newer = "no revision yet", "has no lesson at", "has this rename already", "but the current revision is"
	for _, c := range []struct{ uploads, want string }{
		{"0 a b", "a=00 b=01"},
		{"0 a b|0 b a c", "b=01 a=00 c=02"},
		{"0 a b|1 a d<b c", "a=00 d=01 c=02"},
		{"0 a b|1 a<b b<a", "a=01 b=00"},
		{"0 a b|1 a<b b<a|0 a b|3 a<b b<a", "a=00 b=01"}, // undone
		{"0 a b c|0 a b|0 a b c", "a=00 b=01 c=03"},      // a number is never used again
		{"0 a|1 e<a a", "e=00 a=01"},                     // a new lesson at the old path
		{"0 a b c|1 b<a c<b a<c", "b=00 c=01 a=02"},
		{"0 a|1 b<a a|2 b c<a", "b=00 c=01"}, // another lesson with the same old path
		{"0 a|1 b<a a|2 c<b d<a", "c=00 d=01"},
		{"0 1 2 3|1 1 2<1 3<2 4<3|0 1 2 3 4|3 1 2<1 3<2 4<3 5<4", "1=04 2=03 3=00 4=01 5=02"}, // as the message says
		{"0 e\u0301|1 x<\u00e9", "x=00"},                                                      // the same letter in two forms
		{"0 \u00e9|1 x<e\u0301", "x=00"},

		// A ZIP that is sent again renames nothing.
		{"0 a b|1 a d<b c|1 a d<b c", "a=00 d=01 c=02"},
		{"0 a b|1 a<b b<a|1 a<b b<a", "a=01 b=00"},
		{"0 a b|1 a<b b<a|dates|1 a<b b<a", "a=01 b=00"},
		{"0 1 2 3|1 1 2<1 3<2 4<3|0 1 2 3 4|1 1 2<1 3<2 4<3", "1=03 2=00 3=01 4=02"},

		// The first revision has nothing before it, and must not count as a rename that
		// is still to be done.
		{"1 a<b b<a", none},
		{"5 a b<gone", none},
		{"0 a b|1 c<gone b", nothing},

		// An author who writes the new number, and leaves the old renames in.
		{"0 a b|1 a<b b<a|2 a<b b<a", already},
		{"0 a b d|1 a<b b<a d|2 a<b b<a e<d", already},
		{"0 a b|1 a<b b<a|dates|3 a<b b<a", already},
		{"0 a|1 b<a a|2 c<a a", already}, // renamed again, with the was of the first time
		{"0 a b|1 x<a a<b|2 y<a a", already},
		{"0 1 2 3|1 1 2<1 3<2 4<3|2 1 2<1 3<2 4<3 5<4", already}, // a new one in front, twice

		// A ZIP that was made for an older revision.
		{"0 a b|0 a b c|1 d<a b c", newer},
		{"0 a b|9 c<a b", newer},
		{"0 a b|1 c<a b|1 c<b a", newer},
		{"0 a b|1 a<b b<a|1 a<b b<a c", newer},
		{"0 a b|1 a<b b<a|1 a<b b", newer},
		{"0 a b|1 x<a a<b|1 x<a a b", newer},
		{"0 a b c|1 x<a b<c c<b|1 x<a b c", newer},
		{"0 a b|1 a<b b<a|dates|2 a<b b<a", newer},
		{"0 a b|1 c<a b|2 c<b b<c|1 c<a b", newer}, // the ids have moved since
		{"0 a b|1 a<b b<a|0 a b|3 a<b b<a|1 a<b b<a", newer},
	} {
		up := strings.Split(c.uploads, "|")
		got, err := story(t, up...)
		if slices.Contains([]string{none, nothing, already, newer}, c.want) {
			refused(t, err, c.want)
		} else if err != nil || got != c.want {
			t.Fatalf("%s: got %s, %v, want %s", c.uploads, got, err, c.want)
		}
	}

	b := &Bundle{Manifest: Manifest{Items: Items{{Path: "a"}, {Path: "new"}}}}
	var all []Lesson
	for i := range 256 {
		l := Lesson{}
		l.ItemID, l.Path = fmt.Sprintf("a3f-0b2-%02x", i), fmt.Sprint(i)
		all = append(all, l)
	}
	_, err := b.Number("a3f-0b2", [][]Lesson{all, {}})
	refused(t, err, "all 256 item numbers")
	// With one number used up less, only one new lesson fits.
	_, err = b.Number("a3f-0b2", [][]Lesson{all[:255], {}})
	refused(t, err, "all 256 item numbers")
	b.Manifest.Items = b.Manifest.Items[:1]
	if out, err := b.Number("a3f-0b2", [][]Lesson{all[:255], {}}); err != nil || out[0].ItemID != "a3f-0b2-ff" {
		t.Fatalf("got %+v, %v", out, err)
	}
}

func TestStatedCount(t *testing.T) {
	raw := pack(t, good()...)
	end := bytes.LastIndex(raw, []byte("PK\x05\x06"))
	rec := make([]byte, 56)
	copy(rec, "PK\x06\x06")
	binary.LittleEndian.PutUint64(rec[4:], 44)
	binary.LittleEndian.PutUint64(rec[24:], 50_000_000)
	binary.LittleEndian.PutUint64(rec[32:], 50_000_000)
	loc := make([]byte, 20)
	copy(loc, "PK\x06\x07")
	binary.LittleEndian.PutUint64(loc[8:], uint64(end))
	binary.LittleEndian.PutUint32(loc[16:], 1)
	tail := bytes.Clone(raw[end:])
	binary.LittleEndian.PutUint16(tail[10:], 0xffff)
	_, err := open(slices.Concat(raw[:end], rec, loc, tail), DefaultLimits)
	refused(t, err, "lists too many files")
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
	var many []entry
	for i := range 20 {
		many = append(many, entry{name: fmt.Sprintf("%d.pdf", i)})
	}
	b2, err := open(pack(t, good(many...)...), DefaultLimits)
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
	for _, e := range good(entry{name: "b.txt"})[:2] {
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
	b, err := open(pack(t, entry{name: "./"}, entry{name: "./manifest.json", body: `{"version": 1, "items": [{"path": "a.html", "title": "A", "kind": "page"}, {"path": "1: Intro.PDF", "title": "B", "kind": "pdf"}]}`}, entry{name: "./a.html"}, entry{name: "./1: Intro.PDF"},
		entry{name: "./._a.html"}, entry{name: "./.git/config"}, entry{name: "./.gitignore"}, entry{name: "./Icon\r"}, entry{name: "./Thumbs.db"}), DefaultLimits)
	if err != nil {
		t.Fatal(err)
	}
	if len(b.Files) != 2 || b.Files[0].Path != "a.html" {
		t.Fatalf("got %+v", b.Files)
	}
}
