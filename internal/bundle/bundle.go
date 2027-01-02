// Package bundle checks and unpacks the ZIP of a course (commons docs/data-model.md,
// Bundle, and docs/api.md flow 2, step 4). The ZIP comes from outside, so nothing in it
// is trusted: not the names, not the sizes it states, not what a file claims to be.
//
// What is wrong with a ZIP comes back as a *web.Error, with one entry in errors for each
// fault, so that an author can mend them all at once. Any other error is ours.
package bundle

import (
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/coe-dsai-tilp/api/internal/web"
)

// Limits say how large a course may be. All defaults are _(assumed)_.
type Limits struct {
	Files int   // how many files
	File  int64 // bytes of one file, unpacked
	Text  int64 // the same, for all kinds but media
	Total int64 // bytes of all files, unpacked
	Ratio int64 // how many times larger than the ZIP all files may be, unpacked
}

// DefaultLimits fit a course with videos. The ZIP itself has at most upload_max_bytes,
// 2 GiB, and videos hardly shrink in it.
var DefaultLimits = Limits{Files: 10_000, File: 2_000 << 20, Text: 20 << 20, Total: 5 << 30, Ratio: 100}

const (
	maxName = 500 // bytes of a path. S3 takes 1024, with the prefix of the revision
	maxPart = 255 // bytes of one part of a path, as on a disk
	// maxDirectory is for the list of files in the ZIP, which is read into memory.
	maxDirectory = 16 << 20
	maxEntries   = maxDirectory / 46 // the least that one entry needs in the list
	maxManifest  = 1 << 20
	maxDepth     = 20 // folders in folders
	maxFolders   = 5_000
	maxFaults    = 50 // so many are named, then it stops
)

// allowed are the kinds of files that a course may hold _(assumed)_. An archive is not
// one of them, as nobody would look into it.
var allowed = map[string]bool{
	".html": true, ".htm": true, ".css": true, ".js": true, ".mjs": true, ".json": true, ".xml": true,
	".txt": true, ".md": true, ".csv": true, ".yaml": true, ".yml": true,
	".pdf": true, ".ipynb": true, ".py": true, ".r": true, ".c": true, ".h": true, ".cpp": true, ".java": true, ".sql": true, ".tex": true,
	".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".svg": true, ".webp": true, ".avif": true, ".ico": true,
	".mp4": true, ".webm": true, ".mp3": true, ".m4a": true, ".ogg": true, ".wav": true, ".vtt": true, ".srt": true,
	".woff": true, ".woff2": true, ".ttf": true, ".otf": true,
}

// media are the kinds that may be large. All others are text, and clamd looks into a page
// or script only up to a size, whatever its name is, and does not say so when it is larger.
var media = map[string]bool{
	".pdf": true, ".png": true, ".jpg": true, ".jpeg": true, ".gif": true, ".webp": true, ".avif": true, ".ico": true,
	".mp4": true, ".webm": true, ".mp3": true, ".m4a": true, ".ogg": true, ".wav": true,
	".woff": true, ".woff2": true, ".ttf": true, ".otf": true,
}

// File is one file of a course.
type File struct {
	Path   string // in NFC, as a Mac writes é in two characters and others in one
	Size   int64
	SHA256 string // set by Unpack
}

// Bundle is a ZIP that passed the checks of Open.
type Bundle struct {
	Manifest Manifest
	Files    []File      // without the manifest
	entries  []*zip.File // of Files, in the same order
	folders  map[string]bool
	limits   Limits
	in       *input
}

// faults collects what is wrong with a ZIP.
type faults []web.FieldError

func (f *faults) add(pointer, format string, a ...any) {
	m := []rune(fmt.Sprintf(format, a...))
	if len(m) > 500 { // an error of the JSON package may quote a lot
		m = append(m[:500], []rune("...")...)
	}
	*f = append(*f, web.FieldError{Pointer: pointer, Message: string(m)})
}

func (f faults) err() error {
	if len(f) == 0 {
		return nil
	}
	return web.Invalid(f[:min(len(f), maxFaults)]...)
}

func refuse(format string, a ...any) error {
	var f faults
	f.add("/bundle", format, a...)
	return f.err()
}

// input is the ZIP file. It keeps our faults apart from the author's: a failure to read
// is ours, and whatever else the zip package complains about is a damaged ZIP. It also
// stops with ctx. Checking that only between two reads of a file is not enough, as a few
// bytes can keep the unpacker busy without a byte coming out.
type input struct {
	ctx  context.Context
	r    io.ReaderAt
	size int64
	left int64 // so many bytes may be read, if limited
	max  bool
	over bool
	err  error // ours
}

