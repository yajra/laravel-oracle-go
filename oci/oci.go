// Package oci provides the godror (Oracle Client) driver for Laravel.
// Only applications importing this adapter need CGO and Oracle Client.
package oci

import (
	"bytes"
	"database/sql/driver"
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
	return godror.NewConnector(p), nil
}

// Clob and Blob create single-use input locators for large values.
func Clob(text string) godror.Lob { return godror.Lob{Reader: strings.NewReader(text), IsClob: true} }
func Blob(data []byte) godror.Lob { return godror.Lob{Reader: bytes.NewReader(data)} }
