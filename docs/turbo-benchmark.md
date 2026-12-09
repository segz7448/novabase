# Turbo Engine X100 benchmark (NovaBase)

Machine: 1 CPU, 2 GB RAM, load generator on the same machine, fd limit 4096. Real binaries, real HTTP.
BEFORE = shipped batch C binary (2fcbd56). AFTER = Turbo Engine X100 build.

## Standard suite (before)
```
/tmp/bench.sh: line 4: ulimit: open files: cannot modify limit: Operation not permitted
=== baseline (nbbin_base) 1 CPU, load generator on the same machine
health          c=50:   conns=50 ok=79845 errors=0 req/s=13290 p50=2.6ms p95=10.3ms p99=13.26ms max=39.33ms
view 1 record   c=50:   conns=50 ok=32600 errors=0 req/s=5424 p50=7.09ms p95=19.62ms p99=26.08ms max=242.76ms
list 100 rows   c=50:   conns=50 ok=4786 errors=0 req/s=791 p50=43.04ms p95=173.29ms p99=203.41ms max=234.1ms
list 100 rows   c=1000: conns=1000 ok=8619 errors=0 req/s=758 p50=1.27006s p95=3.81914s p99=5.3065s max=8.15887s
create record   c=20:   conns=20 ok=3455 errors=0 req/s=573 p50=33.09ms p95=49.44ms p99=87.88ms max=119.41ms
AI non-stream   c=50 (upstream 50ms): conns=50 ok=3235 errors=0 req/s=531 p50=96.37ms p95=119.68ms p99=149.73ms max=190.12ms
AI stream TTFB  c=20 (upstream first token at 100ms): conns=20 ok=240 errors=0 req/s=39 p50=101.55ms p95=116.67ms p99=120.38ms max=123.94ms
memory after run (RSS MB): 127
```
## Standard suite (after)
```
=== turbo (nbbin_turbo) 1 CPU, load generator on the same machine
health          c=50:   conns=50 ok=108213 errors=0 req/s=18013 p50=1.7ms p95=7.98ms p99=11.99ms max=40.05ms
view 1 record   c=50:   conns=50 ok=96432 errors=0 req/s=16020 p50=1.76ms p95=10.49ms p99=14.01ms max=30.58ms
list 100 rows   c=50:   conns=50 ok=79800 errors=0 req/s=13290 p50=2.29ms p95=12.02ms p99=16.34ms max=60.99ms
list 100 rows   c=1000: conns=1000 ok=162610 errors=0 req/s=16057 p50=8.68ms p95=454.29ms p99=834.52ms max=1.45444s
create record   c=20:   conns=20 ok=3413 errors=0 req/s=560 p50=20.77ms p95=84.18ms p99=426.63ms max=1.28967s
AI non-stream   c=50 (upstream 50ms): conns=50 ok=2139 errors=0 req/s=347 p50=136.83ms p95=223.44ms p99=261.46ms max=325.07ms
AI stream TTFB  c=20 (upstream first token at 100ms): conns=20 ok=240 errors=0 req/s=39 p50=101.45ms p95=154.68ms p99=157.35ms max=157.9ms
memory after run (RSS MB): 205
```
## Ceiling ramp (before)
```
=== ceiling base (nbbin_base)
AI nonstream temp=0 c=50: conns=50 ok=3341 errors=0 req/s=548 p50=95.71ms p95=107.31ms p99=120.78ms max=146.52ms
view-one c=1000: conns=1000 ok=61638 errors=0 req/s=7481 p50=6.97ms p95=142.31ms p99=3.83361s max=8.08989s
list-100 c=1000: conns=1000 ok=8105 errors=0 req/s=898 p50=998.16ms p95=3.1188s p99=4.57986s max=7.51906s
  RSS MB: 371
view-one c=2000: conns=2000 ok=58670 errors=0 req/s=7019 p50=7.3ms p95=2.54802s p99=3.71513s max=7.93778s
list-100 c=2000: conns=2000 ok=8568 errors=0 req/s=844 p50=2.04502s p95=5.46891s p99=8.1952s max=9.8298s
  RSS MB: 673
view-one c=3000: conns=3000 ok=58287 errors=0 req/s=6672 p50=7.77ms p95=2.95329s p99=5.18906s max=7.3767s
list-100 c=3000: conns=3000 ok=8855 errors=0 req/s=748 p50=2.98448s p95=8.75147s p99=11.13555s max=11.81104s
  RSS MB: 995
view-one c=3800: conns=3800 ok=60728 errors=0 req/s=6691 p50=7.45ms p95=4.56118s p99=7.42486s max=8.94728s
list-100 c=3800: conns=3800 ok=9604 errors=0 req/s=749 p50=3.32138s p95=11.53145s p99=12.20377s max=12.42043s
  RSS MB: 1148
```
## Ceiling ramp (after)
```
=== ceiling turbo (nbbin_turbo)
AI nonstream temp=0 c=50: conns=50 ok=7629 errors=0 req/s=1261 p50=9.08ms p95=17.78ms p99=1.54138s max=2.0773s
view-one c=1000: conns=1000 ok=160970 errors=0 req/s=19778 p50=7.2ms p95=339.64ms p99=451.17ms max=805.06ms
list-100 c=1000: conns=1000 ok=140872 errors=0 req/s=17485 p50=8.4ms p95=388.51ms p99=686.32ms max=1.2289s
  RSS MB: 823
view-one c=2000: conns=2000 ok=154158 errors=0 req/s=19037 p50=8.31ms p95=573.98ms p99=1.66841s max=1.78822s
list-100 c=2000: conns=2000 ok=125648 errors=0 req/s=15079 p50=9.29ms p95=863.54ms p99=1.85375s max=2.1766s
  RSS MB: 1086
view-one c=3000: conns=3000 ok=120670 errors=0 req/s=14250 p50=10.25ms p95=1.68663s p99=2.38718s max=2.55666s
list-100 c=3000: conns=3000 ok=66416 errors=0 req/s=7782 p50=16.49ms p95=2.90913s p99=3.73537s max=7.7374s
  RSS MB: 1130
view-one c=3800: conns=3800 ok=64219 errors=0 req/s=7205 p50=20.5ms p95=5.44482s p99=8.14196s max=8.56966s
list-100 c=3800: conns=3800 ok=58770 errors=0 req/s=6336 p50=24ms p95=4.75116s p99=8.0729s max=8.91922s
  RSS MB: 1256
```