func (in *input) ReadAt(p []byte, off int64) (int, error) {
	if err := in.ctx.Err(); err != nil {
		in.err = err
		return 0, err
	}
	if in.max {
		if in.left -= int64(len(p)); in.left < 0 {
			in.over = true
			return 0, errors.New("the list of files is too large")
		}
	}
	if off < 0 || off > in.size {
		return 0, errors.New("outside of the ZIP")
	}
	n, err := in.r.ReadAt(p, off)
	if err != nil && off+int64(n) < in.size && n < len(p) {
		in.err = fmt.Errorf("reading the ZIP: %w", err)
		return n, in.err
	}
	return n, err
}

// stated is the number of files that the ZIP says it has. The zip package makes room for
// that many before it reads the first, so a false number costs a lot of memory.
func (in *input) stated() uint64 {
	const end, locator, end64 = 22, 20, 56
	tail := make([]byte, min(in.size, 65<<10)) // where the zip package looks
	from := in.size - int64(len(tail))
	if n, err := in.ReadAt(tail, from); n < len(tail) && err != nil {
		return 0 // the zip package says what is wrong
	}
	var most uint64
	// More than one place can look like the end, so the largest number counts.
	for i := 0; i+end <= len(tail); i++ {
		if string(tail[i:i+4]) != "PK\x05\x06" {
			continue
		}
		var loc [locator]byte
		var rec [end64]byte
		if at := from + int64(i) - locator; at < 0 {
			continue
		} else if n, _ := in.ReadAt(loc[:], at); n < locator || string(loc[:4]) != "PK\x06\x07" {
			continue
		}
		if n, _ := in.ReadAt(rec[:], int64(binary.LittleEndian.Uint64(loc[8:]))); n == end64 && string(rec[:4]) == "PK\x06\x06" {
			most = max(most, binary.LittleEndian.Uint64(rec[32:]))
		}
	}
	return most
}

