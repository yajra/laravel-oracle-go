<?php

use Illuminate\Database\Schema\Blueprint;
use Illuminate\Support\Facades\Schema;
use Yajra\Oci8\Tests\MultiBlob;
use Yajra\Oci8\Tests\TestCase;

/**
 * Invoked by TestLivePHPModels against an isolated Laravel OCI8 checkout.
 * The Go test supplies a disposable table name and connection on stdin.
 */
final class OracleModelTest extends TestCase
{
    public function test_shared_models(): void
    {
        $phase = getenv('ORACLE_MODEL_PHASE');
        if (! in_array($phase, ['seed', 'respond'], true)) {
            $this->markTestSkipped('Run TestLivePHPModels from Go.');
        }

        $input = json_decode(stream_get_contents(STDIN), true, 512, JSON_THROW_ON_ERROR);
        $table = $input['table'];
        $this->assertMatchesRegularExpression('/^OG_[A-Z0-9]{10}$/', $table);
        config(['database.default' => 'oracle', 'database.connections.oracle' => $this->oracleConfig($input['connection'])]);
        $rows = (new MultiBlob)->setTable($table)->newQuery();

        if ($phase === 'seed') {
            Schema::create($table, function (Blueprint $t) {
                $t->increments('id');
                $t->binary('blob_1')->nullable();
                $t->binary('blob_2')->nullable();
                $t->integer('status');
                $t->timestamps();
            });
            $row = $rows->create(['status' => 1, 'blob_1' => ['PHP', 'Café ✓'], 'blob_2' => ['α', 'β']]);
            $this->assertSame(1, (int) $row->id);
            $this->assertSame(['PHP', 'Café ✓'], $row->fresh()->blob_1);

            return;
        }

        $all = $rows->orderBy('id')->get();
        $this->assertCount(2, $all);
        $this->assertSame(2, (int) $all[0]->status);
        $this->assertSame(['updated in Go', '漢字'], $all[0]->blob_1);
        $this->assertSame(['α', 'β'], $all[0]->blob_2);
        $this->assertSame(2, (int) $all[1]->id);
        $this->assertSame(['created in Go'], $all[1]->blob_1);
        $this->assertSame(['😊'], $all[1]->blob_2);
        $all[1]->blob_2 = ['confirmed in PHP'];
        $all[1]->status = 4;
        $all[1]->save();
    }
}
