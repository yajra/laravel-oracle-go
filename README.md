# Oracle for Laravel for Go

[![CI](https://github.com/yajra/laravel-oracle-go/actions/workflows/ci.yml/badge.svg)](https://github.com/yajra/laravel-oracle-go/actions/workflows/ci.yml)

Use Oracle as a default or named database in [Laravel for Go](https://github.com/laravel/go-framework) v0.3.0 or v0.4.0. The module ports the Oracle behavior of [Laravel OCI8 13.17.1](https://github.com/yajra/laravel-oci8/tree/6312651883e6203bf572981cc9458bc350185db4). Laravel owns the connection pools, transactions and query listeners. The `oci` adapter uses [godror](https://github.com/godror/godror) and Oracle Client.

See the [Laravel OCI8 compatibility guide](docs/compatibility.md) for the corresponding Go calls, tested Oracle versions and differences that affect applications.

## Installation

Use Go 1.27+, a C compiler, CGO and an Oracle Client or Instant Client library matching the architecture of your application. From a Laravel for Go application, run

```sh
go get go.yajrabox.com/oracle/oci@latest
```

If you use `oracle.Users` with Laravel v0.4, choose a release newer than v0.1.0 for password reset support.

For development, clone this repository and use the [example application](examples/laravel) with its local module replacement.

Add the following imports and registrations to `bootstrap/app.go`. Preserve the application's existing drivers, packages and configuration.

```go
import (
    laravel "go.laravel.com"
    "go.laravel.com/db"
    "go.yajrabox.com/oracle"
    "go.yajrabox.com/oracle/oci"
)

func Options() laravel.Options {
    return laravel.Options{
        Drivers: []db.Driver{oci.Driver},
        Packages: []laravel.Package{oracle.New()},
        Configure: oracle.Configure,
    }
}
```

Use an Oracle URL such as `DATABASE_URL=oracle://user:password@127.0.0.1:1521/FREEPDB1` with percent-encoded credentials, or use the Laravel OCI8 variables below. For this second form, `oracle.Configure` defines the connection before Laravel resolves `DB_CONNECTION`. If you have your own Configure callback, call `oracle.Configure(cfg, env)` inside it.

```dotenv
DB_CONNECTION=oracle
DB_HOST=127.0.0.1
DB_PORT=1521
DB_SERVICE_NAME=FREEPDB1
DB_USERNAME=app
DB_PASSWORD=
DB_SERVER_VERSION=26ai
```

Set `OCI_LIB_DIR` if the loader needs the Oracle Client library directory. Use `DB_DATABASE` for a SID with no service name, or `DB_TNS` for an explicit connect descriptor or TNS alias. The default compatibility level is 11g. Configure the server version you target. Set `DB_PREFIX` and `DB_SCHEMA_PREFIX` for qualified tables. Leave them empty for the DUAL example.

### Named connections

For a named pool, add an Oracle URL under `cfg.Database.Connections` in your application's configuration callback. Keep the returned context for both queries and transactions.

```go
ctx, reporting, err := oracle.From(ctx).Connection(ctx, "reporting")
if err != nil {
    return err
}
rows, err := reporting.Table("invoices").Rows(ctx)
```

`oracle.From(ctx)` also selects the named settings in that context. Laravel routes ordinary reads to configured replicas and uses the writer for transactions. The schema service, authentication and validation use the writer. To override a session default on every physical connection, pass a configuration callback to `oracle.New`. For example, set `c.Session = map[string]string{"NLS_DATE_FORMAT": "YYYY-MM-DD"}` inside it. Oracle Client returns typed dates as Go times. NLS formatting controls SQL text conversions.

## Run the example

From the repository, run `cd examples/laravel` and copy `.env.example` to `.env`. Supply the Oracle settings above, then run `go run .`. In a second terminal, call `curl -i http://127.0.0.1:18353/api/oracle`. The server binds only to loopback. Use `go run . -port 18080` to change the port.

## Query from a handler

```go
func oracleStatus(r *web.Request) *web.Response {
    type Result struct {
        Dummy string `json:"dummy"`
    }
    rows, err := oracle.From(r).Table("dual").Get[Result](r)
    if err != nil {
        return web.Text("Oracle unavailable").WithStatus(503)
    }
    return web.JSON(rows)
}
```

Import `go.laravel.com/web` for this handler. A user with CREATE SESSION can read DUAL. The response is `[{"dummy":"X"}]`.

The framework exposes a driver interface and has built-in SQL generators for PostgreSQL, MySQL, MariaDB and SQLite. Use `oracle.From(ctx).Table("users")` for Oracle quoting, pagination, JSON, vectors and large IN lists. `db.SelectOne[int](ctx, "select ? + ? from dual", 19, 23)` and `db.Transaction` work directly. Simple `db.Table("DUAL")` calls need exact identifier case. The framework's generic limit, schema, model and migration SQL can use syntax that Oracle rejects.

```go
type User struct {
    ID int64
    Email string
}

users, err := oracle.From(ctx).Table("users").
    Select("id", "email").
    WhereLike("name", "A%").
    OrderBy("id").Offset(1).Limit(2).
    Get[User](ctx)
```

Builders are immutable. `ToSQL()` returns SQL with question marks, ordered bindings and an error. The connector converts placeholders to Oracle positions while preserving quoted literals and comments. Use raw methods only with trusted SQL and pass values separately.

- Pass an Oracle query to `WhereBetween`, `WhereIn`, `WhereExists`, `JoinSub` or `JoinLateral` for bound subqueries. `WhereIn` and `WhereNotIn` split lists at 1,000 values. The integer-only `WhereIntegerInRaw` and `WhereIntegerNotInRaw` inline decimal integers.
- Use `CountDistinct(ctx, "team_id", "status")` for distinct combinations. `Sum[int64](ctx, "votes")` returns zero for no rows. Use a nullable result such as `Avg[*float64](ctx, "score")` for empty averages, minima and maxima.
- Use `LockForUpdate` inside `db.Transaction`. For paginated locks, use a single base table. Oracle rejects locking a row-number view with ORA-02014, so the builder selects the page's row IDs and locks those base rows in one statement.
- Use `Paginate[T]` for total counts and `SimplePaginate[T]` for next/previous pages. `GroupLimit(n, "team_id")` limits each team separately. Internal row numbers are removed from the result. Explicit `rn` aliases are retained.

## Writes and stored routines

Pass the transaction context to every operation. Returning an error or panicking rolls back the transaction. Nested transactions use Oracle savepoints. Keep DDL outside transactions because Oracle commits it implicitly.

```go
err := db.Transaction(ctx, func(tx context.Context) error {
    jobs := oracle.From(tx).Table("jobs")
    id, err := jobs.InsertGetID(tx, db.Values{"name": "Archive", "hits": 0})
    if err != nil {
        return err
    }
    _, err = jobs.WhereEq("id", id).Increment(tx, "hits", 1)
    return err
})
```

- `Insert` accepts multiple rows with matching keys. `InsertGetID` uses `RETURNING INTO`. `Upsert` uses `MERGE` and excludes match keys from updates. `InsertOrIgnore` matches all columns except for the cache table, where it matches the key.
- `Increment` and `Decrement` accept Laravel number types. `IncrementEach(ctx, map[string]int{"votes": 2, "score": 3}, nil)` updates both columns in one statement. `DecrementEach` uses the same arguments. Pass `db.Values` as the last argument for additional assignments.
- `Update` accepts bound values, `db.Raw` expressions and a single JSON path per column on servers supporting JSON_TRANSFORM. Use `UpdateFrom` to copy values from joined rows. `Delete` and `Update` act on every matching row. A non-joined mutation ignores limit and offset.
- Bind an `io.Reader` for a BLOB, including on inserts with generated keys, updates and batch writes. The adapter reads from the current offset. Use a fresh reader for each value and close your own files. On a connection retry, a seekable stream returns to its original offset. A non-seekable stream prevents replay. The helpers `oci.Clob(text)` and `oci.Blob(data)` are still available.
- By default, read into strings or byte slices. Use `Cursor(ctx)` to iterate rows with lowercase field names or `Get[T](ctx)` for typed results. The adapter keeps Oracle NUMBER values as decimal text in untyped rows. Typed results scan to the requested type. SQL NULL stays nil, including empty VARCHAR2 strings. Empty CLOBs and BLOBs remain an empty string and a non-nil empty byte slice. Use pointers or `sql.Null*` to scan nullable fields.
- Set `DB_BLOB_AS_STREAM=true` or `blob_as_stream=true` in the connection URL to receive a seekable `io.ReadSeekCloser` for each non-null BLOB. Use `Rows` or `Cursor` and close each stream when done. Temporary files keep memory bounded and allow reads after the database cursor closes. Allow enough temporary disk space for the open streams.
- For stored routines, supply `database/sql` named binds in declaration order. `oracle.CallCursor` appends a SYS_REFCURSOR output and returns the materialized rows. Function results and procedure outputs are typed.

```go
upper, err := oracle.Function[string](ctx, "upper", sql.Named("word", "hello"))

var doubled int64
err = oracle.Call(ctx, "double_value", sql.Named("n", 20),
    sql.Named("doubled", sql.Out{Dest: &doubled}))
```

## Oracle models

Use `oracle.Model[T]` for Oracle writes with Laravel model structs. It uses Laravel's field mappings, `ID` field, `TableName()` convention, application clock, hooks and events. Set `Table` to override the table name. The following example expects a documents table with a generated numeric key, a title, a BLOB and a nullable CLOB.

```go
type Document struct {
    ID      int64
    Title   string
    Payload []byte  `db:",blob"`
    Notes   *string `db:",clob"`
}

files := oracle.Model[Document]{}
doc := Document{Title: "Invoice", Payload: data}
if err := files.Create(ctx, &doc); err != nil {
    return err
}
return files.Update(ctx, &doc, db.Values{"title": "Paid invoice"})
```

- `Create` reads back generated keys and database defaults. Use `db:"doc_id"` on the ID field for a custom key and `db:",default"` to omit a zero field on insert. For a sequence without a trigger, set `Sequence` on the model adapter. `NextValue(ctx)` uses that name or the conventional `table_key_seq`. String keys can be supplied explicitly or generated using `db:",uuid"` and `db:",ulid"`.
- `Find(ctx, id)` returns a typed row. `Query(ctx)` selects the model's mapped columns for further filtering. `Save` writes the whole model except its key and creation time. `Update` accepts named changes, including `validation.Sometimes` form values. An omitted value leaves the column alone. Use `crypt.NewEncrypted(value)` when updating a Laravel encrypted field.
- For reads through an existing Oracle database link, use `Table: "users@remote"`. `QualifiedKeyName()` returns `users.id@remote` and an error value. Pass the key to `Select`, `Where` or `OrderBy`. With a table alias, use the alias as the qualifier. Keep table and link names in trusted application code.
- `Delete` permanently deletes by primary key. Hooks can veto writes. Listeners for `model.Created[T]`, `model.Updated[T]` and `model.Deleted[T]` follow Laravel's transaction rules. A rollback discards deferred listeners.
- Declare a `db:",blob"` model field as `[]byte` or `io.Reader`. With the default settings, reader fields reload as independent in-memory readers. SQL NULL becomes a nil reader and an empty BLOB returns a non-nil reader at EOF. With streaming enabled, close the returned `io.ReadSeekCloser` after use. The godror adapter supports `string` or `*string` for `db:",clob"`.
- Model operations use the Oracle builder. Use explicit queries for relationships and soft deletes. Laravel's built-in `model.Query` and `model.Create` continue using the framework's own SQL generators.

## Login and validation

For a model implementing `auth.Authenticatable`, add the following provider to `laravel.Options`. Apply Laravel's `auth.Session[models.User]{}` middleware to the web group and sign in with `auth.Attempt`. The provider looks up the account on the writer by email, ignoring case. Laravel verifies and upgrades the password hash. Set `Username` to sign in with another column. Laravel v0.4 password resets always use the `email` column.

```go
Users: []laravel.UserProvider{
    laravel.Users[models.User](oracle.Users[models.User]{Table: "users", Username: "email"}),
},
```

The provider expects a primary key named `id` (override with `Key`), a `password` hash and a nullable `remember_token`. For custom account lookup, `RetrieveByCredentials` skips keys containing “password” and returns no match for empty or password-only input. Keep field names under application control. A lookup by itself does not authenticate the user.

Use `oracle.Unique` and `oracle.Exists` with Laravel's `validation/rule` package. Text comparisons ignore case and leave the pooled session unchanged. `Exists` accepts a single value or a list. A unique index on the same folded value protects against races between validation and persistence.

```go
rule.Field(&form.Email, rule.Required, rule.Email, oracle.Unique("users", "email").Ignore(user.ID))
rule.Field(&form.Members, oracle.Exists("users", "email").Where("status", "active"))
```

## Schema and sequences

Run schema operations outside `db.Transaction`. Write the schema change as a function that takes a Laravel context.

```go
func createJobs(ctx context.Context) error {
    schema := oracle.From(ctx).Schema()
    return schema.Create(ctx, "jobs", func(t *oracle.Blueprint) {
        t.ID()
        t.String("name", 80)
        t.Integer("hits").Default(0)
        t.JSON("settings").Nullable()
        t.Binary("payload").Nullable()
        t.Timestamps()
        t.Unique("", "name")
    })
}
```

- `ID` uses a sequence and trigger on 11g and an identity on 12c+. The default object name limit is 30 bytes. Set `ORA_MAX_NAME_LEN=128` on servers supporting long identifiers. Multi-column names with more than two columns use a stable hash suffix.
- `JSON` creates a CLOB on 11g, a checked CLOB from 12c through 19c, and native JSON from 21c. Use `options->theme` selectors or `json_serialize(options returning clob)` for text results. `Vector` and `VectorIndex` require 23ai or newer and use cosine distance.
- `Geometry`, `Geography` and `SpatialIndex` use Oracle Spatial. Only the owner can register metadata. A subsequent index preserves existing SRID and bounds. `Drop`, `DropIfExists` and `DropColumns` remove the owner's corresponding entries after successful DDL. Select scalar spatial attributes or convert them to WKT.
- Inspect objects using `Tables`, `Views`, `Types`, `Columns`, `Indexes` and `ForeignKeys`. `CreateSQL` and `AlterSQL` return the planned statements without connecting. Each statement can commit independently. On a later failure inspect the reported step before retrying.
- `CreateSequence`, `NextValue`, `CurrentValue` and `DropSequence` expose sequences directly. Pair NEXTVAL and CURRVAL in the same transaction to guarantee the same Oracle session. Use `CreateAutoIncrementTrigger(ctx, table, column, trigger, sequence)` with an existing sequence to fill a missing key on insert. `HasTrigger` and `DropTrigger` use the configured owner and prefix.
- `WithoutForeignKeys(ctx, fn)` temporarily disables the login's enabled foreign keys and restores their validation modes even if the callback fails. A table prefix limits this to matching child tables. These changes affect every session. Use an isolated maintenance window and leave the data valid so Oracle can restore each constraint.

### Running migrations

Laravel's default migrator generates its own tracking-table SQL. For Oracle, add the command below to the application's options before starting the Laravel CLI. Include only migrations written for the selected Oracle connection.

```go
steps := []db.Migration{
    {Name: "2026_12_01_000001_create_jobs", NoTransaction: true, Run: createJobs},
}
opts.Migrations = append(opts.Migrations, steps...)
opts.Commands = append(opts.Commands, oracle.Migrator{Migrations: opts.Migrations})
```

Run `oracle:migrate` with your application's CLI. To include package migrations, collect `steps, err := laravel.Migrations(opts)` and handle the error before passing the combined list to the command. In an application context you can also call `n, err := (oracle.Migrator{Migrations: steps}).Migrate(ctx)` directly.

The runner sorts by name and records successful steps in the prefixed `migrations` table. The optional `Table` field changes its name. Each step locks the tracking table and checks again for a completed record. A competing writer receives ORA-00054. Successful steps in a run share a batch number. A failed data change rolls back with its record and leaves earlier steps intact.

**Set `NoTransaction: true` for DDL.** The runner holds the lock on one writer connection while schema changes use another. Allow at least two connections. Oracle can commit part of a schema change before it fails. Check the database and make the step safe to retry before running it again.

### Export and reset

`oracle.From(ctx).Config().DumpSchema(ctx, path)` exports definitions for the login. Use `DumpTables(ctx, path, "jobs")` for selected tables. Both require a new filename with an extension and omit row data. `LoadSchema(ctx, path)` reads a **trusted** dump into the same owner. These optional operations use the original Oracle Client `exp` and `imp` utilities in `OCI_LIB_DIR` or on `PATH`, a TCP service name and password authentication. They open a separate connection using the first host. On Free Lite a full export may fail with ORA-65047. A table export avoids that database view.

**Schema resets are destructive.** On a dedicated, unprefixed connection, `DropAllTables` purges all login-owned tables and drops non-identity sequences. It removes spatial metadata for dropped tables, preserving entries for views. `DropAllViews` and `DropAllTypes` are separate calls. Each requires the login's own schema and rejects an active transaction.

## Verification

Run these checks from the module root. The example is a separate Go module.

```sh
export GOWORK=off
go mod tidy -diff && go mod verify && go vet ./... && go test -race ./...
(cd examples/laravel && go mod tidy -diff && go mod verify && go vet ./... && go test -race ./...)
```

The default suite reads `testdata/php.json` without PHP. The [reference and round-trip instructions](docs/compatibility.md#reproduce-the-comparison) explain how to compare a Laravel 13 checkout directly.

The live suite targets Oracle 21c and 26ai. Use dedicated, disposable accounts. Set `DB_SERVER_VERSION` to your server version. Each account needs a tablespace quota and CREATE SESSION. The primary account needs CREATE TABLE, VIEW, PROCEDURE, SEQUENCE and TRIGGER. The Oracle Text cases also use CTXAPP.

| Environment variable | Tests enabled |
| --- | --- |
| `ORACLE_TEST_URL` | Main Oracle URL for live driver, query, schema, model and HTTP tests |
| `ORACLE_TEST_LINK` | Name of a private database link that connects back to the same disposable schema. CI creates a loopback link for model reads and joins. |
| `ORACLE_TEST_ALT_URL` | Second Oracle URL for named connections, replicas and cross-schema Spatial tests. Grant CREATE TABLE. |
| `ORACLE_TEST_RESET_URL` | **Destructive** resets and constraint restoration on a third, empty account. Grant CREATE TABLE, VIEW, SEQUENCE, TRIGGER and TYPE. The test refuses a nonempty schema. |
| `ORACLE_TEST_TOOLS=1` | Table export and import with Oracle Client `exp` and `imp` |
| `ORACLE_TEST_OWNER_DUMP=1` | Full owner export and import on the reset account with those tools and a full database installation |
| `LARAVEL_OCI8_DIR` | Optional absolute path to a trusted PHP source checkout for the two-way model test |

## Maintainer releases

CI checks pull requests, pushes to `main` and the exact commit selected for a release. The [Publish Go module workflow](.github/workflows/publish.yml) runs only on manual dispatch from `main`. Select an explicit first stable tag such as `v0.1.0`. Leave it blank on subsequent runs to infer a version from Conventional Commits. The workflow creates the tag after checks pass, then generates a GitHub Release. A public tag can make the module available immediately.

If a tag is already public and its GitHub Release is missing, verify the tag and commit first. Run the same workflow with that tag and `sync_only` enabled to recover only the missing release. This skips CI and leaves the tag in place.

## License

[MIT](LICENSE.md)
