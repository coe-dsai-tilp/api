package bundle

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/coe-dsai-tilp/api/internal/scan"
)

// maxScanFaults is low, as each file at a limit can take many minutes.
const maxScanFaults = 5

// Scanner looks for malware in what r holds. scan.Clamd is one.
type Scanner interface {
	File(ctx context.Context, r io.Reader) (found string, err error)
}

// Scan looks for malware in every file that Unpack wrote to dir. Only nil means that all
// are clean: a file that could not be scanned to its end is refused, and a scanner that
// does not answer is an error of ours, so that the Job is tried again. Many files that are
// slow to scan can take days, so the caller must set a limit for the whole with ctx.
func (b *Bundle) Scan(ctx context.Context, dir string, s Scanner) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()
	var bad faults
	for _, f := range b.Files {
		found, err := scanOne(ctx, root, f.Path, s)
		switch {
		case errors.Is(err, scan.ErrIncomplete), errors.Is(err, scan.ErrTooLarge):
			bad.add("/bundle", "%q: it could not be checked for malware to its end. It is too large, or has too much packed into it.", short(f.Path))
		case errors.Is(err, scan.ErrEncrypted):
			bad.add("/bundle", "%q: it has a password, so it could not be checked for malware. Take the password away.", short(f.Path))
		case err != nil:
			return fmt.Errorf("scanning %q: %w", f.Path, err)
		case found != "":
			bad.add("/bundle", "%q: malware was found (%s).", short(f.Path), found)
		}
		if len(bad) == maxScanFaults {
			break
		}
	}
	return bad.err()
}

func scanOne(ctx context.Context, root *os.Root, name string, s Scanner) (string, error) {
	f, err := root.Open(name)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return s.File(ctx, f)
}
