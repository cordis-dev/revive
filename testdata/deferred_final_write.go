package fixtures

import (
	"archive/tar"
	"archive/zip"
	"compress/gzip"
	"context"
	"database/sql"
	"errors"
	"io"
	"log"
	"os"
	"path/filepath"
)

// The shape of Save in helm's pkg/chart/v2/util/save.go: a deferred literal closes the tar writer, the gzip writer
// and the file as statements, and the function returns the file name with a nil error.
func saveChart(filename string, write func(*tar.Writer) error) (string, error) {
	f, err := os.Create(filename)
	if err != nil {
		return "", err
	}
	zipper := gzip.NewWriter(f)
	twriter := tar.NewWriter(zipper)
	rollback := false
	defer func() {
		twriter.Close() // MATCH /deferred twriter.Close drops its error, though it writes the tar footer; check its error on the success path/
		zipper.Close()  // MATCH /deferred zipper.Close drops its error, though it writes the last compressed block and the gzip trailer; check its error on the success path/
		f.Close()
		if rollback {
			os.Remove(filename)
		}
	}()
	if err := write(twriter); err != nil {
		rollback = true
		return filename, err
	}
	return filename, nil
}

// The shape of CreatePluginTarball in helm's internal/plugin/sign.go.
func createTarball(sourceDir string, w io.Writer) error {
	gzw := gzip.NewWriter(w)
	defer gzw.Close() // MATCH /deferred gzw.Close drops its error, though it writes the last compressed block and the gzip trailer; check its error on the success path/

	tw := tar.NewWriter(gzw)
	defer tw.Close() // MATCH /deferred tw.Close drops its error, though it writes the tar footer; check its error on the success path/

	return filepath.Walk(sourceDir, func(path string, info os.FileInfo, err error) error {
		if err != nil {
			return err
		}
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		return tw.WriteHeader(header)
	})
}

// The shape of Create in helm's pkg/storage/driver/sql.go: Rollback on the error paths, a deferred Commit at the end.
func createRecord(db *sql.DB, query string) error {
	transaction, err := db.Begin()
	if err != nil {
		return err
	}
	if _, err := transaction.Exec(query); err != nil {
		defer transaction.Rollback()
		return err
	}
	defer transaction.Commit() // MATCH /deferred transaction.Commit drops its error, though it commits the transaction; check its error on the success path/

	return nil
}

func zipFiles(w io.Writer, names []string) error {
	zw := zip.NewWriter(w)
	defer zw.Close() // MATCH /deferred zw.Close drops its error, though it writes the zip central directory; check its error on the success path/
	for _, name := range names {
		if _, err := zw.Create(name); err != nil {
			return err
		}
	}
	return nil
}

func gzipLevel(w io.Writer, data []byte) error {
	gw, err := gzip.NewWriterLevel(w, gzip.BestCompression)
	if err != nil {
		return err
	}
	defer gw.Close() // MATCH /deferred gw.Close drops its error, though it writes the last compressed block and the gzip trailer; check its error on the success path/
	_, err = gw.Write(data)
	return err
}

// A writer passed in, or held in a field, is told apart by its type.
func writeTo(gw *gzip.Writer, data []byte) error {
	defer gw.Close() // MATCH /deferred gw.Close drops its error, though it writes the last compressed block and the gzip trailer; check its error on the success path/
	_, err := gw.Write(data)
	return err
}

type archiver struct {
	tw *tar.Writer
}

func (a *archiver) finish() error {
	defer a.tw.Close() // MATCH /deferred a.tw.Close drops its error, though it writes the tar footer; check its error on the success path/
	return a.tw.Flush()
}

// A type embedding a writer or a transaction has its Close or Commit.
type compressor struct {
	*gzip.Writer
}

func (c compressor) compress(data []byte) error {
	defer c.Close() // MATCH /deferred c.Close drops its error, though it writes the last compressed block and the gzip trailer; check its error on the success path/
	_, err := c.Write(data)
	return err
}

type wrappedTx struct {
	*sql.Tx
}

func beginWrapped(ctx context.Context, db *sql.DB) (*wrappedTx, error) {
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	return &wrappedTx{tx}, nil
}

func storeWrapped(ctx context.Context, db *sql.DB) error {
	tx, err := beginWrapped(ctx, db)
	if err != nil {
		return err
	}
	defer tx.Commit() // MATCH /deferred tx.Commit drops its error, though it commits the transaction; check its error on the success path/
	_, err = tx.ExecContext(ctx, "INSERT INTO t VALUES (1)")
	return err
}

