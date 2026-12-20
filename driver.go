package oracle

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"net"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"go.laravel.com/db"
)

// Dialect is deliberately distinct from the four built-in dialects in
// Laravel v0.3. Use the Oracle builder for grammar-specific operations.
const Dialect db.Dialect = 0x4f52

// Connector creates a lazy database/sql connector for a validated Config.
type Connector func(Config) (driver.Connector, error)

type oracleDriver struct{ connector Connector }

// NewDriver adapts an Oracle connector to Laravel's driver interface.
func NewDriver(factory Connector) db.Driver { return oracleDriver{factory} }
func (oracleDriver) Schemes() []string      { return []string{"oracle"} }

func (d oracleDriver) Open(cfg db.Config) (*sql.DB, db.Dialect, error) {
	c, err := ParseURL(cfg.URL)
	if err != nil {
		return nil, 0, err
	}
	if _, err = c.DSN(); err != nil {
		return nil, 0, err
	}
	session, err := c.SessionSQL()
	if err != nil {
		return nil, 0, err
	}
	if d.connector == nil {
		return nil, 0, errors.New("oracle: missing connector")
	}
	base, err := d.connector(c)
	if err != nil {
		return nil, 0, err
	}
	if base == nil {
		return nil, 0, errors.New("oracle: nil connector")
	}
	init := slices.Clone(cfg.Init)
	if session != "" {
		init = append([]string{session}, init...)
	}
	pool := sql.OpenDB(connector{base, init})
	cfg.Apply(pool)
	return pool, Dialect, nil
}

// ErrorCode reads Oracle's numeric error through database/sql and Laravel wrappers.
func ErrorCode(err error) int {
	var coded interface{ Code() int }
	if errors.As(err, &coded) {
		return coded.Code()
	}
	return 0
}

func (oracleDriver) Code(err error) string {
	if n := ErrorCode(err); n != 0 {
		return fmt.Sprintf("ORA-%05d", n)
	}
	return ""
}
func (oracleDriver) Failure(err error) db.Failure {
	switch ErrorCode(err) {
	case 1:
		return db.UniqueViolation
	case 2291, 2292:
		return db.ForeignKeyViolation
	case 60, 8177:
		return db.Deadlock
	case 54, 30006, 2049:
		return db.LockTimeout
	case 12505, 12514:
		return db.MissingDatabase
	case 1017, 12154, 12170, 12541, 12545, 28000, 28001:
		return db.ConnectionFailure
	case 1400, 1438, 1722, 1841, 1843, 1861, 12899:
		return db.InvalidValue
	case 2290:
		return db.CheckViolation
	case 28, 1012, 1089, 3113, 3114, 3135, 12537, 12547, 12570, 12571, 25408:
		return db.LostConnection
	}
	if errors.Is(err, driver.ErrBadConn) || errors.Is(err, io.ErrUnexpectedEOF) {
		return db.LostConnection
	}
	var ne *net.OpError
	if errors.As(err, &ne) {
		return db.ConnectionFailure
	}
	return db.OtherFailure
}

type connector struct {
	driver.Connector
	init []string
}

func (c connector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	adapter, _ := c.Connector.(rowAdapter)
	w := &connection{Conn: conn, adapter: adapter}
	// godror supports ConnPrepareContext but not ExecerContext. Prepare
	// explicitly so Init works for both kinds of connector.
	for i, query := range c.init {
		if strings.TrimSpace(query) == "" {
			continue
		}
		stmt, err := w.PrepareContext(ctx, query)
		if err == nil {
			_, err = stmt.(driver.StmtExecContext).ExecContext(ctx, nil)
			err = errors.Join(err, stmt.Close())
		}
		if err != nil {
			_ = w.Close()
			return nil, fmt.Errorf("oracle: session initialization %d: %w", i+1, err)
		}
	}
	return w, nil
}

// A connector can opt in to preserving database values when its native
// driver collapses NULL and zero-length LOBs. Custom connectors without
// this interface keep their own database/sql conversions.
type rowAdapter interface {
	PrepareRows(driver.NamedValueChecker) error
	DecodeRow([]driver.Value) error
}

type connection struct {
	driver.Conn
	adapter rowAdapter
}

