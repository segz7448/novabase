# Turbo Engine X100, write path benchmark

1 CPU, 2 GB, load generator on the same machine. Real binaries. Table grows during the run (500 rows at start, 14k-39k at the end).

## Before (batch E build)
```
=== before (nbbin)
create c=1: conns=1 ok=4095 errors=0 req/s=682 p50=1.38ms p95=2.21ms p99=4.44ms max=19.85ms
create c=20: conns=20 ok=2833 errors=0 req/s=468 p50=28.97ms p95=40.18ms p99=707.86ms max=1.55014s
create c=100: conns=100 ok=2270 errors=0 req/s=367 p50=41.48ms p95=1.53672s p99=2.48352s max=3.70817s
create c=500: conns=500 ok=2410 errors=0 req/s=313 p50=51.55ms p95=7.24752s p99=7.59428s max=7.67821s
update 1 record c=20: conns=20 ok=1802 errors=0 req/s=297 p50=65.49ms p95=77.62ms p99=95.21ms max=101.83ms
mixed (reads list-20 c=40 + writes c=10, 8s):
  reads : conns=40 ok=259 errors=0 req/s=32 p50=1.44992s p95=1.58491s p99=1.59452s max=1.60332s
  writes: conns=10 ok=2118 errors=0 req/s=263 p50=37.18ms p95=43.26ms p99=57.95ms max=199.81ms
rows: 14226  RSS MB: 91
```
## After step 1 (FTS index keyed by rowid)
```
=== fts-fix (nbbin_w1)
create c=1: conns=1 ok=7319 errors=0 req/s=1220 p50=670µs p95=1.48ms p99=3.57ms max=18.57ms
create c=20: conns=20 ok=6973 errors=0 req/s=1159 p50=11.36ms p95=19.35ms p99=290.24ms max=775.51ms
create c=100: conns=100 ok=6901 errors=0 req/s=1133 p50=11.97ms p95=245.85ms p99=2.79715s max=3.99368s
create c=500: conns=500 ok=8377 errors=0 req/s=1356 p50=340.16ms p95=916.86ms p99=1.56253s max=1.67142s
update 1 record c=20: conns=20 ok=10008 errors=0 req/s=1665 p50=10.92ms p95=17.68ms p99=20.15ms max=24.45ms
mixed (reads list-20 c=40 + writes c=10, 8s):
  reads : conns=40 ok=806 errors=0 req/s=100 p50=436.42ms p95=476.26ms p99=492.4ms max=516.96ms
  writes: conns=10 ok=7318 errors=0 req/s=914 p50=9.54ms p95=16.11ms p99=22.75ms max=223.39ms
rows: 37388  RSS MB: 174
```
## After step 2 (+ background WAL checkpoints), final
```
=== walbg (nbbin_w2)
create c=1: conns=1 ok=7569 errors=0 req/s=1261 p50=660µs p95=1.23ms p99=1.88ms max=28.77ms
create c=20: conns=20 ok=7498 errors=0 req/s=1246 p50=10.76ms p95=30.09ms p99=205.52ms max=545.2ms
create c=100: conns=100 ok=7329 errors=0 req/s=1213 p50=11.65ms p95=495.13ms p99=886.14ms max=1.37068s
create c=500: conns=500 ok=9000 errors=0 req/s=1440 p50=336.7ms p95=476.44ms p99=530.03ms max=694.88ms
update 1 record c=20: conns=20 ok=10129 errors=0 req/s=1686 p50=10.53ms p95=18.63ms p99=36.63ms max=77.26ms
mixed (reads list-20 c=40 + writes c=10, 8s):
  reads : conns=40 ok=1109 errors=0 req/s=137 p50=330.01ms p95=440.07ms p99=489.56ms max=534.93ms
  writes: conns=10 ok=7204 errors=0 req/s=894 p50=9.23ms p95=16.22ms p99=65.31ms max=164.06ms
rows: 39100  RSS MB: 178
```

## Kept prepared statements

Each database connection keeps up to 64 of the SELECT, INSERT, UPDATE and DELETE
statements it has prepared and runs them again with new values, so SQLite does
not parse and plan them on every request. Results, locking and durability are
unchanged, and SQLite replans a kept statement itself after a schema change.
Set `NOVABASE_STMT_CACHE=0` to turn it off.

On one 2 CPU Linux machine, `examples/local-testing/turbobench` (3 s per
scenario, three alternating runs, same binary with the setting off and on):

| Workload | Off, req/s | On, req/s |
| --- | --- | --- |
| create, 1 client | 576-588 | 798-845 |
| create, 20 clients | 829-909 | 1168-1189 |
| update, 20 clients | 981-1065 | 1360-1465 |
| reads in mixed load, 20 clients | 2624-2758 | 3672-3806 |

Writes inside the mixed load stayed level (121-149 off, 135-149 on). Peak memory
under 20 concurrent writers rose from about 119 MB to 134 MB.

## WAL checkpoint stress run

Run `go run ./examples/local-testing/turbobench -bin /path/to/novabase -workloads stress`.
For the same run with SQLite's default writer-side checkpoints, add
`-env NB_WAL_BG=0`. The benchmark uses a fresh database, creates with 64 and
256 concurrent clients, then runs 64 uncached readers alongside 64 writers. It
checks the stored row count against acknowledged creates after each workload.

Three alternating 4-second runs per mode on a 2-CPU Linux machine, load generator
and server on the same machine, `synchronous=NORMAL` in both modes:

| Workload | Writer-side, req/s | Background, req/s | Writer-side p95, ms | Background p95, ms |
| --- | ---: | ---: | ---: | ---: |
| 64 writers | 1161-1204 | 1196-1260 | 64-70 | 79-83 |
| 256 writers | 1171-1198 | 1261-1288 | 245-258 | 223-250 |
| Mixed, reads | 3990-4283 | 4079-4258 | 50-57 | 46-52 |
| Mixed, writes | 62-78 | 54-64 | 1485-1777 | 1344-1852 |

No request failed and the row counts matched in all six runs. Background
checkpointing helped throughput with 256 simultaneous creates, but did not
improve every workload. In particular, mixed writes still queue behind the
single writer. These results measure concurrent clients and checkpoint scheduling,
not parallel commits or an asynchronous page I/O implementation.