// A deferred literal that commits or rolls back by the error, dropping the error of Commit.
func storeOrRollback(db *sql.DB) (err error) {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			tx.Rollback()
			return
		}
		tx.Commit() // MATCH /deferred tx.Commit drops its error, though it commits the transaction; check its error on the success path/
	}()
	_, err = tx.Exec("DELETE FROM t")
	return err
}

// A Close made only when the function returns an error cannot hide a failed final write.
func closeOnErrorOnly(w io.Writer, data []byte) (err error) {
	tw := tar.NewWriter(w)
	defer func() {
		if err != nil && tw != nil {
			tw.Close()
		} else {
			tw.Close() // MATCH /deferred tw.Close drops its error, though it writes the tar footer; check its error on the success path/
		}
	}()
	return finishTar(tw, data)
}

// Reported: an error local to the deferred literal does not mean the function returns one.
func closeOnLocalError(w io.Writer, f *os.File) (err error) {
	tw := tar.NewWriter(w)
	defer func() {
		if err := f.Sync(); err != nil {
			tw.Close() // MATCH /deferred tw.Close drops its error, though it writes the tar footer; check its error on the success path/
		}
	}()
	return tw.WriteHeader(&tar.Header{Name: "a"})
}

func finishTar(tw *tar.Writer, data []byte) error {
	if _, err := tw.Write(data); err != nil {
		return err
	}
	return tw.Close()
}

// A function literal returning an error is checked on its own.
func walkInto(w io.Writer) func() error {
	return func() error {
		tw := tar.NewWriter(w)
		defer tw.Close() // MATCH /deferred tw.Close drops its error, though it writes the tar footer; check its error on the success path/
		return tw.WriteHeader(&tar.Header{Name: "a"})
	}
}

// Not reported: the deferred literal uses the result of Close.
func closeIntoResult(w io.Writer, data []byte) (retErr error) {
	gw := gzip.NewWriter(w)
	defer func() {
		if err := gw.Close(); err != nil && retErr == nil {
			retErr = err
		}
	}()
	_, err := gw.Write(data)
	return err
}

func closeJoined(w io.Writer, data []byte) (err error) {
	tw := tar.NewWriter(w)
	defer func() {
		err = errors.Join(err, tw.Close())
	}()
	_, err = tw.Write(data)
	return err
}

func closeLogged(w io.Writer) error {
	zw := zip.NewWriter(w)
	defer func() {
		if err := zw.Close(); err != nil {
			log.Println(err)
		}
	}()
	_, err := zw.Create("a")
	return err
}

// Not reported: the result is dropped on purpose.
func closeBlank(w io.Writer) error {
	gw := gzip.NewWriter(w)
	defer func() {
		_ = gw.Close()
	}()
	_, err := gw.Write(nil)
	return err
}

// Not reported: the deferred Close only cleans up on the error paths, and the success path checks Close.
func closeOnSuccessPath(w io.Writer, data []byte) error {
	gw := gzip.NewWriter(w)
	defer gw.Close()
	tw := tar.NewWriter(gw)
	defer tw.Close()
	if _, err := tw.Write(data); err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return err
	}
	return gw.Close()
}

func closeParameter(w io.Writer, data []byte) error {
	tw := tar.NewWriter(w)
	defer func(_ int, tw *tar.Writer) {
		tw.Close() // MATCH /deferred tw.Close drops its error, though it writes the tar footer; check its error on the success path/
	}(0, tw)
	_, err := tw.Write(data)
	return err
}

func closeParameterOnSuccessPath(w io.Writer, data []byte) error {
	tw := tar.NewWriter(w)
	defer func(tw *tar.Writer) {
		tw.Close()
	}(tw)
	if _, err := tw.Write(data); err != nil {
		return err
	}
	return tw.Close()
}

// Not reported: the deferred literal checks Close on the writer it gets as an argument.
func closeCheckedOnParameter(w io.Writer, data []byte) (retErr error) {
	tw := tar.NewWriter(w)
	defer tw.Close()
	defer func(t *tar.Writer) {
		if err := t.Close(); err != nil && retErr == nil {
			retErr = err
		}
	}(tw)
	_, err := tw.Write(data)
	return err
}

func closeAssigned(w io.Writer) error {
	zw := zip.NewWriter(w)
	defer zw.Close()
	if _, err := zw.Create("a"); err != nil {
		return err
	}
	err := zw.Close()
	return err
}

func commitOnSuccessPath(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Commit()
	if _, err := tx.Exec("DELETE FROM t"); err != nil {
		return err
	}
	return tx.Commit()
}

// Not reported: Rollback after Commit is the usual pattern, and its error does not matter.
func rollbackDeferred(db *sql.DB) error {
	tx, err := db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if _, err := tx.Exec("DELETE FROM t"); err != nil {
		return err
	}
	return tx.Commit()
}

