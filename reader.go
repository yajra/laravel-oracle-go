package oracle

import (
	"bytes"
	"database/sql"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"sync"

	"go.laravel.com/db"
)

// database/sql cannot scan a byte slice or SQL NULL directly into *io.Reader.
// Copy driver-owned bytes before advancing to the next row. An OCI stream
// already owns its contents and can pass through unchanged.
type blobReader struct{ io.Reader }

func (r *blobReader) Scan(src any) error {
	switch value := src.(type) {
	case nil:
		r.Reader = nil
	case []byte:
		r.Reader = bytes.NewReader(bytes.Clone(value))
	case io.Reader:
		r.Reader = value
	default:
		return fmt.Errorf("oracle: cannot read %T as a BLOB", src)
	}
	return nil
}

// Keep Laravel's normal tag mapping, scanners, encryption and transaction
// handling. Only models with a tagged io.Reader need a different scan target.
type readerPlan struct {
	target reflect.Type
	fields []db.Field
}

var readerPlans sync.Map // reflect.Type -> *readerPlan, nil for ordinary rows

func readerPlanFor[T any]() *readerPlan {
	t := reflect.TypeFor[T]()
	if t.Kind() != reflect.Struct || reflect.PointerTo(t).Implements(reflect.TypeFor[sql.Scanner]()) {
		return nil
	}
	if cached, ok := readerPlans.Load(t); ok {
		return cached.(*readerPlan)
	}
	fields := db.Fields(t)
	var target []reflect.StructField
	for i, field := range fields {
		f := t.FieldByIndex(field.Index)
		if f.Type != reflect.TypeFor[io.Reader]() || !slices.Contains(strings.Split(f.Tag.Get("db"), ",")[1:], "blob") {
			continue
		}
		if target == nil {
			target = make([]reflect.StructField, len(fields))
			for j, column := range fields {
				target[j] = reflect.StructField{
					Name: fmt.Sprintf("Field%d", j),
					Type: t.FieldByIndex(column.Index).Type,
					Tag:  reflect.StructTag(fmt.Sprintf("db:%q", column.Column)),
				}
			}
		}
		target[i].Type = reflect.TypeFor[blobReader]()
	}
	var plan *readerPlan
	if target != nil {
		plan = &readerPlan{reflect.StructOf(target), fields}
	}
	readerPlans.Store(t, plan)
	return plan
}

func (p *readerPlan) assign(dst, row reflect.Value) {
	for i, field := range p.fields {
		value := row.Field(i)
		if value.Type() == reflect.TypeFor[blobReader]() {
			value = value.Field(0)
		}
		field.Value(dst).Set(value)
	}
}
