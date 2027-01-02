// Package scan looks for malware with ClamAV (commons docs/api.md flow 2, step 4). It
// talks to clamd directly, with its INSTREAM command, so the worker needs no ClamAV
// program of its own.
//
// It never takes "could not scan" for "clean". Whoever uses it must stop on any error.
package scan

import (
	"archive/zip"
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math/rand/v2"
	"net"
	"net/url"
	"strings"
	"time"
)

// Clamd is a running clamd.
//
// Its clamd.conf needs StreamMaxLength and MaxFileSize of at least Max, MaxScanSize of more,
// as it counts a file and what is packed into it, MaxScanTime for a file that large, and
// AlertExceedsMax and AlertEncrypted yes. Else clamd calls a file clean that it did not
// look into. Check finds that out. What it cannot find out: clamd never says when a page or
// script was too large for MaxHTMLNormalize, MaxHTMLNoTags and MaxScriptNormalize. These
// must be more than the largest text that is let in (bundle.Limits). The same goes for
// PCREMaxFileSize and Max. Nor does it say when its temporary folder was too full to unpack
// something. That needs room for Max and MaxScanSize, for each scan at a time.
type Clamd struct {
	Address string // tcp://127.0.0.1:3310 or unix:///run/clamav/clamd.sock
	Max     int64  // the largest file, in bytes. clamd itself stops at 2 GB
}

// ErrTooLarge means that a file is larger than Max. It was not scanned.
var ErrTooLarge = errors.New("the file is too large to be scanned")

// ErrEncrypted means that the file has a password, so clamd could not look into it.
var ErrEncrypted = errors.New("the file is encrypted")

// ErrIncomplete means that clamd gave up at one of its own limits. The file is not known
// to be clean, nor to be malware. Trying again gives the same.
var ErrIncomplete = errors.New("clamd did not scan all of the file")

const (
	chunk = 256 << 10
	// quiet is how long clamd may take for one step: to take a chunk, or to answer
	// once it has the whole file _(assumed)_. More than MaxScanTime, so that clamd is
	// the one to give up.
	quiet = 25 * time.Minute
)

// File scans what r holds. It returns the name of the malware that was found, or "" if
// the file is clean.
func (c Clamd) File(ctx context.Context, r io.Reader) (found string, err error) {
	conn, err := c.dial(ctx)
	if err != nil {
		return "", err
	}
	defer conn.Close()
	// Closing the connection is what ends a call that waits.
	defer context.AfterFunc(ctx, func() { conn.Close() })()

	sendErr := c.send(conn, r)
	var ours *readError
	if errors.As(sendErr, &ours) || errors.Is(sendErr, ErrTooLarge) {
		return "", sendErr
	}
	// clamd may answer before it has everything, for example when its own limit is
	// lower. Its answer says more than the broken connection does.
	answer, err := receive(conn)
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	if err != nil {
		return "", errors.Join(sendErr, err)
	}
	name, isFound := strings.CutSuffix(strings.TrimPrefix(answer, "stream: "), " FOUND")
	switch {
	case isFound && strings.Contains(name, "Limits.Exceeded.MaxScanTime"):
		// Too slow today is no fault of the file.
		return "", fmt.Errorf("clamd took too long (%s)", name)
	case isFound && strings.Contains(name, "Limits.Exceeded"):
		return "", fmt.Errorf("%w (%s)", ErrIncomplete, name)
	case isFound && strings.Contains(name, "Heuristics.Encrypted"):
		return "", fmt.Errorf("%w (%s)", ErrEncrypted, name)
	case isFound && name == "":
		return "", errors.New("clamd found something without a name")
	case isFound:
		return name, nil
	case strings.HasPrefix(answer, "INSTREAM size limit exceeded"):
		// Trying again gives the same.
		return "", fmt.Errorf("%w: StreamMaxLength of clamd is lower than Max", ErrTooLarge)
	case answer == "stream: OK" && sendErr == nil:
		return "", nil
	}
	return "", errors.Join(fmt.Errorf("clamd: %s", answer), sendErr)
}

// readError is a fault of the file, not of clamd.
type readError struct{ error }

func (e *readError) Unwrap() error { return e.error }

func (c Clamd) send(conn net.Conn, r io.Reader) error {
	if err := write(conn, []byte("zINSTREAM\x00")); err != nil {
		return err
	}
	buf := make([]byte, 4+chunk)
	left := c.Max
	// ReadFull ends with ErrUnexpectedEOF at the end of a file, but a reader that breaks
	// off may say the same.
	src := &source{r: r}
	for {
		n, err := io.ReadFull(src, buf[4:])
		if src.err != nil {
			return &readError{src.err}
		}
		if n > 0 {
			if left -= int64(n); left < 0 {
				return ErrTooLarge
			}
			binary.BigEndian.PutUint32(buf, uint32(n))
			if err := write(conn, buf[:4+n]); err != nil {
				return err
			}
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			return write(conn, make([]byte, 4)) // the end
		}
	}
}

