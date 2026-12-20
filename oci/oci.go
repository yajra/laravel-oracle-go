// Package oci provides the godror (Oracle Client) driver for Laravel.
// Only applications importing this adapter need CGO and Oracle Client.
package oci

import (
	"bytes"
	"database/sql/driver"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	"github.com/godror/godror"
	"go.yajrabox.com/oracle"
	"go.yajrabox.com/oracle/internal/lob"
)

// Driver opens oracle:// connections in laravel.Options.Drivers.
var Driver = oracle.NewDriver(Connect)

// Connect creates a lazy, standalone Oracle Client connector. Laravel owns
// the only pool and initializes each physical session.
func Connect(c oracle.Config) (driver.Connector, error) {
	dsn, err := c.DSN()
	if err != nil {
		return nil, err
	}
	var p godror.ConnectionParams
	p.Username = c.Username
	p.Password = godror.NewPassword(c.Password)
	p.ConnectString = dsn
	p.LibDir = c.LibDir
	p.Timezone = time.UTC
	p.Charset = c.Charset
	p.StandaloneConnection = godror.Bool(true)
	p.ExternalAuth = godror.Bool(c.ExternalAuth)
	if c.ExternalAuth {
		p.Username = ""
		p.Password = godror.NewPassword("")
	}
	return connector{godror.NewConnector(p), c.BlobAsStream}, nil
}

// Clob and Blob create single-use input locators for large values.
func Clob(text string) godror.Lob { return godror.Lob{Reader: strings.NewReader(text), IsClob: true} }
func Blob(data []byte) godror.Lob { return godror.Lob{Reader: bytes.NewReader(data)} }

func init() {
	lob.Unwrap = func(r io.Reader) (io.Reader, bool) {
		switch v := r.(type) {
		case godror.Lob:
			return v.Reader, v.IsClob
		case *godror.Lob:
			return v.Reader, v.IsClob
		}
		return r, false
	}
}

type connector struct {
	driver.Connector
	stream bool
}

func (connector) BindLOB(reader io.Reader, clob bool) any {
	return godror.Lob{Reader: reader, IsClob: clob}
}

// Request locators before each execution. The default LONG conversion loses
// the difference between an empty LOB and SQL NULL. Fetch NUMBER as decimal
// text so maps and JSON responses retain precision, even beyond int64.
func (connector) PrepareRows(checker driver.NamedValueChecker) error {
	for _, option := range []godror.Option{godror.LobAsReader(), godror.NumberAsString(), godror.JSONAsString()} {
		err := checker.CheckNamedValue(&driver.NamedValue{Value: option})
		if !errors.Is(err, driver.ErrRemoveArgument) {
			if err != nil {
				return err
			}
			return errors.New("oracle: expected godror to consume its statement option")
		}
	}
	return nil
}

// DecodeRow runs while the statement still owns all locators. VARCHAR2
// cannot contain a distinct empty string in Oracle. An empty CLOB can.
func (c connector) DecodeRow(row []driver.Value) (err error) {
	if c.stream {
		// A partially decoded row never reaches the caller.
		defer func() {
			if err != nil {
				for _, value := range row {
					if stream, ok := value.(*blobStream); ok {
						stream.Close()
					}
				}
			}
		}()
	}
	for i, value := range row {
		switch v := value.(type) {
		case string:
			if v == "" {
				row[i] = nil
			}
		case *godror.Lob:
			// EMPTY_CLOB() and EMPTY_BLOB() can return zero-length locators
			// without a readable chunk. ErrCLOB means Size counted characters.
			size, err := v.Size()
			if err != nil && !errors.Is(err, godror.ErrCLOB) {
				return err
			}
			if c.stream && !v.IsClob {
				stream, err := copyBlob(v, size)
				if err != nil {
					return err
				}
				row[i] = stream
				continue
			}
			if size == 0 {
				if v.IsClob {
					row[i] = ""
				} else {
					row[i] = []byte{}
				}
				continue
			}
			if v.IsClob {
				var text strings.Builder
				if _, err := v.WriteTo(&text); err != nil {
					return err
				}
				row[i] = text.String()
			} else {
				data, err := io.ReadAll(v)
				if err != nil {
					return err
				}
				row[i] = data
			}
		}
	}
	return nil
}

type blobStream struct {
	io.ReadSeekCloser
	path string
}

func (s *blobStream) Close() error {
	err := s.ReadSeekCloser.Close()
	if s.path != "" {
		err = errors.Join(err, os.Remove(s.path))
		s.path = ""
	}
	return err
}

// godror locators expire on the next row or statement close. Spool a
// seekable copy before handing it to database/sql, keeping memory bounded.
func copyBlob(r io.Reader, size int64) (io.ReadSeekCloser, error) {
	f, err := os.CreateTemp("", "oracle-blob-*")
	if err != nil {
		return nil, err
	}
	stream := &blobStream{ReadSeekCloser: f}
	if os.Remove(f.Name()) != nil {
		// Some filesystems cannot unlink an open file.
		stream.path = f.Name()
	}
	if size > 0 {
		_, err = io.CopyN(f, r, size)
	}
	if err == nil {
		_, err = f.Seek(0, io.SeekStart)
	}
	if err != nil {
		stream.Close()
		return nil, err
	}
	return stream, nil
}