func (c *connection) Ping(ctx context.Context) error {
	if p, ok := c.Conn.(driver.Pinger); ok {
		return p.Ping(ctx)
	}
	return ctx.Err()
}
func (c *connection) ResetSession(ctx context.Context) error {
	if r, ok := c.Conn.(driver.SessionResetter); ok {
		return r.ResetSession(ctx)
	}
	return ctx.Err()
}
func (c *connection) IsValid() bool {
	if v, ok := c.Conn.(driver.Validator); ok {
		return v.IsValid()
	}
	return true
}
func (c *connection) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	if tx, ok := c.Conn.(driver.ConnBeginTx); ok {
		return tx.BeginTx(ctx, opts)
	}
	if opts.ReadOnly || opts.Isolation != 0 {
		return nil, errors.New("oracle: unsupported transaction options")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return c.Conn.Begin()
}

var releaseSavepoint = regexp.MustCompile("^release savepoint laravel_[0-9]+$")

func (c *connection) Prepare(query string) (driver.Stmt, error) {
	return c.PrepareContext(context.Background(), query)
}
func (c *connection) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	// Oracle reuses the name on the next SAVEPOINT. There is no RELEASE
	// command. Only translate Laravel's own exact nested-transaction marker.
	if releaseSavepoint.MatchString(query) {
		query = "begin null; end;"
	}
	query = Rebind(query)
	var st driver.Stmt
	var err error
	if p, ok := c.Conn.(driver.ConnPrepareContext); ok {
		st, err = p.PrepareContext(ctx, query)
	} else {
		st, err = c.Conn.Prepare(query)
	}
	if err != nil {
		return nil, err
	}
	return &statement{Stmt: st, conn: c.Conn, adapter: c.adapter}, nil
}

type statement struct {
	driver.Stmt
	conn    driver.Conn
	adapter rowAdapter
}

func (s *statement) CheckNamedValue(v *driver.NamedValue) error {
	if r, ok := v.Value.(io.Reader); ok && s.adapter != nil {
		v.Value = streamInput(r)
	}
	if lob, ok := v.Value.(lobInput); ok {
		binder, ok := s.adapter.(interface{ BindLOB(io.Reader, bool) any })
		if !ok {
			return errors.New("oracle: connector does not support LOB bindings")
		}
		v.Value = binder.BindLOB(lob.reader, lob.clob)
	}
	if checker, ok := s.Stmt.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(v)
	}
	if checker, ok := s.conn.(driver.NamedValueChecker); ok {
		return checker.CheckNamedValue(v)
	}
	return driver.ErrSkip
}
func positional(args []driver.NamedValue) ([]driver.Value, error) {
	values := make([]driver.Value, len(args))
	for i, arg := range args {
		if arg.Name != "" {
			return nil, errors.New("oracle: connector does not support named parameters")
		}
		values[i] = arg.Value
	}
	return values, nil
}
func (s *statement) ExecContext(ctx context.Context, args []driver.NamedValue) (result driver.Result, err error) {
	offsets := streamOffsets(args)
	defer func() { err = restoreStreams(offsets, err) }()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if st, ok := s.Stmt.(driver.StmtExecContext); ok {
		// Stored procedures can return a SYS_REFCURSOR rather than a
		// regular result set. Its rows need the same conversions.
		var cursors []*driver.Rows
		if s.adapter != nil {
			for _, arg := range args {
				if out, ok := arg.Value.(sql.Out); ok {
					if dest, ok := out.Dest.(*driver.Rows); ok && dest != nil {
						cursors = append(cursors, dest)
					}
				}
			}
		}
		if len(cursors) == 0 {
			return st.ExecContext(ctx, args)
		}
		if err := s.adapter.PrepareRows(s); err != nil {
			return nil, err
		}
		res, err := st.ExecContext(ctx, args)
		if err == nil {
			for _, dest := range cursors {
				if *dest != nil {
					*dest = &lowerRows{Rows: *dest, adapter: s.adapter}
				}
			}
		}
		return res, err
	}
	values, err := positional(args)
	if err != nil {
		return nil, err
	}
	return s.Exec(values)
}
func (s *statement) QueryContext(ctx context.Context, args []driver.NamedValue) (result driver.Rows, err error) {
	offsets := streamOffsets(args)
	defer func() { err = restoreStreams(offsets, err) }()
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if s.adapter != nil {
		if err := s.adapter.PrepareRows(s); err != nil {
			return nil, err
		}
	}
	var rows driver.Rows
	if st, ok := s.Stmt.(driver.StmtQueryContext); ok {
		rows, err = st.QueryContext(ctx, args)
	} else {
		values, e := positional(args)
		if e != nil {
			return nil, e
		}
		rows, err = s.Stmt.Query(values)
	}
	if err != nil {
		return nil, err
	}
	r := &lowerRows{Rows: rows, adapter: s.adapter}
	if helper, _ := ctx.Value(helperKey{}).(helperColumn); helper != noHelper {
		r.scratch = make([]driver.Value, len(rows.Columns()))
		if helper == firstRowNumber {
			r.start = 1
		}
	}
	return r, nil
}

