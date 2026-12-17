package oci_test

import (
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"

	laravel "go.laravel.com"
	"go.laravel.com/auth"
	"go.laravel.com/config"
	"go.laravel.com/crypt"
	"go.laravel.com/db"
	"go.laravel.com/hash"
	"go.laravel.com/laraveltest"
	"go.laravel.com/routing"
	"go.laravel.com/validation"
	"go.laravel.com/validation/rule"
	"go.laravel.com/web"
	"go.yajrabox.com/oracle"
)

type user struct {
	ID            int64
	Name, Email   string
	Password      string  `json:"-"`
	RememberToken *string `json:"-"`
}

func (u user) AuthIdentifier() string { return fmt.Sprint(u.ID) }
func (u user) AuthPassword() string   { return u.Password }
func (u user) AuthRememberToken() string {
	if u.RememberToken == nil {
		return ""
	}
	return *u.RememberToken
}

func TestLiveAuth(t *testing.T) {
	ctx := live(t)
	name := table(t, ctx, oracle.From(ctx).Schema(), func(b *oracle.Blueprint) {
		b.ID()
		b.String("name", 40)
		b.String("email", 100)
		b.String("password", 100)
		b.String("remember_token", 100).Nullable()
	})
	users := oracle.Users[user]{Table: name}
	opts := liveOptions(t)
	opts.Env = opts.Env.With(map[string]string{"APP_KEY": crypt.GenerateKey(crypt.AES256CBC), "BCRYPT_ROUNDS": "5"})
	opts.Users = []laravel.UserProvider{laravel.Users[user](users)}
	opts.Middleware = func(m *laravel.Middleware, _ *config.Config) {
		m.Web.Append(auth.Session[user]{})
	}
	opts.Routes.Web = func(route *routing.Router, _ *config.Config) {
		route.Post("/login", func(r *web.Request) *web.Response {
			var data struct {
				Email    string `json:"email"`
				Password string `json:"password"`
			}
			if err := r.BindInto(&data); err != nil {
				return web.Fail(err)
			}
			if err := auth.Attempt(r, data.Email, data.Password, true); err != nil {
				return web.Fail(err)
			}
			return web.Text("signed in")
		})
		route.Middleware(auth.Authenticate{}).Get("/account", func(r *web.Request) *web.Response {
			return web.Text(r.User[user]().Name)
		})
		route.Post("/logout", func(r *web.Request) *web.Response {
			if err := auth.Logout(r); err != nil {
				return web.Fail(err)
			}
			return web.Text("signed out")
		})
	}
	client := laraveltest.New(t, opts)
	ctx = client.Context()
	hashed, err := hash.Hasher{Rounds: hash.MinRounds}.Make("test-password")
	if err != nil {
		t.Fatal(err)
	}
	id, err := oracle.From(ctx).Table(name).InsertGetID(ctx, db.Values{"name": "Jane Doe", "email": "Jane@example.com", "password": hashed})
	if err != nil {
		t.Fatal(err)
	}
	byName := oracle.Users[user]{Table: name, Username: "name"}
	if account, err := byName.FindByEmail(ctx, "jane@EXAMPLE.COM"); err != nil || account == nil || account.ID != id {
		t.Fatalf("password reset by email: %v", err)
	}
	if account, err := byName.FindByEmail(ctx, "Jane Doe"); err != nil || account != nil {
		t.Fatalf("password reset matched a username: %v", err)
	}
	for _, credentials := range []db.Values{nil, {"Password": "ignored"}, {"email": "missing"}, {"name": "Wrong name", "email": "jane@example.com"}} {
		if got, err := users.RetrieveByCredentials(ctx, credentials); err != nil || got != nil {
			t.Fatalf("unexpected account: %v", err)
		}
	}
	got, err := users.RetrieveByCredentials(ctx, db.Values{"email": "jane@EXAMPLE.COM", "name": "JANE DOE", "password": "wrong", "password_confirmation": "wrong"})
	if err != nil || got == nil || got.ID != id {
		t.Fatalf("credential lookup: %v", err)
	}
	client.PostJSON("/login", map[string]string{"email": "jane@EXAMPLE.COM", "password": "wrong"}).AssertStatus(422)
	client.GetJSON("/account").AssertUnauthorized()
	client.PostJSON("/login", map[string]string{"email": "jane@EXAMPLE.COM", "password": "test-password"}).AssertOK()
	client.GetJSON("/account").AssertOK().AssertSee("Jane Doe")
	saved, err := users.Find(ctx, got.AuthIdentifier())
	if err != nil || saved == nil || saved.AuthRememberToken() == "" || saved.Password == hashed || !hash.Check("test-password", saved.Password) {
		t.Fatalf("remember token and bcrypt upgrade: %v", err)
	}
	client.PostJSON("/logout", nil).AssertOK()
	client.GetJSON("/account").AssertUnauthorized()
	after, err := users.Find(ctx, got.AuthIdentifier())
	if err != nil || after == nil || after.AuthRememberToken() == saved.AuthRememberToken() {
		t.Fatalf("token rotation: %v", err)
	}
}

