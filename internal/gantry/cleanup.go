package gantry

import (
	"database/sql"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"os"
)

// Keep cleanup errors visible without including paths, provider details or
// credentials. Writers that commit data must check Close before publishing it.
func closeResource(resource io.Closer) {
	if err := resource.Close(); err != nil && !errors.Is(err, net.ErrClosed) {
		slog.Warn("resource close failed", "resource", fmt.Sprintf("%T", resource), "class", fmt.Sprintf("%T", err))
	}
}

// Always check Rows.Err after iterating. A Close failure while returning
// early is reported separately from the failed query or scan.
func closeRows(rows *sql.Rows) {
	if err := rows.Close(); err != nil {
		slog.Warn("closing database rows failed", "class", fmt.Sprintf("%T", err))
	}
}

func removeTemporaryFile(path string) {
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		slog.Warn("temporary file cleanup failed", "class", fmt.Sprintf("%T", err))
	}
}

func removeWorkingTree(path string) {
	if err := os.RemoveAll(path); err != nil {
		slog.Warn("temporary working tree cleanup failed", "class", fmt.Sprintf("%T", err))
	}
}
