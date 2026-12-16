<?php

use Illuminate\Database\Schema\Blueprint;
use Yajra\Oci8\Connectors\OracleConnector;
use Yajra\Oci8\Oci8Connection;
use Yajra\Oci8\Schema\OracleBlueprint;
use Yajra\Oci8\Tests\MultiBlob;

if (PHP_SAPI !== 'cli') {
    exit(2);
}

if (! isset($argv[1]) || ! is_file($argv[1])) {
    fwrite(STDERR, "Run php testdata/reference.php /path/to/laravel-oci8/vendor/autoload.php\n");
    exit(2);
}

require $argv[1];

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
    $cases[$v]['linkedKey'] = [(new MultiBlob)->setTable('users@remote')->getQualifiedKeyName(), []];
    $cases[$v]['cluster'] = [$dsn->dsn([...$config, 'host' => 'db, db2', 'service_name' => 'service', 'load_balance' => 'no']), []];
    $orders = $db->table('orders')->select('user_id')->where('status', 'open');
    $score = $db->table('scores')->select('score')->whereColumn('user_id', 'users.id')->where('status', 'published');
    $queries = [
        'rightJoin' => $db->table('users')->select('orders.id')->rightJoin('orders', 'orders.user_id', '=', 'users.id'),
        'rightJoinSub' => $db->table('users')->select('o.user_id')->rightJoinSub($orders, 'o', 'o.user_id', '=', 'users.id'),
        'crossJoin' => $db->table('users')->select('users.id', 'orders.id as order_id')->crossJoin('orders'),
        'moreFilters' => $db->table('users')->whereNotNull('name')->orWhereIn('id', [7, 8])->orWhereNotIn('id', [9, 10])->orWhereRaw('score > ?', [20]),
        'orGroup' => $db->table('users')->where('id', 3)->orWhere(fn ($q) => $q->where('status', 'active')->whereNotNull('name')),
        'sharedLock' => $db->table('users')->where('id', 4)->sharedLock(),
        'plainUnion' => $db->table('users')->select('id')->union($db->table('staff')->select('id')),
        'groupLimit' => $db->table('users')->select('id', 'name')->orderBy('id')->groupLimit(2, 'team_id')->offset(1),
        'subselect' => $db->table('users')->select('id')->selectSub($score, 'score')->where('active', 1),
        'betweenSub' => $db->table('users')->whereBetween($score, [10, 20])->orderBy('id'),
        'whereExists' => $db->table('users')->whereExists($orders),
        'whereNotExists' => $db->table('users')->whereNotExists($orders),
        'whereInSub' => $db->table('users')->whereIn('id', $orders),
        'joinSub' => $db->table('users')->joinSub($orders, 'o', 'o.user_id', '=', 'users.id')->where('active', 1),
        'leftJoinSub' => $db->table('users')->leftJoinSub($orders, 'o', 'o.user_id', '=', 'users.id'),
        'crossJoinSub' => $db->table('users')->crossJoinSub($orders, 'o'),
        'fromSub' => $db->query()->fromSub($orders, 'o')->select('o.user_id')->where('o.user_id', '>', 2),
        'integerIn' => $db->table('users')->whereIntegerInRaw('id', [-1, 4, 500]),
        'integerNotIn' => $db->table('users')->whereIntegerNotInRaw('id', [2, 4, 8]),
        'prefix' => (new Oci8Connection(fn () => null, '', 'p_', $config))->table('users as u')->select('u.id', 'u.name'),
        'whereBetween' => $db->table('users')->whereBetween('age', [30, 60]),
        'whereNotBetween' => $db->table('users')->whereNotBetween('age', [10, 20]),
        'lockAll' => $db->table('users')->select('email')->where('active', 1)->lockForUpdate(),
        'distinct' => $db->table('users')->distinct()->select('id', 'name')->orderBy('id'),
        'regexCase' => $db->table('users')->where('name', '!~', 'foo')->where('email', '!~*', 'test'),
        'likeSensitive' => $db->table('users')->whereLike('name', 'a%', true),
        'likeNegative' => $db->table('users')->whereNotLike('name', 'a%'),
        'random' => $db->table('users')->inRandomOrder(),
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
        $queries['lateral'] = $db->table('users')->joinLateral($orders, 'o');
        $queries['leftLateral'] = $db->table('users')->leftJoinLateral($orders, 'o');
        $queries['json'] = $db->table('users')->select('data->name as name')->whereJsonContainsKey('data->nested->key')->whereJsonLength('data->items', '>', 1);
        $queries['notContains'] = $db->table('users')->whereJsonDoesntContain('data->items', 'abc');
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
    $alter = new OracleBlueprint($db, 'jobs', function (Blueprint $t) {
        $t->string('label', 50)->nullable();
        $t->date('due')->nullable();
    });
    $cases[$v]['alter'] = [$alter->toSql(), []];
    $types = new OracleBlueprint($db, 'people', function (Blueprint $t) {
        $t->create();
        $t->char('grade', 2);
        $t->string('name', 64);
        $t->nvarchar2('label', 30);
        $t->text('bio');
        $t->uuid('person_id');
        $t->ulid('ticket');
        $t->ipAddress('address');
        $t->macAddress('mac');
        $t->bigInteger('bigval');
        $t->integer('countval');
        $t->mediumInteger('midval');
        $t->smallInteger('smallval');
        $t->tinyInteger('tinyval');
        $t->float('fraction', 24);
        $t->double('amount');
        $t->decimal('price', 10, 2);
        $t->boolean('active')->default(true);
        $t->year('period')->useCurrent();
        $t->date('started')->useCurrent();
        $t->dateTime('logged')->useCurrent();
        $t->time('wake');
        $t->timestampTz('utc', 6)->nullable();
        $t->timestamps();
        $t->softDeletes();
    });
    $cases[$v]['columnTypes'] = [$types->toSql()[0], []];
    $tmp = new OracleBlueprint($db, 'jobs', function (Blueprint $t) {
        $t->create();
        $t->temporary();
        $t->integer('id');
    });
    $cases[$v]['temporary'] = [$tmp->toSql()[0], []];
    if ((int) $v >= 19) {
        $cases[$v]['jsonUpdate'] = [$grammar->compileUpdate($db->table('jobs')->where('id', 7), ['settings->theme' => true]), ['true', 7]];
    }
}
echo json_encode($cases, JSON_PRETTY_PRINT | JSON_UNESCAPED_SLASHES | JSON_THROW_ON_ERROR), PHP_EOL;
