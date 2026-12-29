// Command forum-migrate applies migrations strictly to the forum database.
//
//	forum-migrate create   create the forum database named in DATABASE_URL
//	forum-migrate up       apply all pending forum migrations
//	forum-migrate down     roll back the latest forum migration
//	forum-migrate status   show applied/pending status and checksum drift
//	forum-migrate drop     drop the forum database (APP_ENV=development only)
//
// It defaults to ../pgdb/src/forum/migrations and refuses Core or search directories.
package main

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/jackc/pgx/v5"

	"github.com/coe-dsai-tilp/api/internal/forummigrate"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: forum-migrate create|up|down|status|drop")
		os.Exit(2)
	}
	dsn := os.Getenv("FORUM_DATABASE_URL")
	if dsn == "" {
		dsn = os.Getenv("DATABASE_URL")
	}
	if dsn == "" {
		fail(errors.New("FORUM_DATABASE_URL or DATABASE_URL is required"))
	}
	ctx := context.Background()
	cmd := os.Args[1]
	switch cmd {
	case "create", "drop":
		if cmd == "drop" && os.Getenv("APP_ENV") != "development" {
			fail(errors.New("forum-migrate drop is allowed only when APP_ENV=development"))
		}
		fail(forummigrate.CreateOrDrop(ctx, dsn, cmd))
		fmt.Printf("Done: %s.\n", cmd)
		return
	}

	dir := os.Getenv("FORUM_MIGRATIONS_DIR")
	if dir == "" {
		dir = "../pgdb/src/forum/migrations"
	}
	migs, err := forummigrate.Load(dir)
	fail(err)

	conn, err := pgx.Connect(ctx, dsn)
	fail(err)
	defer conn.Close(ctx)

	switch cmd {
	case "status":
		entries, err := forummigrate.Status(ctx, conn, migs)
		fail(err)
		for _, e := range entries {
			mark := "[ ]"
			if e.Applied {
				mark = "[X]"
				if e.Drift {
					mark = "[!]"
				}
			}
			fmt.Printf("%s %s_%s\n", mark, e.Migration.Version, e.Migration.Name)
		}
	case "up":
		ran, err := forummigrate.Up(ctx, conn, migs)
		fail(err)
		for _, m := range ran {
			fmt.Printf("Applied: %s_%s\n", m.Version, m.Name)
		}
		fmt.Printf("Applied %d forum migration(s).\n", len(ran))
	case "down":
		m, err := forummigrate.Down(ctx, conn, migs)
		fail(err)
		if m == nil {
			fmt.Println("Nothing to roll back.")
			return
		}
		fmt.Printf("Rolled back: %s_%s\n", m.Version, m.Name)
	default:
		fail(fmt.Errorf("unknown command %q", cmd))
	}
}

func fail(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "forum-migrate:", err)
		os.Exit(1)
	}
}
