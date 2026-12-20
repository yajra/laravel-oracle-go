package oracle

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	"go.laravel.com/date"
	"go.laravel.com/db"
	"go.laravel.com/event"
	"go.laravel.com/model"
	"go.laravel.com/str"
)

// Model maps a Laravel model struct to an Oracle table. Its zero value uses
// TableName or Laravel's plural table name. The ID field can use a db tag to
// name a different primary key. Use the application or request context.
type Model[T any] struct {
	Table string
	// Sequence supplies missing numeric IDs. Leave empty for an identity,
	// trigger, explicit key or a string ID tagged db:",uuid" or db:",ulid".
	Sequence string
}

type modelMapping struct {
	q      Query
	key    db.Field
	fields []db.Field
	typ    reflect.Type
}

func (m Model[T]) tableKey() (string, db.Field, error) {
	t := reflect.TypeFor[T]()
	key, err := model.KeyField(t)
	if err != nil {
		return "", db.Field{}, err
	}
	name := m.Table
	if name == "" {
		if named, ok := any(new(T)).(interface{ TableName() string }); ok {
			name = named.TableName()
		} else {
			name = db.TableName(t.Name())
		}
	}
	if strings.TrimSpace(name) == "" {
		return "", db.Field{}, errors.New("oracle: missing table name")
	}
	for _, f := range db.Fields(t) {
		if f.Column != "" && slices.Equal(f.Index, key.Index) {
			return name, f, nil
		}
	}
	return "", db.Field{}, errors.New("oracle: a model needs a mapped ID field")
}

// QualifiedKeyName returns the logical name for Select, Where or OrderBy.
// As in Laravel OCI8, users@remote has the qualified key users.id@remote.
func (m Model[T]) QualifiedKeyName() (string, error) {
	name, key, err := m.tableKey()
	if err != nil {
		return "", err
	}
	table, as := tableAlias(name)
	if as != "" {
		return as + "." + key.Column, nil
	}
	base, suffix := splitLink(table)
	return base + "." + key.Column + suffix, nil
}

func (m Model[T]) mapping(ctx context.Context) (modelMapping, error) {
	name, key, err := m.tableKey()
	if err != nil {
		return modelMapping{}, err
	}
	t := reflect.TypeFor[T]()
	mapping := modelMapping{q: From(ctx).Table(name), key: key, typ: t, fields: db.Fields(t)}
	for _, f := range mapping.fields {
		mapping.q = mapping.q.AddSelect(f.Column)
	}
	return mapping, mapping.q.err
}

// Query selects the model's mapped columns, including invisible columns.
func (m Model[T]) Query(ctx context.Context) Query {
	s, err := m.mapping(ctx)
	s.q.fail(err)
	return s.q
}

func (m Model[T]) Find(ctx context.Context, id any) (T, error) {
	s, err := m.mapping(ctx)
	if err != nil {
		var zero T
		return zero, err
	}
	return s.q.WhereEq(s.key.Column, id).First[T](ctx)
}

// NextValue uses the configured sequence or the conventional table_key_seq.
func (m Model[T]) NextValue(ctx context.Context) (int64, error) {
	s, err := m.mapping(ctx)
	if err != nil {
		return 0, err
	}
	if m.Sequence != "" {
		return From(ctx).Schema().NextValue(ctx, m.Sequence)
	}
	conn, err := database(ctx)
	if err != nil {
		return 0, err
	}
	seq := s.q.cfg.serialObject(s.q.table, s.key.Column, "seq")
	return conn.Writer().SelectOne[int64](ctx, "select "+seq+".nextval from dual")
}

