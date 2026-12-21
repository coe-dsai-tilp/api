// Command migrate applies the database migrations.
//
// It reads the dbmate file format used by the commons repository
// (src/migrations, rules in docs/conduct-migrations.md) and records applied
// versions in dbmate's schema_migrations table, so dbmate and this tool can
// be used on the same database. It exists so the API can be run on a machine
// without dbmate.
//
//	migrate create   create the database named in DATABASE_URL
//	migrate up       apply every pending migration
//	migrate down     roll back the latest migration
//	migrate status   list migrations and whether each is applied
//	migrate drop     drop the database (development only)
//	migrate seed     load demo data from db/seed/demo.sql (development only)
//
// MIGRATIONS_DIRS is a comma-separated list of directories, read together
// and applied in version order. Default: ../commons/src/migrations,
// db/migrations, and database/pgdb/src/migrations when that directory exists
// (the search layer that shares this database; it needs the pgvector
// extension, so the database must provide it).
package main

import (
	"context"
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

type migration struct {
	version string
	name    string
	up      string
	down    string
	upTx    bool
	downTx  bool
}

var fileName = regexp.MustCompile(`^(\d{14})_(.+)\.sql$`)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: migrate create|up|down|status|drop|seed")
		os.Exit(2)
	}
	dsn := os.Getenv("DATABASE_URL")
	if dsn == "" {
		fail(errors.New("DATABASE_URL is not set"))
	}
	ctx := context.Background()

	switch os.Args[1] {
	case "create", "drop":
		fail(createOrDrop(ctx, dsn, os.Args[1]))
		return
	case "seed":
		b, err := os.ReadFile(filepath.Join("db", "seed", "demo.sql"))
		fail(err)
		conn, err := pgx.Connect(ctx, dsn)
		fail(err)
		defer conn.Close(ctx)
		fail(pgx.BeginFunc(ctx, conn, func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, string(b))
			return err
		}))
		fmt.Println("Loaded db/seed/demo.sql.")
		return
	}

	dirs := os.Getenv("MIGRATIONS_DIRS")
	if dirs == "" {
		dirs = filepath.Join("..", "commons", "src", "migrations") + "," + filepath.Join("db", "migrations")
		if pgdb := filepath.Join("database", "pgdb", "src", "migrations"); isDir(pgdb) {
			dirs += "," + pgdb
		}
	}
	migs, err := load(strings.Split(dirs, ","))
	fail(err)

	conn, err := pgx.Connect(ctx, dsn)
	fail(err)
	defer conn.Close(ctx)
	_, err = conn.Exec(ctx, `CREATE TABLE IF NOT EXISTS schema_migrations (version varchar(128) PRIMARY KEY)`)
	fail(err)
	applied := map[string]bool{}
	rows, err := conn.Query(ctx, `SELECT version FROM schema_migrations`)
	fail(err)
	for rows.Next() {
		var v string
		fail(rows.Scan(&v))
		applied[v] = true
	}
	fail(rows.Err())

	switch os.Args[1] {
	case "status":
		for _, m := range migs {
			mark := "[ ]"
			if applied[m.version] {
				mark = "[X]"
			}
			fmt.Printf("%s %s_%s\n", mark, m.version, m.name)
		}
	case "up":
		n := 0
		for _, m := range migs {
			if applied[m.version] {
				continue
			}
			fmt.Printf("Applying: %s_%s\n", m.version, m.name)
			fail(run(ctx, conn, m.up, m.upTx, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `INSERT INTO schema_migrations (version) VALUES ($1)`, m.version)
				return err
			}))
			n++
		}
		fmt.Printf("Applied %d migration(s).\n", n)
	case "down":
		for i := len(migs) - 1; i >= 0; i-- {
			m := migs[i]
			if !applied[m.version] {
				continue
			}
			fmt.Printf("Rolling back: %s_%s\n", m.version, m.name)
			fail(run(ctx, conn, m.down, m.downTx, func(tx pgx.Tx) error {
				_, err := tx.Exec(ctx, `DELETE FROM schema_migrations WHERE version = $1`, m.version)
				return err
			}))
			return
		}
		fmt.Println("Nothing to roll back.")
	default:
		fail(fmt.Errorf("unknown command %q", os.Args[1]))
	}
}

func isDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func fail(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "migrate:", err)
		os.Exit(1)
	}
}

// run executes one block. In a transaction (the default) the version row is
// written in the same transaction, so a failed block leaves nothing behind.
func run(ctx context.Context, conn *pgx.Conn, sql string, inTx bool, record func(pgx.Tx) error) error {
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

func load(dirs []string) ([]migration, error) {
	var out []migration
	seen := map[string]string{}
	for _, dir := range dirs {
		dir = strings.TrimSpace(dir)
		entries, err := os.ReadDir(dir)
		if err != nil {
			return nil, fmt.Errorf("migrations directory %s: %w", dir, err)
		}
		for _, e := range entries {
			m := fileName.FindStringSubmatch(e.Name())
			if e.IsDir() || m == nil {
				continue
			}
			if prev, dup := seen[m[1]]; dup {
				return nil, fmt.Errorf("version %s is in both %s and %s", m[1], prev, dir)
			}
			seen[m[1]] = dir
			b, err := os.ReadFile(filepath.Join(dir, e.Name()))
			if err != nil {
				return nil, err
			}
			mig, err := parse(string(b))
			if err != nil {
				return nil, fmt.Errorf("%s: %w", e.Name(), err)
			}
			mig.version, mig.name = m[1], m[2]
			out = append(out, mig)
		}
	}
	slices.SortFunc(out, func(a, b migration) int { return strings.Compare(a.version, b.version) })
	return out, nil
}

var marker = regexp.MustCompile(`(?m)^--\s*migrate:(up|down)(.*)$`)

// parse splits a dbmate file into its up and down blocks and reads the
// transaction:false option.
func parse(s string) (migration, error) {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	locs := marker.FindAllStringSubmatchIndex(s, -1)
	m := migration{upTx: true, downTx: true}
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
			m.up, m.upTx = body, inTx
		} else {
			m.down, m.downTx = body, inTx
		}
		found[kind] = true
	}
	if !found["up"] || !found["down"] {
		return m, errors.New("needs both -- migrate:up and -- migrate:down")
	}
	return m, nil
}

// createOrDrop connects to the maintenance database "postgres" on the same
// server and creates or drops the database named in the URL.
func createOrDrop(ctx context.Context, dsn, cmd string) error {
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
			fmt.Printf("Database %s exists.\n", name)
			return nil
		}
		_, err = conn.Exec(ctx, "CREATE DATABASE "+ident)
		if err == nil {
			fmt.Printf("Created database %s.\n", name)
		}
		return err
	}
	_, err = conn.Exec(ctx, "DROP DATABASE IF EXISTS "+ident+" WITH (FORCE)")
	if err == nil {
		fmt.Printf("Dropped database %s.\n", name)
	}
	return err
}
