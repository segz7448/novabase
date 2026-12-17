# Real-user speed

In **Studio > Operate > Real-user speed**, add a stream name (for example,
`checkout`), enable it and load NovaBase's first-party module on the pages you
want to measure. Nothing is collected on a fresh installation. The site and both
module and collection endpoint must share an origin. Use a reverse proxy with the
same origin if the page itself is not served by NovaBase, and preserve its Host
header. No hosted service, credentials, or third-party script is required.

```html
<script type="module">
  import { observeRealSpeed } from '/_/novabase/real-speed.mjs';
  observeRealSpeed({ stream: 'checkout', sampleRate: 0.1 });
</script>
```

Load the module early to capture early page events. With a strict Content Security
Policy, call it from your own first-party module instead of an inline script, and
allow the collection endpoint using `connect-src 'self'`. `sampleRate` ranges from
0 to 1 (default 1). Use greater rates for low-traffic pages and lower ones for busy
pages. Choose a small fixed set of names; do not use visitor or record IDs as
stream slugs. There can be up to 32 streams.

The module sends at most one sample per document on first hide or page exit. It
reports the metrics available in that browser: time to first byte (TTFB), largest
contentful paint (LCP), cumulative layout shift (CLS using session windows), and
an interaction latency estimate (INP based on browser Event Timing). INP needs an
interaction and browser support; its estimate may differ from a full Web Vitals
library. A missing metric is not counted as zero. Client transit or browser
shutdown can drop a sample. Results may reflect a sampled subset of your traffic,
not every visit or an automated performance benchmark.

The request includes a configured stream slug and integer metrics only. The
module respects Do Not Track and Global Privacy Control, sends no referrer or
credentials, and does not read or set cookies. No user IDs, IPs, full URLs, event
names, or raw events are stored by the feature. NovaBase's request activity and
trace middleware are excluded for the collection endpoint. If you add a reverse
proxy, check its own access logs independently.

Studio displays a p75 estimate (the upper boundary of its histogram bucket),
sample counts, percent at or below the good threshold, and a daily trend. Good
thresholds are TTFB ≤800 ms, LCP ≤2,500 ms, INP ≤200 ms, CLS ≤0.100. Results are
aggregated in SQLite by UTC day and retained for 30 days. Pausing a stream stops
new collection without erasing history; deleting it erases its aggregates.
The collection endpoint is public by design and globally rate limited. These
measurements are not suitable as an authenticated audit record or billing meter.