func TestLivePresence(t *testing.T) {
	ctx := live(t)
	name := object(t, ctx, "table", "(id number primary key, name varchar2(50), status varchar2(20))")
	q := oracle.From(ctx).Table(name)
	if err := q.Insert(ctx, db.Values{"id": 1, "name": "John Doe", "status": "active"}, db.Values{"id": 2, "name": "Test Name", "status": "disabled"}, db.Values{"id": 3, "name": "JOHN DOE", "status": "disabled"}); err != nil {
		t.Fatal(err)
	}
	exists, unique := oracle.Exists(name, "name"), oracle.Unique(name, "name")
	for _, test := range []struct {
		rule  oracle.PresenceRule
		value any
		valid bool
	}{
		{unique, "John doe", false},
		{unique, "test doe", true},
		{unique.Ignore(2), "TEST NAME", true},
		{unique.Ignore(1), "john doe", false},
		{unique.Where("status", "ACTIVE").Ignore(1), "john doe", true},
		{exists.Where("status", "active"), "test Name", false},
		{exists, "John doe", true},
		{exists, []string{"test name", "john doe", "john doe"}, true},
		{exists, []string{"JOHN DOE", "absent"}, false},
		{oracle.Exists(name, "id"), []int{1, 3}, true},
		{exists, []string{}, true},
		{exists, [][]string{{"x"}}, false},
		{unique, []string{"test"}, false},
		{unique, map[string]int{"x": 2}, false},
	} {
		err := test.rule.Validate(ctx, validation.Field{Value: test.value, Present: true})
		var failed *validation.Failure
		if (err == nil) != test.valid || (err != nil && !errors.As(err, &failed)) {
			t.Errorf("%v expected valid=%t: %v", test.value, test.valid, err)
		}
	}
	form := struct {
		Name   string   `json:"name"`
		People []string `json:"people"`
	}{"John doe", []string{"john doe", "TEST NAME"}}
	problems, err := validation.Validate(ctx, &form, rule.Field(&form.Name, unique.Message("Taken")), rule.Field(&form.People, exists))
	if err != nil || len(problems) != 1 || !reflect.DeepEqual(problems.Messages("name"), []string{"Taken"}) {
		t.Fatalf("validation: %v, %v", problems, err)
	}
	if err := oracle.Exists(uniqueName(), "id").Validate(ctx, validation.Field{Value: 1}); oracle.ErrorCode(err) != 942 {
		t.Fatalf("missing table: %v", err)
	}
	if n, err := q.WhereEq("name", strings.ToLower("John Doe")).Count(ctx); err != nil || n != 0 {
		t.Fatalf("NLS case leaked: %d, %v", n, err)
	}
}