// Create runs a Creating hook, inserts one row, reloads generated values on
// the writer and dispatches model.Created within the same transaction.
func (m Model[T]) Create(ctx context.Context, dst *T) error {
	if dst == nil {
		return errors.New("oracle: missing model")
	}
	s, err := m.mapping(ctx)
	if err != nil {
		return err
	}
	if _, err := database(ctx); err != nil {
		return err
	}
	stored, err := db.TransactionValue(ctx, func(tx context.Context) (T, error) {
		record := *dst
		var zero T
		if hook, ok := any(&record).(model.CreatingHook); ok {
			if err := hook.Creating(tx); err != nil {
				return zero, err
			}
		}
		values := s.values(tx, reflect.ValueOf(record), true)
		id, provided := values[s.key.Column]
		if !provided {
			opts := s.options(s.key)
			switch {
			case slices.Contains(opts, "uuid"):
				id = str.UUID7()
			case slices.Contains(opts, "ulid"):
				id = str.ULID()
			case m.Sequence != "":
				next, err := From(tx).Schema().NextValue(tx, m.Sequence)
				if err != nil {
					return zero, err
				}
				id = next
			case s.typ.FieldByIndex(s.key.Index).Type.Kind() == reflect.String:
				return zero, errors.New("oracle: provide a string ID or use a uuid or ulid tag")
			}
		}
		if err := s.bind(values); err != nil {
			return zero, err
		}
		if id == nil {
			next, err := s.q.InsertGetID(tx, values, s.key.Column)
			if err != nil {
				return zero, err
			}
			id = next
		} else {
			values[s.key.Column] = id
			if err := s.q.Insert(tx, values); err != nil {
				return zero, err
			}
		}
		fresh, err := s.q.WhereEq(s.key.Column, id).First[T](tx)
		if err != nil {
			return zero, err
		}
		return fresh, event.Dispatch(tx, model.Created[T]{Model: fresh})
	})
	if err == nil {
		*dst = stored
	}
	return err
}

func (s modelMapping) options(f db.Field) []string {
	_, opts, _ := strings.Cut(s.typ.FieldByIndex(f.Index).Tag.Get("db"), ",")
	return strings.Split(opts, ",")
}

func (s modelMapping) values(ctx context.Context, v reflect.Value, create bool) Values {
	values := make(Values, len(s.fields))
	now := date.Now(ctx).UTC().Truncate(db.From(ctx).TimePrecision())
	for _, f := range s.fields {
		key := f.Column == s.key.Column
		if !create && (key || f.Column == "created_at") {
			continue
		}
		field, err := v.FieldByIndexErr(f.Index)
		if err != nil {
			// An absent embedded pointer contributes no fields.
			continue
		}
		if (f.Column == "created_at" || f.Column == "updated_at") && (!create || field.IsZero()) && isTimestamp(field.Type()) {
			values[f.Column] = now
			continue
		}
		if create && field.IsZero() && (key || slices.Contains(s.options(f), "default")) {
			continue
		}
		values[f.Column] = field.Interface()
	}
	return values
}

func isTimestamp(t reflect.Type) bool {
	return t == reflect.TypeFor[time.Time]() || t == reflect.TypeFor[*time.Time]()
}

// Turn tagged fields into single-use LOB inputs after hooks have run. Empty
// LOBs and NULL have distinct Oracle values, unlike empty VARCHAR2 strings.
func (s modelMapping) bind(values Values) error {
	for _, f := range s.fields {
		value, ok := values[f.Column]
		if !ok || value == nil {
			continue
		}
		if _, raw := value.(db.Expr); raw {
			continue
		}
		opts := s.options(f)
		switch {
		case slices.Contains(opts, "blob"):
			if r, ok := value.(io.Reader); ok {
				values[f.Column] = streamInput(r)
				continue
			}
			data, ok := value.([]byte)
			if !ok {
				return fmt.Errorf("oracle: %s needs []byte or io.Reader for a blob", f.Column)
			}
			switch {
			case data == nil:
				values[f.Column] = nil
			case len(data) == 0:
				values[f.Column] = db.Raw("empty_blob()")
			default:
				values[f.Column] = lobInput{reader: bytes.NewReader(data)}
			}
		case slices.Contains(opts, "clob"):
			if ptr, ok := value.(*string); ok {
				if ptr == nil {
					values[f.Column] = nil
					continue
				}
				value = *ptr
			}
			text, ok := value.(string)
			if !ok {
				return fmt.Errorf("oracle: %s needs string or *string for a clob", f.Column)
			}
			if text == "" {
				values[f.Column] = db.Raw("empty_clob()")
			} else {
				values[f.Column] = lobInput{reader: strings.NewReader(text), clob: true}
			}
		}
	}
	return nil
}

func (s modelMapping) byID[T any](record *T) (Query, error) {
	if record == nil {
		return Query{}, errors.New("oracle: missing model")
	}
	id, err := reflect.ValueOf(record).Elem().FieldByIndexErr(s.key.Index)
	if err != nil || id.IsZero() {
		return Query{}, errors.New("oracle: updating or deleting a model requires a nonzero ID")
	}
	return s.q.WhereEq(s.key.Column, id.Interface()), nil
}

