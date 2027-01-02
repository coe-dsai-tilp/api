package forum

import (
	"context"
	"errors"

	"github.com/jackc/pgx/v5"
)

// readLocked reads a row for a change that checks If-Match. The lock makes
// changes at once take turns, so the ETag is compared with the saved row.
//
// The plain read comes first, because the lock finds only rows that the caller
// may change. For a row they may only see, it returns the plain read with
// locked = false. The handler then answers why it refuses, and must not write.
func readLocked[T any](ctx context.Context, ident string,
	get, lock func(context.Context, string) (T, error), id func(T) string,
) (row T, locked bool, err error) {
	seen, err := get(ctx, ident)
	if err != nil {
		return seen, false, err
	}
	row, err = lock(ctx, id(seen))
	if errors.Is(err, pgx.ErrNoRows) {
		return seen, false, nil
	}
	return row, err == nil, err
}

func lockedThread(ctx context.Context, tx Tx, ident string) (ThreadRecord, bool, error) {
	return readLocked(ctx, ident, tx.GetThread, tx.LockThread, func(th ThreadRecord) string { return th.ID })
}

func lockedReply(ctx context.Context, tx Tx, id string) (ReplyRecord, bool, error) {
	return readLocked(ctx, id, tx.GetReply, tx.LockReply, func(rep ReplyRecord) string { return rep.ID })
}

func lockedInfraction(ctx context.Context, tx Tx, ident string) (InfractionRecord, bool, error) {
	return readLocked(ctx, ident, tx.GetInfraction, tx.LockInfraction, func(rec InfractionRecord) string { return rec.ID })
}
