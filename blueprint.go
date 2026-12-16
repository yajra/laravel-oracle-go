package oracle

import (
	"cmp"
	"errors"
	"fmt"
	"hash/crc32"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"go.laravel.com/db"
)

// Blueprint describes the columns and keys of one table. The entire
// blueprint is compiled before the first implicitly committing DDL runs.
type Blueprint struct {
	cfg       Config
	name      string
	columns   []*Column
	keys      []*Key
	comment   string
	temporary bool
	err       error
}

// Column contains the modifiers applied to a column in a Blueprint.
type Column struct {
	name, datatype                                                     string
	nullable, invisible, identity, always, onNull, auto, json, spatial bool
	srid, start, step                                                  int
	def, comment, collation, virtual, clock                            string
	allowed                                                            []string
}

func (b *Blueprint) fail(err error) {
	if b.err == nil {
		b.err = err
	}
}
func (b *Blueprint) Temporary()          { b.temporary = true }
func (b *Blueprint) Comment(text string) { b.comment = text }

// RawColumn accepts a trusted type declaration. Prefer the typed helpers.
func (b *Blueprint) RawColumn(name, definition string) *Column {
	if name == "" || name == "*" || strings.TrimSpace(definition) == "" {
		b.fail(errors.New("oracle: column needs a name and type"))
	}
	for _, col := range b.columns {
		if strings.EqualFold(name, col.name) {
			b.fail(fmt.Errorf("oracle: duplicate column %q", name))
		}
	}
	c := &Column{name: name, datatype: definition}
	b.columns = append(b.columns, c)
	return c
}
func (b *Blueprint) ID(name ...string) *Column {
	id := "id"
	if len(name) > 0 {
		id = name[0]
	}
	if len(name) > 1 {
		b.fail(errors.New("oracle: only one column name per ID"))
	}
	c := b.BigInteger(id)
	if level(b.cfg.ServerVersion) >= 1200 {
		c.GeneratedAs().OnNull()
	} else {
		c.auto = true
	}
	b.Primary("", id)
	return c
}
func (b *Blueprint) Increments(name string) *Column {
	c := b.Integer(name)
	c.auto = true
	b.Primary("", name)
	return c
}
func (b *Blueprint) sized(name, typ string, length int) *Column {
	if length < 1 {
		b.fail(errors.New("oracle: column length must be positive"))
	}
	return b.RawColumn(name, fmt.Sprintf("%s(%d)", typ, length))
}
func (b *Blueprint) String(name string, length int) *Column { return b.sized(name, "varchar2", length) }
func (b *Blueprint) Char(name string, length int) *Column   { return b.sized(name, "char", length) }
func (b *Blueprint) NVarchar2(name string, length int) *Column {
	return b.sized(name, "nvarchar2", length)
}
func (b *Blueprint) Text(name string) *Column          { return b.RawColumn(name, "clob") }
func (b *Blueprint) Binary(name string) *Column        { return b.RawColumn(name, "blob") }
func (b *Blueprint) UUID(name string) *Column          { return b.Char(name, 36) }
func (b *Blueprint) ULID(name string) *Column          { return b.Char(name, 26) }
func (b *Blueprint) IPAddress(name string) *Column     { return b.RawColumn(name, "varchar(45)") }
func (b *Blueprint) MACAddress(name string) *Column    { return b.RawColumn(name, "varchar(17)") }
func (b *Blueprint) Integer(name string) *Column       { return b.RawColumn(name, "number(10,0)") }
func (b *Blueprint) BigInteger(name string) *Column    { return b.RawColumn(name, "number(19,0)") }
func (b *Blueprint) MediumInteger(name string) *Column { return b.RawColumn(name, "number(7,0)") }
func (b *Blueprint) SmallInteger(name string) *Column  { return b.RawColumn(name, "number(5,0)") }
func (b *Blueprint) TinyInteger(name string) *Column   { return b.RawColumn(name, "number(3,0)") }
func (b *Blueprint) Boolean(name string) *Column       { return b.Char(name, 1) }
func (b *Blueprint) Decimal(name string, total, places int) *Column {
	if total < 1 || total > 38 || places < -84 || places > 127 {
		b.fail(errors.New("oracle: invalid decimal precision or scale"))
	}
	return b.RawColumn(name, fmt.Sprintf("number(%d, %d)", total, places))
}
func (b *Blueprint) Float(name string, precision int) *Column {
	return b.sized(name, "float", cmp.Or(precision, 126))
}
func (b *Blueprint) Double(name string) *Column { return b.Float(name, 126) }
func (b *Blueprint) Real(name string) *Column   { return b.RawColumn(name, "binary_float") }
func (b *Blueprint) Enum(name string, values ...string) *Column {
	n := 0
	for _, v := range values {
		n = max(n, len(v))
	}
	c := b.String(name, n)
	c.allowed = slices.Clone(values)
	return c
}
func (b *Blueprint) Year(name string) *Column {
	c := b.Integer(name)
	c.clock = "EXTRACT(YEAR FROM CURRENT_DATE)"
	return c
}
func (b *Blueprint) Date(name string) *Column {
	c := b.RawColumn(name, "date")
	c.clock = "CURRENT_DATE"
	return c
}
func (b *Blueprint) DateTime(name string) *Column {
	c := b.RawColumn(name, "date")
	c.clock = "CURRENT_TIMESTAMP"
	return c
}
func (b *Blueprint) Time(name string) *Column { return b.RawColumn(name, "date") }
func (b *Blueprint) Timestamp(name string, precision int) *Column {
	if precision < 0 || precision > 9 {
		b.fail(errors.New("oracle: timestamp precision must be between 0 and 9"))
	}
	c := b.RawColumn(name, fmt.Sprintf("timestamp(%d)", precision))
	c.clock = "CURRENT_TIMESTAMP"
	return c
}
func (b *Blueprint) TimestampTZ(name string, precision int) *Column {
	c := b.Timestamp(name, precision)
	c.datatype += " with time zone"
	return c
}
func (b *Blueprint) Timestamps() {
	b.Timestamp("created_at", 0).Nullable()
	b.Timestamp("updated_at", 0).Nullable()
}
func (b *Blueprint) SoftDeletes() { b.Timestamp("deleted_at", 0).Nullable() }
func (b *Blueprint) JSON(name string) *Column {
	typ := "clob"
	if level(b.cfg.ServerVersion) >= 2100 {
		typ = "json"
	}
	c := b.RawColumn(name, typ)
	c.json = true
	return c
}

