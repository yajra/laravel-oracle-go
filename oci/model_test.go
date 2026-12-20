package oci_test

import (
	"bytes"
	"context"
	"database/sql"
	"errors"
	"io"
	"os"
	"reflect"
	"strings"
	"testing"
	"time"

	laravel "go.laravel.com"
	"go.laravel.com/crypt"
	"go.laravel.com/db"
	"go.laravel.com/laraveltest"
	"go.laravel.com/model"
	"go.laravel.com/validation"
	"go.yajrabox.com/oracle"
)

// The link must point back to the disposable test schema. Using a real
// table also checks the case where Oracle needs to resolve a remote column.
func TestLiveDatabaseLink(t *testing.T) {
	link := os.Getenv("ORACLE_TEST_LINK")
	if link == "" {
		t.Skip("set ORACLE_TEST_LINK to a loopback link on the test schema")
	}
	ctx := live(t)
	svc := oracle.From(ctx)
	name := table(t, ctx, svc.Schema(), func(b *oracle.Blueprint) {
		b.Integer("staff_id")
		b.String("name", 40)
	})
	local := svc.Table(name)
	if err := local.Insert(ctx, db.Values{"staff_id": 7, "name": "Ada"}, db.Values{"staff_id": 8, "name": "Toni"}); err != nil {
		t.Fatal(err)
	}
	type person struct {
		ID   int64 `db:"staff_id"`
		Name string
	}
	people := oracle.Model[person]{Table: name + "@" + link}
	row, err := people.Find(ctx, 7)
	if err != nil || row != (person{7, "Ada"}) {
		t.Fatalf("linked model: %+v, %v", row, err)
	}
	key, err := people.QualifiedKeyName()
	if err != nil || key != name+".staff_id@"+link {
		t.Fatalf("linked key %q: %v", key, err)
	}
	page := people.Query(ctx).Where(key, ">", 6).OrderBy(key).Offset(1).Limit(1)
	ids, err := page.Pluck[int64](ctx, key)
	if err != nil || !reflect.DeepEqual(ids, []int64{8}) {
		t.Fatalf("linked page %v: %v", ids, err)
	}
	joined := svc.Table(name+" l").Join(people.Table+" r", "l.staff_id", "=", "r.staff_id")
	got, err := joined.Select("r.name").WhereEq("l.staff_id", 7).First[string](ctx)
	if err != nil || got != "Ada" {
		t.Fatalf("linked join %q: %v", got, err)
	}
}

type document struct {
	ID        int64 `db:"doc_id"`
	Title     string
	Author    string  `db:",default"`
	Body      *string `db:",clob"`
	Payload   []byte  `db:",blob"`
	Preview   []byte  `db:",blob"`
	CreatedAt time.Time
	UpdatedAt *time.Time
	Ignored   string `db:"-"`
}

var errRejected = errors.New("rejected by hook")

func TestLiveReaderModelLifecycle(t *testing.T) {
	ctx := live(t)
	name := table(t, ctx, oracle.From(ctx).Schema(), func(b *oracle.Blueprint) {
		b.ID("id")
		b.Binary("payload").Nullable()
		b.Binary("preview").Nullable()
	})
	type file struct {
		ID      int64
		Body    io.Reader `db:"payload,blob"`
		Preview []byte    `db:",blob"`
	}
	files := oracle.Model[file]{Table: name}
	record := file{Body: strings.NewReader("first"), Preview: []byte{1, 2}}
	check := func(row file, want string) {
		t.Helper()
		if row.Body == nil || !bytes.Equal(row.Preview, []byte{1, 2}) {
			t.Fatalf("unexpected fields: %#v", row)
		}
		data, err := io.ReadAll(row.Body)
		if err != nil || string(data) != want {
			t.Fatalf("reader returned %q: %v", data, err)
		}
	}
	if err := files.Create(ctx, &record); err != nil {
		t.Fatal(err)
	}
	check(record, "first")
	record.Body = bytes.NewReader([]byte("second"))
	if err := files.Save(ctx, &record); err != nil {
		t.Fatal(err)
	}
	check(record, "second")
	rows, err := files.Query(ctx).Get[file](ctx)
	if err != nil || len(rows) != 1 {
		t.Fatalf("get: %d rows, %v", len(rows), err)
	}
	check(rows[0], "second")
	if err := files.Update(ctx, &record, db.Values{"payload": []byte{}}); err != nil {
		t.Fatal(err)
	}
	check(record, "")
	record.Body = nil
	if err := files.Save(ctx, &record); err != nil {
		t.Fatal(err)
	}
	found, err := files.Find(ctx, record.ID)
	if err != nil || found.Body != nil || record.Body != nil {
		t.Fatalf("NULL blob: %#v, %v", found, err)
	}
}