// Save writes every mapped field except the key and created_at, then reloads
// the row. Use Update when the caller has only a partial model.
func (m Model[T]) Save(ctx context.Context, dst *T) error {
	return m.update(ctx, dst, nil, true)
}

// Update writes only the named columns. The hook can modify its own copy of
// values. Both the hook and the read of the previous state run under a row lock.
func (m Model[T]) Update(ctx context.Context, dst *T, values Values) error {
	return m.update(ctx, dst, values, false)
}

func (m Model[T]) update(ctx context.Context, dst *T, values Values, all bool) error {
	s, err := m.mapping(ctx)
	if err != nil {
		return err
	}
	q, err := s.byID(dst)
	if err != nil {
		return err
	}
	if _, err := database(ctx); err != nil {
		return err
	}
	stored, err := db.TransactionValue(ctx, func(tx context.Context) (T, error) {
		before, err := q.LockForUpdate().First[T](tx)
		if err != nil {
			return before, err
		}
		input := before
		changes := maps.Clone(resolveValues(values))
		if all {
			input = *dst
			changes = s.values(tx, reflect.ValueOf(input), false)
		} else {
			// Compare the stored row so a stale caller cannot hide a write.
			for _, f := range s.fields {
				if value, ok := changes[f.Column]; ok && reflect.DeepEqual(value, modelValue(reflect.ValueOf(before), f)) {
					delete(changes, f.Column)
				}
			}
			if len(changes) == 0 {
				return before, nil
			}
		}
		if hook, ok := any(&input).(model.UpdatingHook); ok {
			if err := hook.Updating(tx, changes); err != nil {
				return before, err
			}
		}
		if len(changes) == 0 {
			return before, nil
		}
		for name := range changes {
			base, _, _ := strings.Cut(name, "->")
			if base == s.key.Column || base == "created_at" || !slices.ContainsFunc(s.fields, func(f db.Field) bool { return f.Column == base }) {
				return before, fmt.Errorf("oracle: cannot update model column %q", name)
			}
		}
		for _, f := range s.fields {
			if f.Column == "updated_at" && isTimestamp(s.typ.FieldByIndex(f.Index).Type) {
				if _, set := changes[f.Column]; !set {
					changes[f.Column] = date.Now(tx).UTC().Truncate(db.From(tx).TimePrecision())
				}
			}
		}
		if err := s.bind(changes); err != nil {
			return before, err
		}
		if n, err := q.Update(tx, changes); err != nil {
			return before, err
		} else if n != 1 {
			return before, fmt.Errorf("oracle: model update affected %d rows", n)
		}
		after, err := q.First[T](tx)
		if err != nil {
			return before, err
		}
		diff := s.changes(reflect.ValueOf(before), reflect.ValueOf(after))
		if len(diff) == 0 {
			return after, nil
		}
		return after, event.Dispatch(tx, model.Updated[T]{Model: after, Changes: diff})
	})
	if err == nil {
		*dst = stored
	}
	return err
}

func (s modelMapping) changes(before, after reflect.Value) []model.Change {
	var diff []model.Change
	for _, f := range s.fields {
		old := modelValue(before, f)
		fresh := modelValue(after, f)
		if !reflect.DeepEqual(old, fresh) {
			diff = append(diff, model.Change{Column: f.Column, Old: old, New: fresh})
		}
	}
	return diff
}

func modelValue(v reflect.Value, f db.Field) any {
	field, err := v.FieldByIndexErr(f.Index)
	if err != nil {
		return nil
	}
	return field.Interface()
}

// Delete permanently removes the row identified by the model's ID.
func (m Model[T]) Delete(ctx context.Context, dst *T) error {
	s, err := m.mapping(ctx)
	if err != nil {
		return err
	}
	q, err := s.byID(dst)
	if err != nil {
		return err
	}
	if _, err := database(ctx); err != nil {
		return err
	}
	return db.Transaction(ctx, func(tx context.Context) error {
		record := *dst
		if hook, ok := any(&record).(model.DeletingHook); ok {
			if err := hook.Deleting(tx); err != nil {
				return err
			}
		}
		n, err := q.Delete(tx)
		if err != nil {
			return err
		}
		if n == 0 {
			return &db.NotFoundError{Table: s.q.table}
		}
		if n != 1 {
			return fmt.Errorf("oracle: model delete affected %d rows", n)
		}
		return event.Dispatch(tx, model.Deleted[T]{Model: record})
	})
}
