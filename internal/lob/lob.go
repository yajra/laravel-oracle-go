// Package lob allows the optional OCI adapter to identify native LOB readers
// during SQL compilation without introducing a CGO dependency in the builder.
package lob

import "io"

// Unwrap is installed at package initialization by the godror adapter.
// A plain io.Reader is a binary stream.
var Unwrap = func(r io.Reader) (reader io.Reader, clob bool) { return r, false }
