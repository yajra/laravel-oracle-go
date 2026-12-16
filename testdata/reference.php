<?php

require $argv[1];
use Illuminate\Database\Schema\Blueprint;
use Yajra\Oci8\Connectors\OracleConnector;
use Yajra\Oci8\Oci8Connection;
use Yajra\Oci8\Schema\OracleBlueprint;

$cases = [];
foreach (['11g', '12c', '12cR2', '19c', '21c', '23ai', '26ai'] as $v) {
    $config = ['server_version' => $v, 'host' => 'db', 'database' => 'xe', 'connect_timeout' => '8', 'retry_count' => '3', 'retry_delay' => '1', 'transport_connect_timeout' => '60', 'expire_time' => '5'];
    $db = new Oci8Connection(fn () => null, '', '', $config);
    $dsn = new class extends OracleConnector
    {
        public function dsn(array $c)
        {
            return $this->getDsn($c);
        }
    };
    $cases[$v]['sid'] = [$dsn->dsn($config), []];
    $cases[$v]['cluster'] = [$dsn->dsn([...$config, 'host' => 'db, db2', 'service_name' => 'service', 'load_balance' => 'no']), []];
    $queries = [
        'page' => $db->table('users')->select('id', 'email')->whereLike('name', 'A%')->orderBy('id')->offset(1)->limit(2),
        'single' => $db->table('users')->where('id', 7)->limit(1),
        'offset' => $db->table('users')->orderByDesc('id')->offset(4),
        'null' => $db->table('users')->whereNull('deleted_at')->whereNotIn('id', []),
        'zero' => $db->table('users')->whereIn('id', [])->limit(0),
        'alias' => $db->table('sales.users as u')->select('u.id as user_id', 'u.name')->whereIn('u.id', [2, 8])->limit(2),
        'date' => $db->table('users')->whereDate('created_at', '2024-01-10')->whereTime('created_at', '>=', '18:20')->whereYear('updated_at', 2025),
        'regex' => $db->table('users')->where('name', '~*', 'a.*')->where('name', 'not regexp', 'b'),
        'group' => $db->table('users')->select('org_id')->groupBy('org_id')->having('org_id', '>', 1)->orderBy('org_id'),
        'join' => $db->table('users as u')->select('u.id', 'o.total')->leftJoin('orders as o', 'u.id', '=', 'o.user_id'),
        'or' => $db->table('users')->where('active', 1)->where(fn ($q) => $q->where('id', '<', 5)->orWhere('id', '>', 10)),
        'lock' => $db->table('users')->where('id', 1)->limit(1)->lockForUpdate(),
        'union' => $db->table('users')->select('id')->where('id', '<', 2)->unionAll($db->table('staff')->select('id'))->orderBy('id')->limit(4)->offset(2),
        'nullSafe' => $db->table('users')->whereNullSafeEquals('a', 'x'),
        'text' => $db->table('users')->whereFullText('body', 'sample'),
    ];
    if ($v !== '11g') {
        $queries['json'] = $db->table('users')->select('data->name as name')->whereJsonContainsKey('data->nested->key')->whereJsonLength('data->items', '>', 1);
        $queries['contains'] = $db->table('users')->whereJsonContains('data->items', ['a', 'b']);
    }
    if ((int) $v >= 23) {
        $queries['vector'] = $db->table('docs')->select('id')->selectVectorDistance('embedding', [1, 2, 3], 'distance')->whereVectorDistanceLessThan('embedding', [4, 5, 6], 0.5)->orderByVectorDistance('embedding', [4, 5, 6]);
    }
    foreach ($queries as $key => $query) {
        $cases[$v][$key] = [$query->toSql(), $query->getBindings()];
    }
    $grammar = $db->getQueryGrammar();
    $table = $db->table('jobs');
    $values = [['id' => 1, 'name' => 'alpha'], ['id' => 2, 'name' => 'beta']];
    $bindings = [1, 'alpha', 2, 'beta'];
    $cases[$v]['insert'] = [$grammar->compileInsert($table, $values), $bindings];
    $cases[$v]['merge'] = [$grammar->compileUpsert($table, $values, ['id'], ['name']), $bindings];
    $cases[$v]['ignore'] = [$grammar->compileInsertOrIgnore($table, $values), $bindings];
    $cases[$v]['proc'] = [$db->createSqlFromProcedure('pkg.run', ['id' => 1, 'name' => 2], ':cursor'), []];
    $db->useDefaultSchemaGrammar();
    $b = new OracleBlueprint($db, 'jobs', function (Blueprint $t) {
        $t->create();
        $t->id();
        $t->string('name', 50);
        $t->json('settings')->nullable();
        $t->binary('payload')->nullable();
    });
    $cases[$v]['ddl'] = [$b->toSql()[0], []];
    if ((int) $v >= 19) {
        $cases[$v]['jsonUpdate'] = [$grammar->compileUpdate($db->table('jobs')->where('id',7), ['settings->theme' => true]), ['true', 7]];
    }
}
echo json_encode($cases, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES | JSON_THROW_ON_ERROR),PHP_EOL;
