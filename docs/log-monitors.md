# Monitor HTTP server errors in NOVABASE Studio

Go to **Studio → Observability → Log monitors**. Create a monitor with one of two metrics:

- **HTTP 5xx count:** Number of logged requests that returned 500 through 599.
- **HTTP 5xx rate:** Percentage of logged requests that returned 500 through 599.

Pick a threshold, a moving window from 1 to 60 minutes, and a minimum request count. Use a minimum count for percentage alerts so one failure in a quiet period does not look like a sustained spike. Use **Evaluate now** to check immediately or let the built-in cron run once a minute. Up to 25 monitors can be saved on an instance.

| State | Meaning |
| --- | --- |
| Not evaluated | The monitor has no stored result. |
| Firing | The metric is at or above the threshold and enough requests were recorded. |
| Healthy | Enough requests were recorded and the metric is below the threshold. |
| No data | No requests or too few requests; an earlier firing state does not count as recovered. |
| Paused | The monitor is disabled and isn't evaluated. The previous result remains available. |

Evaluations use the instance's saved request logs, not browser traffic or a separate analytics service. They exclude the latest five seconds to allow log writes to settle. Requests excluded by log settings or by the server's activity logger are not counted. If request logging is turned off, scheduled checks stop and **Evaluate now** returns an error. There are no external notifications in this release.

Superusers can also manage records via `/api/collections/_nb_log_monitors/records` and evaluate enabled monitors with `POST /api/novabase/log-monitors/evaluate`. The state and evaluation timestamps are managed by the server. Keep one NOVABASE server responsible for monitoring its log database; monitors are not a distributed alerting system.
