package scan

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"os"
	"strconv"
	"strings"
	"testing"
	"testing/iotest"
	"time"
)

// fake is a clamd that gives answer once it has the file, or after early bytes of it. It
// returns its address and what it got.
func fake(t *testing.T, early int, answer string) (string, chan []byte) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	got := make(chan []byte, 10)
	go func() {
		for {
			conn, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				r := bufio.NewReader(conn)
				if cmd, _ := r.ReadString(0); cmd != "zINSTREAM\x00" {
					return
				}
				var file bytes.Buffer
				for early < 0 || file.Len() < early {
					var n uint32
					if binary.Read(r, binary.BigEndian, &n) != nil {
						return
					}
					if n == 0 {
						break
					}
					if _, err := io.CopyN(&file, r, int64(n)); err != nil {
						return
					}
				}
				got <- file.Bytes()
				io.WriteString(conn, answer)
			}()
		}
	}()
	return "tcp://" + l.Addr().String(), got
}

func TestFile(t *testing.T) {
	ctx := context.Background()
	body := strings.Repeat("0123456789", 100_000)
	addr, got := fake(t, -1, "stream: OK\x00")
	c := Clamd{Address: addr, Max: 1_000_000}
	if found, err := c.File(ctx, strings.NewReader(body)); found != "" || err != nil {
		t.Fatalf("clean: %q, %v", found, err)
	}
	if string(<-got) != body {
		t.Fatal("clamd got something else")
	}
	if found, err := c.File(ctx, strings.NewReader("")); found != "" || err != nil {
		t.Fatalf("empty: %q, %v", found, err)
	}
	c.Max--
	if _, err := c.File(ctx, strings.NewReader(body)); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("too large: %v", err)
	}
	// Also in the middle, with the error that a cut download gives.
	for _, broken := range []error{errors.New("broken"), io.ErrUnexpectedEOF} {
		half := io.MultiReader(strings.NewReader("half"), iotest.ErrReader(broken))
		if found, err := c.File(ctx, half); !errors.Is(err, broken) {
			t.Fatalf("a file that cannot be read: %q, %v", found, err)
		}
	}

	addr, _ = fake(t, -1, "stream: Win.Test.EICAR_HDB-1 FOUND\x00")
	if found, err := (Clamd{addr, 100}).File(ctx, strings.NewReader("x")); found != "Win.Test.EICAR_HDB-1" || err != nil {
		t.Fatalf("malware: %q, %v", found, err)
	}
	addr, _ = fake(t, -1, "stream: Heuristics.Limits.Exceeded.MaxScanTime FOUND\x00")
	if found, err := (Clamd{addr, 100}).File(ctx, strings.NewReader("x")); found != "" || err == nil || errors.Is(err, ErrIncomplete) {
		t.Fatalf("too slow: %q, %v", found, err)
	}
	addr, _ = fake(t, -1, "INSTREAM size limit exceeded. ERROR\x00")
	if found, err := (Clamd{addr, 100}).File(ctx, strings.NewReader("x")); found != "" || !errors.Is(err, ErrTooLarge) {
		t.Fatalf("a lower limit in clamd: %q, %v", found, err)
	}
	addr, _ = fake(t, -1, "stream: Heuristics.Encrypted.PDF FOUND\x00")
	if found, err := (Clamd{addr, 100}).File(ctx, strings.NewReader("x")); found != "" || !errors.Is(err, ErrEncrypted) {
		t.Fatalf("a password: %q, %v", found, err)
	}
	addr, _ = fake(t, -1, "stream: Heuristics.Limits.Exceeded.MaxScanSize FOUND\x00")
	if found, err := (Clamd{addr, 100}).File(ctx, strings.NewReader("x")); found != "" || !errors.Is(err, ErrIncomplete) {
		t.Fatalf("a limit of clamd: %q, %v", found, err)
	}
}

// Whatever happens to clamd, it is never "clean".
func TestNeverClean(t *testing.T) {
	big := strings.Repeat("0", 50<<20)
	for name, c := range map[string]struct {
		early  int
		answer string
		file   string
	}{
		"no answer":        {-1, "", "x"},
		"half an answer":   {-1, "stream: OK", "x"},
		"no name":          {-1, "stream:  FOUND\x00", "x"},
		"another answer":   {-1, "OK\x00", "x"},
		"error":            {-1, "Can't allocate memory ERROR\x00", "x"},
		"clean too early":  {1, "stream: OK\x00", big},
		"limit of clamd":   {1, "INSTREAM size limit exceeded. ERROR\x00", big},
		"gone in the file": {1, "", big},
	} {
		t.Run(name, func(t *testing.T) {
			addr, _ := fake(t, c.early, c.answer)
			found, err := (Clamd{addr, 100 << 20}).File(context.Background(), strings.NewReader(c.file))
			if err == nil {
				t.Fatalf("got %q and no error", found)
			}
		})
	}
	for _, addr := range []string{"tcp://127.0.0.1:1", "unix:///nowhere/clamd.sock", "127.0.0.1:3310", ""} {
		if _, err := (Clamd{addr, 100}).File(context.Background(), strings.NewReader("x")); err == nil {
			t.Fatalf("%q: no error", addr)
		}
	}
	// Check does not believe a scanner that calls everything clean, or everything bad
	// for another reason.
	for _, answer := range []string{"stream: OK\x00", "stream: Eicar-Test-Signature FOUND\x00", "stream: Heuristics.Limits.Exceeded.MaxFileSize FOUND\x00"} {
		addr, _ := fake(t, -1, answer)
		if err := (Clamd{addr, 1 << 20}).Check(context.Background()); err == nil {
			t.Fatalf("Check passes %q", answer)
		}
	}
}

func TestStops(t *testing.T) {
	l, err := net.Listen("tcp", "127.0.0.1:0") // takes the connection, and is silent
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	begin := time.Now()
	_, err = (Clamd{"tcp://" + l.Addr().String(), 100}).File(ctx, strings.NewReader("x"))
	if !errors.Is(err, context.DeadlineExceeded) || time.Since(begin) > 5*time.Second {
		t.Fatalf("%v after %s", err, time.Since(begin))
	}
}

// TestRealClamd needs a clamd: CLAMD_ADDRESS, and CLAMD_MAX in bytes. See the README.
func TestRealClamd(t *testing.T) {
	addr := os.Getenv("CLAMD_ADDRESS")
	if addr == "" {
		t.Skip("CLAMD_ADDRESS is not set")
	}
	size, err := strconv.ParseInt(os.Getenv("CLAMD_MAX"), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	c := Clamd{Address: addr, Max: size}
	ctx := context.Background()
	begin := time.Now()
	if err := c.Check(ctx); err != nil {
		t.Fatal(err)
	}
	t.Logf("Check took %s", time.Since(begin))
	if found, err := c.File(ctx, strings.NewReader(testFile)); found == "" || err != nil {
		t.Fatalf("the test file: %q, %v", found, err)
	}
}