func (d *document) Creating(ctx context.Context) error {
	if !db.InTransaction(ctx) || d.Title == "reject" {
		return errRejected
	}
	d.Title = strings.TrimSpace(d.Title)
	return nil
}

func (d *document) Updating(ctx context.Context, values db.Values) error {
	if !db.InTransaction(ctx) || values["title"] == "reject" {
		return errRejected
	}
	if title, ok := values["title"].(string); ok {
		values["title"] = strings.TrimSpace(title)
	}
	return nil
}

func (d *document) Deleting(ctx context.Context) error {
	if !db.InTransaction(ctx) || d.Title == "protected" {
		return errRejected
	}
	return nil
}

func TestLiveModelLifecycle(t *testing.T) {
	opts := liveOptions(t)
	var events []string
	var updates []model.Updated[document]
	opts.Listeners = []laravel.Listener{
		laravel.Listen(func(ctx context.Context, e model.Created[document]) error {
			events = append(events, "created:"+e.Model.Title)
			return nil
		}),
		laravel.Listen(func(ctx context.Context, e model.Updated[document]) error {
			events = append(events, "updated:"+e.Model.Title)
			updates = append(updates, e)
			return nil
		}),
		laravel.Listen(func(ctx context.Context, e model.Deleted[document]) error {
			events = append(events, "deleted:"+e.Model.Title)
			return nil
		}),
	}
	start := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	client := laraveltest.New(t, opts).TravelTo(start)
	ctx := client.Context()
	name := table(t, ctx, oracle.From(ctx).Schema(), func(b *oracle.Blueprint) {
		b.ID("doc_id")
		b.String("title", 50)
		b.String("author", 40).Default("anonymous")
		b.Text("body").Nullable()
		b.Binary("payload").Nullable()
		b.Binary("preview").Nullable()
		b.Timestamps()
	})
	files := oracle.Model[document]{Table: name}
	if err := files.Create(ctx, &document{Title: "reject"}); !errors.Is(err, errRejected) {
		t.Fatalf("hook: %v", err)
	}
	text := strings.Repeat("✓é文", 20000)
	original := bytes.Repeat([]byte{0, 1, 255, 20}, 24000)
	d := document{Title: "  welcome  ", Body: &text, Payload: original, Preview: []byte{3, 2, 1}, Ignored: "transient"}
	if err := db.Transaction(ctx, func(tx context.Context) error {
		if err := files.Create(tx, &d); err != nil {
			return err
		}
		if len(events) != 0 {
			return errors.New("event delivered before commit")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if d.ID == 0 || d.Title != "welcome" || d.Author != "anonymous" || d.Ignored != "" || d.Body == nil || *d.Body != text ||
		!bytes.Equal(d.Payload, original) || !bytes.Equal(d.Preview, []byte{3, 2, 1}) || !d.CreatedAt.Equal(start) || d.UpdatedAt == nil || !d.UpdatedAt.Equal(start) {
		t.Fatalf("stored document: id=%d, title=%q, author=%q, payload=%d, preview=%d, created=%v, updated=%v", d.ID, d.Title, d.Author, len(d.Payload), len(d.Preview), d.CreatedAt, d.UpdatedAt)
	}
	if !reflect.DeepEqual(events, []string{"created:welcome"}) {
		t.Fatalf("events: %v", events)
	}
	client.Travel(time.Hour)
	absent := validation.Sometimes[string]{}
	if err := files.Update(ctx, &d, db.Values{"title": d.Title, "author": absent}); err != nil || len(events) != 1 || !d.UpdatedAt.Equal(start) {
		t.Fatalf("unchanged update: %v, %v", err, events)
	}
	in := db.Values{"title": "  revised ", "body": "", "payload": []byte{}, "preview": nil}
	if err := files.Update(ctx, &d, in); err != nil {
		t.Fatal(err)
	}
	if d.Title != "revised" || d.Body == nil || *d.Body != "" || d.Payload == nil || len(d.Payload) != 0 || d.Preview != nil ||
		!d.CreatedAt.Equal(start) || !d.UpdatedAt.Equal(start.Add(time.Hour)) || in["title"] != "  revised " || len(in) != 4 {
		t.Fatalf("updated title=%s, BLOB length=%d, updated=%v", d.Title, len(d.Payload), d.UpdatedAt)
	}
	if len(updates) != 1 {
		t.Fatalf("update events: %d", len(updates))
	}
	change, ok := updates[0].Changed("title")
	if !ok || change.Old != "welcome" || change.New != "revised" {
		t.Fatalf("event change: %+v", change)
	}
	if err := files.Update(ctx, &d, db.Values{"title": "reject"}); !errors.Is(err, errRejected) || d.Title != "revised" {
		t.Fatalf("hook rejection: %v", err)
	}
	for _, invalid := range []db.Values{{"doc_id": 10}, {"hidden": true}, {"body": []byte("bad")}, {"payload": "bad"}} {
		if err := files.Update(ctx, &d, invalid); err == nil {
			t.Fatal("accepted invalid changes")
		}
	}
	d.Title = "protected"
	d.Body, d.Payload, d.Preview = nil, []byte{7, 0, 8}, original
	if err := files.Save(ctx, &d); err != nil {
		t.Fatal(err)
	}
	if err := files.Delete(ctx, &d); !errors.Is(err, errRejected) {
		t.Fatalf("delete hook: %v", err)
	}
	fresh, err := files.Find(ctx, d.ID)
	if err != nil || fresh.Body != nil || !bytes.Equal(fresh.Preview, original) || !bytes.Equal(fresh.Payload, d.Payload) {
		t.Fatalf("reload: %v", err)
	}
	rollback := errors.New("rollback")
	err = db.Transaction(ctx, func(tx context.Context) error {
		record := fresh
		if err := files.Update(tx, &record, db.Values{"title": "temporary"}); err != nil {
			return err
		}
		if err := files.Delete(tx, &record); err != nil {
			return err
		}
		return rollback
	})
	if !errors.Is(err, rollback) || len(events) != 3 {
		t.Fatalf("rollback: %v, events %v", err, events)
	}
	if err := files.Update(ctx, &d, db.Values{"title": validation.Sometimes[string]{Value: "archive", Present: true}, "author": absent}); err != nil {
		t.Fatal(err)
	}
	if err := files.Delete(ctx, &d); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(events, []string{"created:welcome", "updated:revised", "updated:protected", "updated:archive", "deleted:archive"}) {
		t.Fatalf("unexpected events: %v", events)
	}
	if _, err := files.Find(ctx, d.ID); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing model: %v", err)
	}
	if err := files.Delete(ctx, &d); !errors.Is(err, sql.ErrNoRows) {
		t.Fatalf("missing delete: %v", err)
	}
}

func TestLiveModelSequences(t *testing.T) {
	ctx := live(t)
	s := oracle.From(ctx).Schema()
	type item struct {
		ID    int64 `db:"item_key"`
		Label string
	}
	name := table(t, ctx, s, func(b *oracle.Blueprint) {
		b.BigInteger("item_key")
		b.Primary("", "item_key")
		b.String("label", 40)
	})
	seq := uniqueName()
	if err := s.CreateSequence(ctx, seq, oracle.SequenceOptions{Start: 10, Increment: 2}); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := s.DropSequence(ctx, seq); err != nil {
			t.Error(err)
		}
	}()
	items := oracle.Model[item]{Table: name, Sequence: seq}
	for _, test := range []struct{ provided, expected int64 }{{0, 10}, {44, 44}, {0, 12}} {
		row := item{ID: test.provided, Label: "part"}
		if err := items.Create(ctx, &row); err != nil || row.ID != test.expected {
			t.Fatalf("key: %d, expected %d, %v", row.ID, test.expected, err)
		}
	}
	if n, err := items.NextValue(ctx); err != nil || n != 14 {
		t.Fatalf("next value: %d %v", n, err)
	}
	if n, err := items.Query(ctx).WhereEq("label", "part").Count(ctx); err != nil || n != 3 {
		t.Fatalf("model query: %d %v", n, err)
	}
	if err := items.Create(ctx, &item{ID: 44, Label: "duplicate"}); db.FailureOf(err) != db.UniqueViolation {
		t.Fatalf("duplicate id: %v", err)
	}
	if err := items.Save(ctx, &item{}); err == nil {
		t.Fatal("update without a key")
	}
	if err := items.Delete(ctx, nil); err == nil {
		t.Fatal("delete without a model")
	}
	name = table(t, ctx, s, func(b *oracle.Blueprint) { b.Increments("item_key"); b.String("label", 40) })
	items = oracle.Model[item]{Table: name}
	if n, err := items.NextValue(ctx); err != nil || n != 1 {
		t.Fatalf("conventional sequence: %d %v", n, err)
	}
	record := item{Label: "generated"}
	if err := items.Create(ctx, &record); err != nil || record.ID != 2 {
		t.Fatalf("trigger id: %d, %v", record.ID, err)
	}
}

func TestLiveModelStringKeys(t *testing.T) {
	opts := liveOptions(t)
	opts.Env = opts.Env.With(map[string]string{"APP_KEY": crypt.GenerateKey(crypt.AES256CBC)})
	ctx := laraveltest.New(t, opts).Context()
	type note struct {
		ID      string                  `db:",uuid"`
		Message crypt.Encrypted[string] `json:"-"`
	}
	s := oracle.From(ctx).Schema()
	name := table(t, ctx, s, func(b *oracle.Blueprint) {
		b.UUID("id")
		b.Primary("", "id")
		b.String("message", 1000)
	})
	notes := oracle.Model[note]{Table: name}
	row := note{Message: crypt.NewEncrypted("private text")}
	if err := notes.Create(ctx, &row); err != nil || len(row.ID) != 36 || row.ID[14] != '7' || row.Message.Value != "private text" {
		t.Fatalf("create: id %s, %v", row.ID, err)
	}
	if err := notes.Update(ctx, &row, db.Values{"message": crypt.NewEncrypted("new text")}); err != nil || row.Message.Value != "new text" {
		t.Fatalf("update: %v", err)
	}
	raw, err := oracle.From(ctx).Table(name).Select("message").Find[string](ctx, row.ID)
	if err != nil || raw == "" || strings.Contains(raw, "new text") {
		t.Fatalf("expected encrypted storage: %v", err)
	}
	type entry struct {
		ID   string `db:",ulid"`
		Name string
	}
	tableName := table(t, ctx, s, func(b *oracle.Blueprint) { b.ULID("id"); b.Primary("", "id"); b.String("name", 40) })
	entries := oracle.Model[entry]{Table: tableName}
	alice := entry{Name: "Alice"}
	if err := entries.Create(ctx, &alice); err != nil || len(alice.ID) != 26 {
		t.Fatalf("create: id %s, %v", alice.ID, err)
	}
}
