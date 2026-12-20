package oracle

import (
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"testing"
)

func TestBlobReaderScan(t *testing.T) {
	var dst blobReader
	buf := []byte("body")
	if err := dst.Scan(buf); err != nil {
		t.Fatal(err)
	}
	buf[0] = 'X' // a driver may reuse the buffer on the next row
	data, err := io.ReadAll(dst.Reader)
	if err != nil || string(data) != "body" {
		t.Fatalf("stored bytes: %q, %v", data, err)
	}
	stream := strings.NewReader("stream")
	if err := dst.Scan(stream); err != nil || dst.Reader != stream {
		t.Fatalf("stream changed: %v", err)
	}
	if err := dst.Scan([]byte{}); err != nil || dst.Reader == nil {
		t.Fatalf("empty BLOB: %v", err)
	}
	if err := dst.Scan(nil); err != nil || dst.Reader != nil {
		t.Fatalf("NULL BLOB: %v", err)
	}
}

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