// PHP uses PDO::CASE_LOWER and Laravel's Go struct scanner matches labels
// exactly. Keep driver metadata and multiple result sets available.
type lowerRows struct {
	driver.Rows
	adapter rowAdapter
	scratch []driver.Value
	start   int
}

func (r *lowerRows) Next(dst []driver.Value) error {
	row := dst
	if r.scratch != nil {
		row = r.scratch
	}
	if err := r.Rows.Next(row); err != nil {
		return err
	}
	if r.scratch != nil {
		copy(dst, row[r.start:])
	}
	if r.adapter != nil {
		return r.adapter.DecodeRow(dst)
	}
	return nil
}

func (r *lowerRows) Columns() []string {
	cols := r.Rows.Columns()
	if r.scratch != nil {
		cols = cols[r.start : r.start+len(cols)-1]
	}
	cols = slices.Clone(cols)
	for i, col := range cols {
		cols[i] = strings.ToLower(col)
	}
	return cols
}
func (r *lowerRows) ColumnTypeDatabaseTypeName(i int) string {
	if x, ok := r.Rows.(driver.RowsColumnTypeDatabaseTypeName); ok {
		return x.ColumnTypeDatabaseTypeName(i + r.start)
	}
	return ""
}
func (r *lowerRows) ColumnTypeScanType(i int) reflect.Type {
	if x, ok := r.Rows.(driver.RowsColumnTypeScanType); ok {
		return x.ColumnTypeScanType(i + r.start)
	}
	return reflect.TypeFor[any]()
}
func (r *lowerRows) ColumnTypeLength(i int) (int64, bool) {
	if x, ok := r.Rows.(driver.RowsColumnTypeLength); ok {
		return x.ColumnTypeLength(i + r.start)
	}
	return 0, false
}
func (r *lowerRows) ColumnTypeNullable(i int) (bool, bool) {
	if x, ok := r.Rows.(driver.RowsColumnTypeNullable); ok {
		return x.ColumnTypeNullable(i + r.start)
	}
	return false, false
}
func (r *lowerRows) ColumnTypePrecisionScale(i int) (int64, int64, bool) {
	if x, ok := r.Rows.(driver.RowsColumnTypePrecisionScale); ok {
		return x.ColumnTypePrecisionScale(i + r.start)
	}
	return 0, 0, false
}
func (r *lowerRows) HasNextResultSet() bool {
	x, ok := r.Rows.(driver.RowsNextResultSet)
	return ok && x.HasNextResultSet()
}
func (r *lowerRows) NextResultSet() error {
	if x, ok := r.Rows.(driver.RowsNextResultSet); ok {
		return x.NextResultSet()
	}
	return io.EOF
}

// Rebind converts Laravel placeholders to Oracle positional binds. It skips
// string literals, quoted identifiers, alternative quotes, hints and comments.
func Rebind(query string) string {
	if !strings.Contains(query, "?") {
		return query
	}
	var b strings.Builder
	n, mark := 0, 0
	for i := 0; i < len(query); i++ {
		switch ch := query[i]; {
		case ch == '?':
			b.WriteString(query[mark:i])
			n++
			b.WriteByte(':')
			b.WriteString(strconv.Itoa(n))
			mark = i + 1
		case ch == '\'' || ch == '"':
			for i++; i < len(query); i++ {
				if query[i] == ch {
					if i+1 < len(query) && query[i+1] == ch {
						i++
						continue
					}
					break
				}
			}
		case (ch == 'q' || ch == 'Q') && i+2 < len(query) && query[i+1] == '\'':
			end := query[i+2]
			switch end {
			case '[':
				end = ']'
			case '{':
				end = '}'
			case '(':
				end = ')'
			case '<':
				end = '>'
			}
			i += 3
			for ; i+1 < len(query); i++ {
				if query[i] == end && query[i+1] == '\'' {
					i++
					break
				}
			}
		case ch == '-' && i+1 < len(query) && query[i+1] == '-':
			for ; i < len(query) && query[i] != '\n' && query[i] != '\r'; i++ {
			}
		case ch == '/' && i+1 < len(query) && query[i+1] == '*':
			j := strings.Index(query[i+2:], "*/")
			if j < 0 {
				i = len(query)
			} else {
				i += j + 3
			}
		}
	}
	if n == 0 {
		return query
	}
	b.WriteString(query[mark:])
	return b.String()
}