// Not reported: readers, files and other types with a Close or Commit method.
func readGzip(r io.Reader) error {
	gr, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	defer gr.Close()
	_, err = io.ReadAll(gr)
	return err
}

func readZip(name string) error {
	zr, err := zip.OpenReader(name)
	if err != nil {
		return err
	}
	defer zr.Close()
	return nil
}

func writeFile(name string) error {
	f, err := os.Create(name)
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = f.WriteString("a")
	return err
}

type batch struct{}

func (batch) Commit() error { return nil }
func (batch) Close() error  { return nil }

func otherCommit(b batch) error {
	defer b.Commit()
	defer b.Close()
	return nil
}

func closer(c io.WriteCloser) error {
	defer c.Close()
	_, err := c.Write(nil)
	return err
}

// A Close method of its own on a type embedding a writer is not the writer's.
type ownClose struct {
	*gzip.Writer
}

func (ownClose) Close() error { return nil }

func closeOwn(o ownClose) error {
	defer o.Close()
	return nil
}

// Not reported: a function that returns no error has no caller to report the failure to.
func noError(w io.Writer) {
	gw := gzip.NewWriter(w)
	defer gw.Close()
	gw.Write(nil)
}

func notLastError(w io.Writer) (error, int) {
	gw := gzip.NewWriter(w)
	defer gw.Close()
	return nil, 0
}

// Not reported: a function literal that returns no error, inside one that does.
func literalWithoutError(w io.Writer) error {
	func() {
		tw := tar.NewWriter(w)
		defer tw.Close()
	}()
	return nil
}

// Reported: parentheses do not make a dropped Close a checked one.
func parenthesizedClose(w io.Writer) error {
	tw := tar.NewWriter(w)
	defer tw.Close() // MATCH /deferred tw.Close drops its error, though it writes the tar footer; check its error on the success path/
	(tw.Close())
	_ = (tw.Close())
	return nil
}

// Reported: a deferred literal or method in parentheses.
func parenthesizedDefer(w io.Writer) error {
	tw := tar.NewWriter(w)
	defer (tw.Close)() // MATCH /deferred tw.Close drops its error, though it writes the tar footer; check its error on the success path/
	zw := zip.NewWriter(w)
	defer (func() {
		zw.Close() // MATCH /deferred zw.Close drops its error, though it writes the zip central directory; check its error on the success path/
	})()
	return nil
}

// Not reported: a Close made only when the function returns an error, after a guard on a nil error.
func closeAfterNilGuard(w io.Writer) (err error) {
	tw := tar.NewWriter(w)
	defer func() {
		if err == nil {
			return
		}
		tw.Close()
	}()
	return tw.Flush()
}

func closeAfterNilGuardWithElse(w io.Writer) (err error) {
	tw := tar.NewWriter(w)
	defer func() {
		if err == nil {
			return
		} else {
			log.Println(err)
		}
		tw.Close()
	}()
	return tw.Flush()
}

func closeInElseOfNilCheck(w io.Writer) (err error) {
	tw := tar.NewWriter(w)
	defer func() {
		if err == nil {
			tw.Close() // MATCH /deferred tw.Close drops its error, though it writes the tar footer; check its error on the success path/
		} else {
			tw.Close()
		}
	}()
	return tw.Flush()
}

func closeInErrorCase(w io.Writer) (err error) {
	tw := tar.NewWriter(w)
	defer func() {
		switch {
		case err != nil:
			tw.Close()
		default:
			tw.Close() // MATCH /deferred tw.Close drops its error, though it writes the tar footer; check its error on the success path/
		}
	}()
	return tw.Flush()
}

func closeAfterNilCase(w io.Writer) (err error) {
	tw := tar.NewWriter(w)
	defer func() {
		switch {
		case err == nil:
			return
		default:
			tw.Close()
		}
	}()
	return tw.Flush()
}

func closeInCasesAroundNilCase(w io.Writer, verbose bool) (err error) {
	tw := tar.NewWriter(w)
	defer func() {
		switch {
		default:
			tw.Close()
		case verbose:
			tw.Close() // MATCH /deferred tw.Close drops its error, though it writes the tar footer; check its error on the success path/
		case err == nil:
			fallthrough
		case !verbose:
			tw.Close() // MATCH /deferred tw.Close drops its error, though it writes the tar footer; check its error on the success path/
		}
	}()
	return tw.Flush()
}

// Reported: a guard that does not return leaves the rest on the success path.
func closeAfterNilCheckWithoutReturn(w io.Writer) (err error) {
	tw := tar.NewWriter(w)
	defer func() {
		if err == nil {
			log.Println("ok")
		}
		tw.Close() // MATCH /deferred tw.Close drops its error, though it writes the tar footer; check its error on the success path/
	}()
	return tw.Flush()
}

