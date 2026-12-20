# Moving from Laravel OCI8 to Laravel for Go

The reference is [yajra/laravel-oci8 13.17.1](https://github.com/yajra/laravel-oci8/tree/6312651883e6203bf572981cc9458bc350185db4). The Go module targets [Laravel for Go](https://github.com/laravel/go-framework) v0.3.0 and v0.4.0. Start with the [installation and application example](../README.md#installation).

## Choosing an API

In this table, `svc` is `oracle.From(ctx)`, `q` is `svc.Table("jobs")` and `s` is `svc.Schema()`. Use the context Laravel gives your handler, command, job or transaction.

| PHP call or component | Go entry point | Verification |
| --- | --- | --- |
| `Oci8ServiceProvider`, `OracleConnector` | Register `oci.Driver`, `oracle.New()` and, for individual DB variables, `oracle.Configure` | [Application startup and HTTP](../examples/laravel/bootstrap/app_test.go), [configuration](../oracle_test.go) |
| `DB::connection('audit')`, session settings | `ctx, audit, err := svc.Connection(ctx, "audit")`. Set session defaults per connection. | [Named pools, replicas and transactions](../oci/pools_test.go) |
| `DB::table()`, `whereIn`, joins, subqueries and predicates | `q.WhereIn(...)`, `q.JoinSub(...)`, `q.WhereExists(...)`, `q.ToSQL()` | [Generated SQL and ordered binds](../parity_test.go), [live reads](../oci/read_test.go) |
| `get`, `first`, `pluck`, `cursor`, `paginate` | `q.Get[T](ctx)`, `First[T]`, `Pluck[T]`, `Cursor`, `Paginate[T]`, `SimplePaginate[T]` | [Pagination, aliases, locks and nulls](../oci/read_test.go) |
| `insertGetId`, `upsert`, `updateFrom`, `insertUsing` | `q.InsertGetID`, `q.Upsert`, `q.UpdateFrom`, `q.InsertUsing` | [Writes and transactions](../oci/write_test.go), [insert-select](../oci/read_test.go) |
| BLOB resources and `DB_BLOB_AS_STREAM` | Pass an `io.Reader` for each BLOB. Use `nil` for SQL NULL anywhere in a batch. With streaming enabled, close the returned streams after use. | [Batch SQL](../write_test.go), [live BLOB round trip](../oci/write_test.go) |
| `OracleEloquent`, `$sequence`, `$binaries` | `oracle.Model[T]`, its `Sequence` field and the `blob` and `clob` options on Go's `db` tag | [Model hooks, keys, timestamps and events](../oci/model_test.go), [PHP round trip](../oci/php_test.go) |
| `getQualifiedKeyName()` on `users@remote` | `Model.QualifiedKeyName()` returns `users.id@remote`. Model queries accept a table with a database link. | [PHP key comparison](../parity_test.go), [linked reads, joins and pagination](../oci/model_test.go) |
| `executeFunction`, `executeProcedure`, `executeProcedureWithCursor` | `oracle.Function[T]`, `oracle.Call`, `oracle.CallCursor` with `sql.Named` and `sql.Out` | [Stored routines and cursor outputs](../oci/write_test.go) |
| `OracleUserProvider`, presence verifier | `oracle.Users[T]`, `oracle.Unique`, `oracle.Exists` | [Login, remember tokens, logout and input validation](../oci/users_test.go) |
| `Schema::create`, `Schema::table`, sequences and triggers | `s.Create`, `s.Alter`, `s.Change`, `s.NextValue`, `s.CreateAutoIncrementTrigger` | [Blueprints, partial DDL, generated keys, indexes and foreign keys](../oci/schema_test.go) |
| JSON, Oracle Text, Spatial and vector operations | `Blueprint.JSON`, `FullText`, `Geometry`, `Geography`, `SpatialIndex`, `Vector` and the corresponding query methods | [Live feature and metadata tests](../oci/schema_test.go) |
| Schema inspection and cleanup | `s.Columns`, `s.Indexes`, `s.ForeignKeys`, `s.DropIfExists`, `s.WithoutForeignKeys` | [Owner-aware cleanup](../oci/schema_test.go), [constraint restoration](../oci/state_test.go) |
| Migrations | `oracle.Migrator` accepts Laravel's `[]db.Migration`. Mark Oracle DDL steps `NoTransaction`. | [Batching, retries, command output and concurrent execution](../oci/migrate_test.go) |
| `OracleSchemaState`, database wipe | `svc.Config().DumpSchema`, `DumpTables`, `LoadSchema`, `s.DropAllTables`, `s.DropAllViews`, `s.DropAllTypes` | [Export, import and isolated resets](../oci/state_test.go) |

## Differences that affect callers

- Laravel owns the connection pool and transactions. The framework generates its own SQL for built-in dialects. Use the Oracle builder, model adapter and migration command for dialect-specific work. Existing PHP migrations must be expressed in Go. A Laravel migration callback must itself use Oracle-compatible operations.
- Model reads return Go structs. An unsuccessful lookup returns an error matching `sql.ErrNoRows`. The adapter supports a single mapped ID field. Define relationship queries, casts and soft-delete policies in your application. Deleting through the adapter is permanent. PHP facade extensions, PHPStan hooks and automatic Eloquent relationship loading have no equivalent here.
- The builder quotes the table and database link separately. For example, `users@east.example` becomes `"USERS"@"EAST.EXAMPLE"`. Tests exercise read operations over a private loopback link. Use a direct connection for schema changes and generated-key writes.
- The driver lowercases result labels. Untyped NUMBER results use decimal strings, including a leading zero for values such as `0.125`. Scan into an explicit numeric type for numeric JSON. For SQL NULL use pointers or `sql.Null*`. Oracle treats an empty VARCHAR2 as NULL. Empty LOBs retain their empty values.
- Oracle dates arrive as Go time values. Set NLS options for SQL conversions at connection creation. For login and validation the adapter folds comparisons in the query so another request cannot inherit a session change.
- Oracle commits DDL implicitly. Each column addition has its own statement. The error includes the failing statement number. A retry can encounter earlier changes. Paginated row locks require a single base table and lock its selected row IDs.
- The server version setting selects SQL syntax. The reference suite covers 11g, 12c, 12cR2, 19c, 21c, 23ai and 26ai settings. [CI](../.github/workflows/ci.yml) runs real Oracle XE 21c and Free 26ai databases. Older settings exercise compatibility SQL on modern servers. Vector tests run on 26ai. Full owner export runs on XE because the Lite image can return ORA-65047. Tests of individual table exports run on both.

## Reproduce the comparison

The default Go tests read [PHP-generated fixtures](../testdata/php.json) captured at [033cbd6](https://github.com/yajra/laravel-oci8/tree/033cbd6b0cb4aba11f04101544e376ceeaab7ba1). To reproduce those fixtures, use a separate checkout of that PHP revision with Laravel 13 and its Composer development dependencies installed.

```sh
export GOWORK=off
export LARAVEL_OCI8_DIR=/absolute/path/to/laravel-oci8
php testdata/reference.php "$LARAVEL_OCI8_DIR/vendor/autoload.php" | cmp - testdata/php.json
go test . -run '^TestPHPParity$' -count=1
```

For a live comparison, configure the [isolated Oracle test connection](../README.md#verification) with password authentication and an unprefixed schema. The PHP CLI needs OCI8. Both clients must reach the same database. Use only a trusted PHP checkout because the test runs its PHPUnit installation.

```sh
go test ./oci -run '^TestLivePHPModels$' -count=1 -v
```

The [PHP test](../testdata/OracleModelTest.php) creates a randomly named table and writes two JSON BLOBs with the source package's `MultiBlob` model. Go reads and changes one BLOB, preserves the other, then inserts another record using the PHP-generated key trigger. PHP checks both records and updates the new row. Go verifies the last change, removes the table and checks the associated sequence.
