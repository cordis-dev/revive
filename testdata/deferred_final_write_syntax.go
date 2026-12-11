package fixtures

import (
	"context"
	"io"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jmoiron/sqlx"
	"github.com/klauspost/compress/gzip"
	"gorm.io/gorm"
)

// Cases deferred-final-write settles from the syntax: these imports are not resolved, so the types are missing.

func sqlxBeginx(db *sqlx.DB) error {
	tx, err := db.Beginx()
	if err != nil {
		return err
	}
	defer tx.Commit() // MATCH /deferred tx.Commit drops its error, though it commits the transaction; check its error on the success path/
	_, err = tx.Exec("DELETE FROM t")
	return err
}

func sqlxMustBegin(db *sqlx.DB) error {
	tx := db.MustBegin()
	defer tx.Commit() // MATCH /deferred tx.Commit drops its error, though it commits the transaction; check its error on the success path/
	return nil
}

func sqlxBeginTxx(ctx context.Context, db *sqlx.DB) error {
	var tx, err = db.BeginTxx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() {
		tx.Commit() // MATCH /deferred tx.Commit drops its error, though it commits the transaction; check its error on the success path/
	}()
	return nil
}

func sqlxLiteralParameter(db *sqlx.DB) error {
	tx, err := db.Beginx()
	if err != nil {
		return err
	}
	defer func(t *sqlx.Tx) {
		t.Commit() // MATCH /deferred t.Commit drops its error, though it commits the transaction; check its error on the success path/
	}(tx)
	return nil
}

// Not reported: the Begin of gorm returns a single value, of another type.
func gormBegin(db *gorm.DB) error {
	tx := db.Begin()
	defer tx.Commit()
	return tx.Error
}

// Not reported: Commit with arguments is not that of a *sql.Tx.
func pgxBegin(ctx context.Context, pool *pgxpool.Pool) error {
	tx, err := pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Commit(ctx)
	return nil
}

// Not reported: without types, a transaction is known only by the call that defined it.
func sqlxParameter(tx *sqlx.Tx) error {
	defer tx.Commit()
	return nil
}

// Not reported: the success path checks Commit.
func sqlxCommitChecked(db *sqlx.DB) error {
	tx, err := db.Beginx()
	if err != nil {
		return err
	}
	defer tx.Commit()
	return tx.Commit()
}

// The gzip writer of github.com/klauspost/compress, a drop-in replacement for compress/gzip, also writes its trailer
// in Close.
func klauspostGzip(w io.Writer, data []byte) error {
	gw := gzip.NewWriter(w)
	defer gw.Close() // MATCH /deferred gw.Close drops its error, though it writes the last compressed block and the gzip trailer; check its error on the success path/
	_, err := gw.Write(data)
	return err
}

func klauspostGzipLevel(w io.Writer) error {
	gw, err := gzip.NewWriterLevel(w, gzip.BestSpeed)
	if err != nil {
		return err
	}
	defer func() {
		gw.Close() // MATCH /deferred gw.Close drops its error, though it writes the last compressed block and the gzip trailer; check its error on the success path/
	}()
	return nil
}

// Not reported: a reader, and a writer checked on the success path.
func klauspostReader(r io.Reader) error {
	gr, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer gr.Close()
	return nil
}

func klauspostChecked(w io.Writer) error {
	gw := gzip.NewWriter(w)
	defer gw.Close()
	return gw.Close()
}

// Not reported: without types, a writer is known only by the call that defined it.
func klauspostParameter(gw *gzip.Writer) error {
	defer gw.Close()
	return nil
}

// Reported: without types, a writer defined by a call in parentheses is still known by that call.
func klauspostParenthesized(w io.Writer) error {
	gw := (gzip.NewWriter(w))
	defer gw.Close() // MATCH /deferred gw.Close drops its error, though it writes the last compressed block and the gzip trailer; check its error on the success path/
	return nil
}