// Reported: a Close declared only to the blank identifier is not checked.
func closeDeclaredBlank(w io.Writer) error {
	tw := tar.NewWriter(w)
	defer tw.Close() // MATCH /deferred tw.Close drops its error, though it writes the tar footer; check its error on the success path/
	var _ = tw.Close()
	return nil
}

// Reported: fallthrough reaches the error case while err is nil.
func closeInErrorCaseByFallthrough(w io.Writer, done bool) (err error) {
	tw := tar.NewWriter(w)
	defer func() {
		switch {
		case done:
			fallthrough
		case err != nil:
			tw.Close() // MATCH /deferred tw.Close drops its error, though it writes the tar footer; check its error on the success path/
		}
	}()
	return tw.Flush()
}

// Not reported: a parenthesized receiver names the same writer as the checked Close.
func closeParenthesizedReceiver(w io.Writer) error {
	tw := tar.NewWriter(w)
	defer (tw).Close()
	return tw.Close()
}

// Not reported: the checked Close runs through the parameter of a called function literal.
func closeCheckedThroughLiteralParam(w io.Writer) error {
	tw := tar.NewWriter(w)
	defer tw.Close()
	return func(x *tar.Writer) error { return x.Close() }(tw)
}

// Not reported: after if err == nil { panic(...) }, Close runs only on the error path.
func closeAfterPanicGuard(w io.Writer) (err error) {
	tw := tar.NewWriter(w)
	defer func() {
		if err == nil {
			panic("unreachable")
		}
		tw.Close()
	}()
	return tw.Flush()
}

// Reported: range, select and type-switch blocks in the deferred literal have two successors and no condition.
func closeAfterBranchingStatements(w io.Writer, cs []io.Closer, a, b chan int, v any) error {
	tw := tar.NewWriter(w)
	defer func() {
		for _, c := range cs {
			c.Close()
		}
		select {
		case <-a:
		case <-b:
		}
		switch v.(type) {
		case int, string:
		case bool:
		}
		tw.Close() // MATCH /deferred tw.Close drops its error, though it writes the tar footer; check its error on the success path/
	}()
	return tw.Flush()
}

type tarArchive struct{ *tar.Writer }

// Not reported: the success path checks Close on the embedded writer that the deferred Close is promoted from.
func closeEmbeddedOnSuccessPath(w io.Writer) error {
	a := tarArchive{tar.NewWriter(w)}
	defer a.Close()
	return a.Writer.Close()
}

type tarHolder struct{ tw *tar.Writer }

// Reported: the checked Close is on a field of another variable that shadows the deferred receiver's root.
func closeShadowedField(a tarHolder, others []tarHolder) error {
	defer a.tw.Close() // MATCH /deferred a.tw.Close drops its error, though it writes the tar footer; check its error on the success path/
	for _, a := range others {
		if err := a.tw.Close(); err != nil {
			return err
		}
	}
	return nil
}

// Not reported: the success path checks Close through a function literal assigned to a variable.
func closeThroughLocalLit(w io.Writer) error {
	tw := tar.NewWriter(w)
	defer tw.Close()
	finish := func(t *tar.Writer) error { return t.Close() }
	return finish(tw)
}

// Not reported: the success path checks Close on both writers through one function literal.
func closeTwoThroughLocalLit(w1, w2 io.Writer) error {
	tw1 := tar.NewWriter(w1)
	tw2 := tar.NewWriter(w2)
	defer tw1.Close()
	defer tw2.Close()
	finish := func(t *tar.Writer) error { return t.Close() }
	if err := finish(tw1); err != nil {
		return err
	}
	return finish(tw2)
}

// Not reported: the literal the variable holds when it is called checks Close.
func closeThroughReassignedLit(w io.Writer) error {
	tw := tar.NewWriter(w)
	defer tw.Close()
	finish := func(*tar.Writer) error { return nil }
	finish = func(t *tar.Writer) error { return t.Close() }
	return finish(tw)
}

// The literal the variable holds when it is called does not check Close.
func closeThroughLitReassignedAway(w io.Writer) error {
	tw := tar.NewWriter(w)
	defer tw.Close() // MATCH /deferred tw.Close drops its error, though it writes the tar footer; check its error on the success path/
	finish := func(t *tar.Writer) error { return t.Close() }
	finish = func(*tar.Writer) error { return nil }
	return finish(tw)
}

// Reported: a deferred literal stored in a variable drops the error of its Close too.
func closeInDeferredLiteralVariable(w io.Writer) error {
	tw := tar.NewWriter(w)
	cleanup := func() {
		tw.Close() // MATCH /deferred tw.Close drops its error, though it writes the tar footer; check its error on the success path/
	}
	defer cleanup()
	return nil
}