// Open checks everything that can be known without unpacking: the names, kinds and
// stated sizes of the files, and the manifest.
func Open(ctx context.Context, r io.ReaderAt, size int64, limits Limits) (*Bundle, error) {
	in := &input{ctx: ctx, r: r, size: size, left: maxDirectory, max: true}
	if n := in.stated(); in.err == nil && n > maxEntries {
		return nil, refuse("The ZIP lists too many files.")
	}
	zr, err := zip.NewReader(in, size)
	in.max = false
	switch {
	case in.err != nil:
		return nil, in.err
	case in.over:
		return nil, refuse("The ZIP lists too many files.")
	case err != nil && !errors.Is(err, zip.ErrInsecurePath): // that one is named below
		return nil, refuse("This is not a ZIP file, or it is damaged.")
	}

	b := &Bundle{limits: limits, in: in}
	var bad faults
	var total, packed uint64
	for _, e := range zr.File {
		if len(bad) >= maxFaults {
			return nil, bad.err()
		}
		// The length is checked in this form, as some Hindi letters get longer.
		name := norm.NFC.String(strings.TrimPrefix(e.Name, "./"))
		if name == "" || junk(name) {
			continue
		}
		if e.CompressedSize64 > uint64(size) {
			return nil, refuse("%q: it is damaged.", short(name))
		}
		packed += e.CompressedSize64
		if fault := checkName(name); fault != "" {
			bad.add("/bundle", "%q: %s", short(name), fault)
			continue
		}
		if strings.HasSuffix(name, "/") {
			if e.UncompressedSize64 > 0 {
				bad.add("/bundle", "%q: it has content, so it is not a folder.", short(name))
			}
			continue
		}
		ext := strings.ToLower(path.Ext(name))
		switch {
		case !e.Mode().IsRegular():
			bad.add("/bundle", "%q: links and special files are not allowed.", short(name))
		case e.Flags&1 != 0:
			bad.add("/bundle", "%q: it is encrypted. Make the ZIP without a password.", short(name))
		case e.Method != zip.Store && e.Method != zip.Deflate:
			bad.add("/bundle", "%q: its compression is not supported. Use an ordinary ZIP.", short(name))
		case !allowed[ext]:
			bad.add("/bundle", "%q: files of this kind are not allowed.", short(name))
		case !media[ext] && e.UncompressedSize64 > uint64(limits.Text):
			bad.add("/bundle", "%q: larger than %d MB, the limit for pages, scripts and other text.", short(name), limits.Text>>20)
		case e.UncompressedSize64 > uint64(limits.File):
			bad.add("/bundle", "%q: larger than %d MB.", short(name), limits.File>>20)
		default:
			total += e.UncompressedSize64
			b.Files = append(b.Files, File{Path: name, Size: int64(e.UncompressedSize64)})
			b.entries = append(b.entries, e)
		}
		if len(b.Files) > limits.Files {
			return nil, refuse("The ZIP holds more than %d files.", limits.Files)
		}
	}
	if packed > uint64(size) {
		// Else a small ZIP could use the same bytes for thousands of files.
		return nil, refuse("The files in the ZIP overlap.")
	}
	if total > uint64(limits.Total) {
		bad.add("/bundle", "Unpacked, the files are larger than %d MB together.", limits.Total>>20)
	}
	// Small text files shrink a lot, so a little is always fine.
	if total > 100<<20 && total/uint64(limits.Ratio) > uint64(size) {
		bad.add("/bundle", "Unpacked, the files are more than %d times larger than the ZIP.", limits.Ratio)
	}
	if err := bad.err(); err != nil {
		return nil, err
	}

	b.stripFolder()
	b.folders = map[string]bool{}
	for _, f := range b.Files {
		for d := path.Dir(f.Path); d != "." && !b.folders[d]; d = path.Dir(d) {
			b.folders[d] = true
		}
		if len(b.folders) > maxFolders {
			return nil, refuse("The ZIP holds more than %d folders.", maxFolders)
		}
	}
	seen := map[string]bool{}
	for _, f := range b.Files {
		// An author would believe that these dates count.
		if n := strings.ToLower(f.Path); n == "schedule.yaml" || n == "schedule.yml" {
			bad.add("/bundle", "%s is not read yet. Write starts_at and ends_at in %s instead.", f.Path, ManifestName)
		}
		if seen[f.Path] {
			bad.add("/bundle", "%q: it is in the ZIP twice.", short(f.Path))
		}
		if b.folders[f.Path] {
			bad.add("/bundle", "%q: it is a file and a folder.", short(f.Path))
		}
		seen[f.Path] = true
	}
	if err := bad.err(); err != nil {
		return nil, err
	}
	if err := b.readManifest(); err != nil {
		return nil, err
	}
	return b, nil
}

// junk is what computers put into a ZIP by themselves. It is left out.
func junk(name string) bool {
	base := path.Base(name)
	for part := range strings.SplitSeq(name, "/") {
		if part == "__MACOSX" || part == ".git" {
			return true
		}
	}
	return strings.HasPrefix(base, "._") || base == ".DS_Store" || base == "Icon\r" || base == ".gitignore" || base == ".gitkeep" || base == ".gitattributes" || strings.EqualFold(base, "Thumbs.db") || strings.EqualFold(base, "desktop.ini")
}

