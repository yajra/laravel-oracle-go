package oracle

import (
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestReplayPreservesStreamOffset(t *testing.T) {
	r := strings.NewReader("prefix-payload")
	r.Seek(7, io.SeekStart)
	offsets := streamOffsets([]driver.NamedValue{{Value: 1}, {Value: r}})
	io.ReadAll(r)
	if err := restoreStreams(offsets, driver.ErrBadConn); !errors.Is(err, driver.ErrBadConn) {
		t.Fatal(err)
	}
	data, err := io.ReadAll(r)
	if err != nil || string(data) != "payload" {
		t.Fatalf("replay got %q: %v", data, err)
	}
	pipe := io.LimitReader(strings.NewReader("never replay"), 3)
	offsets = streamOffsets([]driver.NamedValue{{Value: pipe}})
	if err := restoreStreams(offsets, driver.ErrBadConn); err == nil || errors.Is(err, driver.ErrBadConn) {
		t.Fatal("non-seekable stream may be replayed")
	}
}