// source remembers why its reader broke off.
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

func write(conn net.Conn, b []byte) error {
	if err := conn.SetWriteDeadline(time.Now().Add(quiet)); err != nil {
		return err
	}
	_, err := conn.Write(b)
	return err
}

func receive(conn net.Conn) (string, error) {
	if err := conn.SetReadDeadline(time.Now().Add(quiet)); err != nil {
		return "", err
	}
	answer, err := bufio.NewReader(io.LimitReader(conn, 4096)).ReadString(0)
	if err != nil {
		return "", fmt.Errorf("clamd gave no answer: %w", err)
	}
	return strings.TrimSpace(strings.TrimSuffix(answer, "\x00")), nil
}

func (c Clamd) dial(ctx context.Context) (net.Conn, error) {
	u, err := url.Parse(c.Address)
	if err != nil {
		return nil, fmt.Errorf("the address of clamd: %w", err)
	}
	d := net.Dialer{Timeout: 10 * time.Second}
	switch u.Scheme {
	case "tcp":
		return d.DialContext(ctx, "tcp", u.Host)
	case "unix":
		return d.DialContext(ctx, "unix", u.Path)
	}
	return nil, errors.New("the address of clamd must begin with tcp:// or unix://")
}

// testFile is the harmless file that every scanner reports, from eicar.org. It is in two
// pieces, so that no scanner reports this source file.
const testFile = `X5O!P%@AP[4\PZX54(P^)7CC)7}$` + `EICAR-STANDARD-ANTIVIRUS-TEST-FILE!$H+H*`

// Check proves that the scanner works. It must find the test file, it must say when it
// gives up or meets a password, and it must get through a clean file of the largest size that it will get
// without giving up. A scanner without signatures, or with a limit that is too low, does
// not pass. It takes as long as one large file.
func (c Clamd) Check(ctx context.Context) error {
	if err := c.Ready(ctx); err != nil {
		return err
	}
	nested, err := deep()
	if err != nil {
		return err
	}
	found, err := c.File(ctx, bytes.NewReader(nested))
	if !errors.Is(err, ErrIncomplete) {
		return errors.Join(fmt.Errorf("clamd does not say when it gives up (it says %q). Set AlertExceedsMax yes", found), err)
	}
	locked, err := encrypted()
	if err != nil {
		return err
	}
	if found, err = c.File(ctx, bytes.NewReader(locked)); !errors.Is(err, ErrEncrypted) {
		return errors.Join(fmt.Errorf("clamd does not say that a file is encrypted (it says %q). Set AlertEncrypted yes", found), err)
	}
	if found, err = c.File(ctx, c.largest()); err != nil {
		return fmt.Errorf("a file of %d bytes. Are MaxFileSize, MaxScanSize, StreamMaxLength and MaxScanTime high enough? %w", c.Max, err)
	}
	if found != "" {
		return fmt.Errorf("clamd finds %q in a clean file", found)
	}
	return nil
}

// Ready proves only that clamd answers and has signatures. It is quick.
func (c Clamd) Ready(ctx context.Context) error {
	found, err := c.File(ctx, strings.NewReader(testFile))
	if err == nil && found == "" {
		err = errors.New("clamd does not find the test file. Does it have its signatures?")
	}
	return err
}

// largest is a file of Max bytes that looks like a video: it begins like an MP4, and then
// has no pattern. clamd needs more for a large file of zeros, which no course has.
func (c Clamd) largest() io.Reader {
	return io.LimitReader(io.MultiReader(strings.NewReader("\x00\x00\x00\x20ftypisom"), rand.NewChaCha8([32]byte{})), c.Max)
}

// encrypted is an archive with a password.
func encrypted() ([]byte, error) {
	var buf bytes.Buffer
	w := zip.NewWriter(&buf)
	f, err := w.CreateHeader(&zip.FileHeader{Name: "a.txt", Method: zip.Store, Flags: 1})
	if err == nil {
		_, err = f.Write(make([]byte, 100))
	}
	if err == nil {
		err = w.Close()
	}
	return buf.Bytes(), err
}

// deep is an archive in an archive, and so on: more of them than clamd opens.
func deep() ([]byte, error) {
	inner := []byte("the end")
	for range 60 {
		var buf bytes.Buffer
		w := zip.NewWriter(&buf)
		f, err := w.CreateHeader(&zip.FileHeader{Name: "inner.zip", Method: zip.Store})
		if err != nil {
			return nil, err
		}
		if _, err := f.Write(inner); err != nil {
			return nil, err
		}
		if err := w.Close(); err != nil {
			return nil, err
		}
		inner = buf.Bytes()
	}
	return inner, nil
}
