package db

import (
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
)

func TestIdleUploadQueueDoesNotNeedWriter(t *testing.T) {
	d, err := Open(filepath.Join(t.TempDir(), "queue.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	writer, err := d.sql.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer writer.Close()
	reader, err := d.sql.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err = reader.ExecContext(t.Context(), "PRAGMA busy_timeout=10"); err != nil {
		t.Fatal(err)
	}
	reader.Close()
	if _, err = writer.ExecContext(t.Context(), "BEGIN IMMEDIATE"); err != nil {
		t.Fatal(err)
	}
	defer writer.ExecContext(t.Context(), "ROLLBACK")
	if _, err = d.AcquireUploadForSources("srv", []string{"/media"}); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("idle poll under write load: %v", err)
	}
}
