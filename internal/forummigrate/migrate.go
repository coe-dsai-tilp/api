// Package forummigrate provides the forum-only dbmate-compatible migration
// runner. It deliberately refuses Core and search migration directories so
// forum databases stay completely isolated.
package forummigrate

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
)

const advisoryLockKey = "commons-forum-migrations"

// Migration is one parsed SQL file in dbmate format.
type Migration struct {
	Version  string
	Name     string
	Checksum string
	Up       string
	Down     string
	UpTx     bool
	DownTx   bool
}

// StatusEntry reports whether a migration is applied and if its checksum matches.
type StatusEntry struct {
	Migration Migration
	Applied   bool
	Drift     bool
}

var (
	fileName = regexp.MustCompile(`^(\d{14})_(.+)\.sql$`)
	marker   = regexp.MustCompile(`(?m)^--\s*migrate:(up|down)(.*)$`)
)

// ValidateDir rejects Core and search migration directories.
func ValidateDir(dir string) error {
	norm := strings.ToLower(filepath.ToSlash(filepath.Clean(strings.ReplaceAll(dir, `\`, "/"))))
	if strings.Contains(norm, "pgdb/src/core") || strings.Contains(norm, "src/core/migrations") {
		return fmt.Errorf("refusing Core migration directory %q in forum-migrate", dir)
	}
	if strings.Contains(norm, "pgdb/src/search") || strings.Contains(norm, "src/search/migrations") {
		return fmt.Errorf("refusing search migration directory %q in forum-migrate", dir)
	}
	return nil
}

// Load reads and sorts forum migrations from one directory.
func Load(dir string) ([]Migration, error) {
	dir = strings.TrimSpace(dir)
	if err := ValidateDir(dir); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("migrations directory %s: %w", dir, err)
	}
	var out []Migration
	seen := map[string]string{}
	for _, e := range entries {
		m := fileName.FindStringSubmatch(e.Name())
		if e.IsDir() || m == nil {
			continue
		}
		if prev, dup := seen[m[1]]; dup {
			return nil, fmt.Errorf("duplicate migration version %s (%s and %s)", m[1], prev, e.Name())
		}
		seen[m[1]] = e.Name()
		b, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			return nil, err
		}
		mig, err := Parse(string(b))
		if err != nil {
			return nil, fmt.Errorf("%s: %w", e.Name(), err)
		}
		mig.Version, mig.Name = m[1], m[2]
		sum := sha256.Sum256([]byte(strings.ReplaceAll(string(b), "\r\n", "\n")))
		mig.Checksum = hex.EncodeToString(sum[:])
		out = append(out, mig)
	}
	slices.SortFunc(out, func(a, b Migration) int { return strings.Compare(a.Version, b.Version) })
	return out, nil
}

// Parse splits a dbmate-formatted migration into up and down blocks.
func Parse(s string) (Migration, error) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	locs := marker.FindAllStringSubmatchIndex(s, -1)
	m := Migration{UpTx: true, DownTx: true}
	found := map[string]bool{}
	for i, loc := range locs {
		kind := s[loc[2]:loc[3]]
		opts := s[loc[4]:loc[5]]
		end := len(s)
		if i+1 < len(locs) {
			end = locs[i+1][0]
		}
		body := s[loc[1]:end]
		inTx := !strings.Contains(opts, "transaction:false")
		if kind == "up" {
			m.Up, m.UpTx = body, inTx
		} else {
			m.Down, m.DownTx = body, inTx
		}
		found[kind] = true
	}
	if !found["up"] || !found["down"] {
		return m, errors.New("needs both -- migrate:up and -- migrate:down")
	}
	return m, nil
}

// EnsureTable creates schema_migrations if needed.
func EnsureTable(ctx context.Context, conn *pgx.Conn) error {
	if _, err := conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version varchar(128) PRIMARY KEY, checksum text)`); err != nil {
		return err
	}
	_, err := conn.Exec(ctx, `ALTER TABLE schema_migrations ADD COLUMN IF NOT EXISTS checksum text`)
	return err
}

func readApplied(ctx context.Context, conn *pgx.Conn) (map[string]*string, error) {
	var exists bool
	if err := conn.QueryRow(ctx, `SELECT to_regclass('schema_migrations') IS NOT NULL`).Scan(&exists); err != nil {
		return nil, err
	}
	applied := map[string]*string{}
	if !exists {
		return applied, nil
	}
	rows, err := conn.Query(ctx, `SELECT version, to_jsonb(s) ->> 'checksum' FROM schema_migrations s`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var v string
		var checksum *string
		if err := rows.Scan(&v, &checksum); err != nil {
			return nil, err
		}
		applied[v] = checksum
	}
	return applied, rows.Err()
}

// Status returns the applied state for each migration in order.
func Status(ctx context.Context, conn *pgx.Conn, migs []Migration) ([]StatusEntry, error) {
	applied, err := readApplied(ctx, conn)
	if err != nil {
		return nil, err
	}
	out := make([]StatusEntry, 0, len(migs))
	for _, m := range migs {
		checksum, ok := applied[m.Version]
		drift := ok && checksum != nil && *checksum != m.Checksum
		out = append(out, StatusEntry{Migration: m, Applied: ok, Drift: drift})
	}
	return out, nil
}

// Up applies all pending migrations under an advisory lock.
func Up(ctx context.Context, conn *pgx.Conn, migs []Migration) ([]Migration, error) {
	if err := lock(ctx, conn); err != nil {
		return nil, err
	}
	defer unlock(conn)
	if err := EnsureTable(ctx, conn); err != nil {
		return nil, err
	}
	applied, err := readApplied(ctx, conn)
	if err != nil {
		return nil, err
	}
	var ran []Migration
	for _, m := range migs {
		checksum, ok := applied[m.Version]
		if ok {
			if checksum != nil && *checksum != m.Checksum {
				return ran, fmt.Errorf("migration %s_%s checksum changed", m.Version, m.Name)
			}
			if checksum == nil {
				if _, err := conn.Exec(ctx, `UPDATE schema_migrations SET checksum=$2 WHERE version=$1 AND checksum IS NULL`, m.Version, m.Checksum); err != nil {
					return ran, err
				}
			}
			continue
		}
		if err := execBlock(ctx, conn, m.Up, m.UpTx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version, checksum) VALUES ($1, $2)`, m.Version, m.Checksum)
			return err
		}); err != nil {
			return ran, fmt.Errorf("apply %s_%s: %w", m.Version, m.Name, err)
		}
		ran = append(ran, m)
	}
	return ran, nil
}

// Down rolls back the single latest applied migration under an advisory lock.
func Down(ctx context.Context, conn *pgx.Conn, migs []Migration) (*Migration, error) {
	if err := lock(ctx, conn); err != nil {
		return nil, err
	}
	defer unlock(conn)
	if err := EnsureTable(ctx, conn); err != nil {
		return nil, err
	}
	applied, err := readApplied(ctx, conn)
	if err != nil {
		return nil, err
	}
	for i := len(migs) - 1; i >= 0; i-- {
		m := migs[i]
		checksum, ok := applied[m.Version]
		if !ok {
			continue
		}
		if checksum != nil && *checksum != m.Checksum {
			return nil, fmt.Errorf("migration %s_%s checksum changed", m.Version, m.Name)
		}
		if err := execBlock(ctx, conn, m.Down, m.DownTx, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `DELETE FROM schema_migrations WHERE version = $1`, m.Version)
			return err
		}); err != nil {
			return nil, fmt.Errorf("rollback %s_%s: %w", m.Version, m.Name, err)
		}
		cp := m
		return &cp, nil
	}
	return nil, nil
}

// DownAll rolls back every applied migration in reverse order.
func DownAll(ctx context.Context, conn *pgx.Conn, migs []Migration) (int, error) {
	count := 0
	for {
		m, err := Down(ctx, conn, migs)
		if err != nil {
			return count, err
		}
		if m == nil {
			return count, nil
		}
		count++
	}
}

func lock(ctx context.Context, conn *pgx.Conn) error {
	_, err := conn.Exec(ctx, `SELECT pg_advisory_lock(hashtextextended($1, 0))`, advisoryLockKey)
	return err
}

func unlock(conn *pgx.Conn) {
	_, _ = conn.Exec(context.Background(), `SELECT pg_advisory_unlock(hashtextextended($1, 0))`, advisoryLockKey)
}

func execBlock(ctx context.Context, conn *pgx.Conn, sql string, inTx bool, record func(pgx.Tx) error) error {
	if !inTx {
		if _, err := conn.Exec(ctx, sql); err != nil {
			return err
		}
		return pgx.BeginFunc(ctx, conn, record)
	}
	return pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, sql); err != nil {
			return err
		}
		return record(tx)
	})
}

// CreateOrDrop creates or drops the database named in dsn via the maintenance DB.
func CreateOrDrop(ctx context.Context, dsn, cmd string) error {
	u, err := url.Parse(dsn)
	if err != nil {
		return err
	}
	name := strings.TrimPrefix(u.Path, "/")
	if name == "" {
		return errors.New("DATABASE_URL names no database")
	}
	u.Path = "/postgres"
	conn, err := pgx.Connect(ctx, u.String())
	if err != nil {
		return err
	}
	defer conn.Close(ctx)
	ident := pgx.Identifier{name}.Sanitize()
	if cmd == "create" {
		var exists bool
		if err := conn.QueryRow(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`, name).Scan(&exists); err != nil {
			return err
		}
		if exists {
			return nil
		}
		_, err = conn.Exec(ctx, "CREATE DATABASE "+ident)
		return err
	}
	_, err = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)")
	return err
}
