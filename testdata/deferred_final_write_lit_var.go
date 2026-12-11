package fixtures

import (
	"archive/tar"
	"context"
	"io"
)

// Reported: the file's only deferred final write is in a literal stored in a variable.
func closeInDeferredLiteralVariable(w io.Writer) error {
	tw := tar.NewWriter(w)
	cleanup := func() {
		tw.Close() // MATCH /deferred tw.Close drops its error, though it writes the tar footer; check its error on the success path/
	}
	defer cleanup()
	return nil
}

// Not reported: cancel is not a literal.
func deferredCancel(ctx context.Context) error {
	_, cancel := context.WithCancel(ctx)
	defer cancel()
	return nil
}