// Geometry registers Cartesian bounds for SRID 0. A geodetic SRID selects
// longitude and latitude bounds from the connected database.
func (b *Blueprint) Geometry(name string, srid int) *Column {
	c := b.RawColumn(name, "mdsys.sdo_geometry")
	c.spatial, c.srid = true, srid
	return c
}
func (b *Blueprint) Geography(name string) *Column { return b.Geometry(name, 4326) }
func (b *Blueprint) Vector(name string, dimensions int) *Column {
	if level(b.cfg.ServerVersion) < 2300 {
		b.fail(errors.New("oracle: vectors require 23ai or newer"))
	}
	if dimensions == 0 {
		return b.RawColumn(name, "vector")
	}
	return b.sized(name, "vector", dimensions)
}
func (c *Column) Nullable() *Column                   { c.nullable = true; return c }
func (c *Column) Invisible() *Column                  { c.invisible = true; return c }
func (c *Column) Collation(name string) *Column       { c.collation = name; return c }
func (c *Column) Comment(text string) *Column         { c.comment = text; return c }
func (c *Column) VirtualAs(expression string) *Column { c.virtual = expression; return c }
func (c *Column) GeneratedAs() *Column                { c.identity = true; return c }
func (c *Column) Always() *Column                     { c.always = true; c.onNull = false; return c }
func (c *Column) OnNull() *Column                     { c.onNull = true; c.always = false; return c }
func (c *Column) StartingValue(n int) *Column         { c.start = n; return c }
func (c *Column) IncrementBy(n int) *Column           { c.step = n; return c }
func (c *Column) UseCurrent() *Column                 { c.def = cmp.Or(c.clock, "CURRENT_TIMESTAMP"); return c }
func (c *Column) Default(v any) *Column {
	switch x := v.(type) {
	case db.Expr:
		c.def = x.SQL
	case bool:
		c.def = literal(strconv.Itoa(boolInt(x)))
	case nil:
		c.def = "null"
	default:
		c.def = literal(fmt.Sprint(x))
	}
	return c
}

func (c *Column) sql(version int) (string, error) {
	name := quote(c.name)
	sql := name + " " + c.datatype
	if c.collation != "" {
		if version < 1202 {
			return "", errors.New("oracle: collation requires 12cR2 or newer")
		}
		sql += " collate " + quote(c.collation)
	}
	if c.invisible {
		if version < 1200 {
			return "", errors.New("oracle: invisible columns require 12c or newer")
		}
		sql += " invisible"
	}
	if c.identity {
		if version < 1200 {
			return "", errors.New("oracle: identities require 12c or newer")
		}
		if c.def != "" || c.auto || c.virtual != "" || c.nullable {
			return "", errors.New("oracle: incompatible identity modifiers")
		}
		generation := "by default"
		if c.always {
			generation = "always"
		} else if c.onNull {
			generation += " on null"
		}
		sql += " generated " + generation + " as identity"
		var opts []string
		if c.start != 0 {
			opts = append(opts, "start with "+strconv.Itoa(c.start))
		}
		if c.step != 0 {
			opts = append(opts, "increment by "+strconv.Itoa(c.step))
		}
		if len(opts) > 0 {
			sql += " (" + strings.Join(opts, " ") + ")"
		}
		return sql, nil
	}
	if c.virtual != "" {
		sql += " generated always as (" + c.virtual + ") virtual"
	}
	if c.def != "" {
		sql += " default " + c.def
	}
	if c.nullable {
		sql += " null"
	} else {
		sql += " not null"
	}
	if len(c.allowed) > 0 {
		var vals []string
		for _, v := range c.allowed {
			vals = append(vals, literal(v))
		}
		sql += " check (" + name + " in (" + strings.Join(vals, ", ") + "))"
	}
	if c.json && version >= 1200 && version < 2100 {
		sql += " check (" + name + " is json)"
	}
	return sql, nil
}