// checkName says what is wrong with the name of a file or folder, or "".
func checkName(name string) string {
	switch {
	case !utf8.ValidString(name):
		return "its name is not UTF-8. Rename it with plain letters, or make the ZIP with another program, such as 7-Zip."
	case len(name) > maxName:
		return "its name is too long."
	case strings.ContainsFunc(name, unicode.IsControl):
		return "its name has a control character in it."
	case strings.ContainsFunc(name, func(r rune) bool { return r >= 0x202a && r <= 0x202e || r >= 0x2066 && r <= 0x2069 }):
		return "its name has a character in it that turns the direction of the text."
	case strings.ContainsAny(name, "\ufffe\uffff"):
		// XML cannot hold them, so the store could not be told to delete the file.
		return "its name has a character in it that is none. Rename it with plain letters."
	case strings.Contains(name, ".."):
		return "its name must not have .. in it." // the content host refuses that anywhere
	case strings.Contains(name, `\`):
		return `its name has a \ in it. Make the ZIP with the file manager or 7-Zip.`
	case strings.HasPrefix(name, "/"), len(name) > 2 && name[1:3] == ":/" && unicode.IsLetter(rune(name[0])):
		return "its name must not begin at the root of a disk."
	}
	if strings.Count(strings.TrimSuffix(name, "/"), "/") > maxDepth {
		return "it is in too many folders."
	}
	for part := range strings.SplitSeq(strings.TrimSuffix(name, "/"), "/") {
		if len(part) > maxPart {
			return "its name is too long."
		}
		if part == "" || part == "." {
			return "its name must not have empty parts or a single . in it."
		}
	}
	return ""
}

// short keeps a message readable.
func short(name string) string {
	if r := []rune(name); len(r) > 120 {
		return string(r[:60]) + "..." + string(r[len(r)-57:])
	}
	return name
}

// stripFolder takes away the one folder that everything is in. Many people pack the
// folder of the course instead of what is in it.
func (b *Bundle) stripFolder() {
	if len(b.Files) == 0 {
		return
	}
	top, _, ok := strings.Cut(b.Files[0].Path, "/")
	if !ok {
		return
	}
	for _, f := range b.Files {
		if !strings.HasPrefix(f.Path, top+"/") {
			return
		}
	}
	for i := range b.Files {
		b.Files[i].Path = b.Files[i].Path[len(top)+1:]
	}
}

// Unpack writes the files below dir, which must be empty, and fills in their SHA-256. It
// does not believe the sizes that the ZIP states: it stops at the first byte too many.
func (b *Bundle) Unpack(ctx context.Context, dir string) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	b.in.ctx, b.in.err = ctx, nil
	var bad faults
	for i := range b.Files {
		fault, err := b.unpackOne(root, i)
		if err != nil {
			return err
		}
		if fault != "" {
			bad.add("/bundle", "%q: %s", short(b.Files[i].Path), fault)
		}
		if len(bad) >= maxFaults {
			break
		}
	}
	return bad.err()
}

const isDamaged = "it is damaged, or does not have the size that the ZIP states."

// unpackOne returns what is wrong with the file, or an error of ours.
func (b *Bundle) unpackOne(root *os.Root, i int) (fault string, err error) {
	f := &b.Files[i]
	if err := b.in.ctx.Err(); err != nil {
		return "", err
	}
	if d := path.Dir(f.Path); d != "." {
		if err := root.MkdirAll(d, 0o700); err != nil {
			return "", err
		}
	}
	out, err := root.OpenFile(f.Path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return "", err
	}
	defer func() {
		if cerr := out.Close(); err == nil {
			err = cerr
		}
	}()
	in, err := b.entries[i].Open()
	if err != nil {
		return isDamaged, b.in.err
	}
	defer in.Close()

	sum := sha256.New()
	first := &head{}
	src := &source{r: io.LimitReader(in, f.Size+1)}
	n, err := io.Copy(io.MultiWriter(out, sum, first), src)
	switch {
	case b.in.err != nil:
		return "", b.in.err
	case src.err != nil:
		return isDamaged, nil
	case err != nil:
		return "", err // from writing
	case n != f.Size:
		return isDamaged, nil
	}
	if what := first.program(!media[strings.ToLower(path.Ext(f.Path))]); what != "" {
		return "it is " + what + ", whatever its name says.", nil
	}
	f.SHA256 = hex.EncodeToString(sum.Sum(nil))
	return "", nil
}

// source keeps the errors of reading apart from those of writing.
type source struct {
	r   io.Reader
	err error
}

func (s *source) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	if err != nil && err != io.EOF {
		s.err = err
	}
	return n, err
}

// head keeps the first bytes of a file.
type head struct{ b []byte }

func (h *head) Write(p []byte) (int, error) {
	if n := 8 - len(h.b); n > 0 {
		h.b = append(h.b, p[:min(n, len(p))]...)
	}
	return len(p), nil
}

// program names a file that no course needs and that hides behind another name.
func (h *head) program(text bool) string {
	for start, what := range map[string]string{
		"\x7fELF": "a program", "MZ": "a program", "\xca\xfe\xba\xbe": "a program",
		"\xcf\xfa\xed\xfe": "a program", "\xce\xfa\xed\xfe": "a program", "\xfe\xed\xfa\xcf": "a program", "\xfe\xed\xfa\xce": "a program",
		"PK\x03\x04": "an archive", "PK\x05\x06": "an archive", "PK\x07\x08": "an archive", "BZh": "an archive",
		"\xfd7zXZ": "an archive", "\x28\xb5\x2f\xfd": "an archive", "MSCF": "an archive",
		"Rar!\x1a\x07": "an archive", "7z\xbc\xaf\x27\x1c": "an archive", "\x1f\x8b\x08": "an archive",
	} {
		// Text may well begin with such letters.
		if strings.HasPrefix(string(h.b), start) && !(text && (start == "MZ" || start == "BZh")) {
			return what
		}
	}
	return ""
}
