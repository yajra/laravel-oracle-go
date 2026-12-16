// Package oci provides the godror (Oracle Client) driver for Laravel.
// Only applications importing this adapter need CGO and Oracle Client.
package oci

import (
	"bytes"
	"database/sql/driver"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/godror/godror"
	"go.yajrabox.com/oracle"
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
	return connector{godror.NewConnector(p)}, nil
}

// Clob and Blob create single-use input locators for large values.
func Clob(text string) godror.Lob { return godror.Lob{Reader: strings.NewReader(text), IsClob: true} }
func Blob(data []byte) godror.Lob { return godror.Lob{Reader: bytes.NewReader(data)} }

type connector struct{ driver.Connector }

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
func (connector) DecodeRow(row []driver.Value) error {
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