// Key describes a table constraint or index. An empty name is generated.
type Key struct {
	kind, name, reference, onDelete        string
	columns, foreign                       []string
	online, deferrable, deferred, notValid bool
}

func (k *Key) Online() *Key          { k.online = true; return k }
func (k *Key) CascadeOnDelete() *Key { k.onDelete = "cascade"; return k }
func (k *Key) NullOnDelete() *Key    { k.onDelete = "set null"; return k }
func (k *Key) Deferrable(initiallyDeferred bool) *Key {
	k.deferrable = true
	k.deferred = initiallyDeferred
	return k
}
func (k *Key) NotValid() *Key { k.notValid = true; return k }

func (b *Blueprint) key(kind, name string, cols ...string) *Key {
	if len(cols) == 0 {
		b.fail(errors.New("oracle: index or constraint needs columns"))
	}
	if name == "" {
		name = b.cfg.keyName(b.name, kind, cols)
	}
	for _, k := range b.keys {
		if strings.EqualFold(k.name, name) || (kind == "primary" && k.kind == kind) {
			b.fail(fmt.Errorf("oracle: duplicate key %q", name))
		}
	}
	k := &Key{kind: kind, name: name, columns: slices.Clone(cols)}
	b.keys = append(b.keys, k)
	return k
}
func (b *Blueprint) Primary(name string, cols ...string) *Key { return b.key("primary", name, cols...) }
func (b *Blueprint) Unique(name string, cols ...string) *Key  { return b.key("unique", name, cols...) }
func (b *Blueprint) Index(name string, cols ...string) *Key   { return b.key("index", name, cols...) }
func (b *Blueprint) FullText(name string, cols ...string) *Key {
	return b.key("fulltext", name, cols...)
}
func (b *Blueprint) SpatialIndex(name, column string) *Key {
	return b.key("spatialindex", name, column)
}
func (b *Blueprint) VectorIndex(name, column string) *Key {
	if level(b.cfg.ServerVersion) < 2300 {
		b.fail(errors.New("oracle: vector indexes require 23ai or newer"))
	}
	return b.key("vectorindex", name, column)
}
func (b *Blueprint) Foreign(name, column, table, ref string) *Key {
	return b.ForeignKey(name, []string{column}, table, []string{ref})
}
func (b *Blueprint) ForeignKey(name string, columns []string, table string, refs []string) *Key {
	if len(columns) != len(refs) || table == "" {
		b.fail(errors.New("oracle: missing foreign key target or mismatched column counts"))
	}
	k := b.key("foreign", name, columns...)
	k.reference, k.foreign = b.cfg.tableName(table), slices.Clone(refs)
	return k
}

func (k *Key) constraint() string {
	kind := k.kind
	if kind != "unique" {
		kind += " key"
	}
	sql := "constraint " + quote(k.name) + " " + kind + " ( " + quoted(k.columns) + " )"
	if k.kind == "foreign" {
		sql += " references " + k.reference + " ( " + quoted(k.foreign) + " )"
		if k.onDelete != "" {
			sql += " on delete " + k.onDelete
		}
	}
	if k.deferrable {
		sql += " deferrable initially "
		if k.deferred {
			sql += "deferred"
		} else {
			sql += "immediate"
		}
	}
	if k.notValid {
		sql += " enable novalidate"
	}
	return sql
}

// keyName shortens each component as OracleBlueprint does. Use a stable
// suffix for composite names, instead of PHP's time-dependent suffix.
func (c Config) keyName(table, kind string, columns []string) string {
	short := map[string]string{"primary": "pk", "foreign": "fk", "unique": "uk"}
	full := strings.NewReplacer("-", "_", ".", "_", " ", "_").Replace(c.Prefix + table + "_" + strings.Join(columns, "_") + "_" + cmp.Or(short[kind], kind))
	limit := cmp.Or(c.MaxNameLen, 30)
	if len(columns) > 2 {
		full = truncate(table, 9) + "_comp_" + fmt.Sprintf("%08x", crc32.ChecksumIEEE([]byte(full)))
	}
	for len(full) > limit {
		parts := strings.Split(full, "_")
		for i, p := range parts {
			if len(p) > 2 {
				_, size := utf8.DecodeLastRuneInString(p)
				parts[i] = p[:len(p)-size]
			}
		}
		next := strings.Join(parts, "_")
		if full == next {
			return truncate(full, limit)
		}
		full = next
	}
	return full
}

func truncate(name string, limit int) string {
	if limit <= 0 {
		return ""
	}
	if len(name) <= limit {
		return name
	}
	for !utf8.RuneStart(name[limit]) {
		limit--
	}
	return name[:limit]
}
