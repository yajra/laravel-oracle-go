package oracle

import (
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"reflect"

	"go.yajrabox.com/oracle/internal/lob"
)

type lobInput struct {
	reader io.Reader
	clob   bool
}

func (lobInput) String() string   { return "[LOB]" }
func (lobInput) GoString() string { return "[LOB]" }

func nilReader(r io.Reader) bool {
	v := reflect.ValueOf(r)
	return r == nil || (v.Kind() == reflect.Pointer && v.IsNil())
}

func streamInput(r io.Reader) any {
	if nilReader(r) {
		return nil
	}
	reader, clob := lob.Unwrap(r)
	if nilReader(reader) {
		return nil
	}
	return lobInput{reader: reader, clob: clob}
}

type streamOffset struct {
	seeker io.Seeker
	offset int64
}

// database/sql can retry a statement on a new connection after ErrBadConn.
// Save offsets before the driver consumes the input, including native LOBs.
func streamOffsets(args []driver.NamedValue) []streamOffset {
	var offsets []streamOffset
	for _, arg := range args {
		if r, ok := arg.Value.(io.Reader); ok {
			input, ok := streamInput(r).(lobInput)
			if !ok {
				continue
			}
			var saved streamOffset
			if seeker, ok := input.reader.(io.Seeker); ok {
				if offset, err := seeker.Seek(0, io.SeekCurrent); err == nil {
					saved = streamOffset{seeker, offset}
				}
			}
			offsets = append(offsets, saved)
		}
	}
	return offsets
}

func restoreStreams(offsets []streamOffset, err error) error {
	if len(offsets) == 0 || !errors.Is(err, driver.ErrBadConn) {
		return err
	}
	for _, saved := range offsets {
		if saved.seeker != nil {
			if n, e := saved.seeker.Seek(saved.offset, io.SeekStart); e == nil && n == saved.offset {
				continue
			}
		}
		// Do not expose ErrBadConn to database/sql when replay would write
		// a truncated LOB. Keep the original driver message for diagnostics.
		return fmt.Errorf("oracle: cannot replay LOB stream: %v", err)
	}
	return err
}
