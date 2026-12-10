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

Evaluations use the instance's saved request logs, not browser traffic or a separate analytics service. They exclude the latest five seconds to allow log writes to settle. Requests excluded by log settings or by the server's activity logger are not counted. If request logging is turned off, scheduled checks stop and **Evaluate now** returns an error.

Superusers can also manage records via `/api/collections/_nb_log_monitors/records` and evaluate enabled monitors with `POST /api/novabase/log-monitors/evaluate`. The state and evaluation timestamps are managed by the server. Keep one NOVABASE server responsible for monitoring its log database; monitors are not a distributed alerting system.

## Notifications and delivery history

Monitor notifications are off by default. Firing and confirmed recovery still appear in **Notification history** with **No destination**. Repeated evaluations do not create copies of an open incident or treat missing traffic as recovery.

To enable delivery, a superuser can explicitly create a dedicated `monitor-notify.*` queue with an approved handler, then select that name on the monitor. Reuse NOVABASE's queue handlers: pull for a worker that acknowledges or fails jobs, function for an internal notification function, or webhook for an approved receiver. A job contains the monitor name, transition and metric summary, not raw request logs. Set and verify the queue's target before selecting it. Do not repoint a queue that has pending or running alerts: those jobs are processed by its current handler. Clearing the monitor's choice stops new jobs; handle any jobs already queued separately.

Studio shows the latest 50 transitions from the past seven days, attempts and the latest outcome. **Delivered to handler** means the queue received a worker acknowledgement or a successful handler response; it is not a receipt from a person. Retries may repeat delivery, so downstream workers should deduplicate using `notificationId`. Failed and missing-queue outcomes stay visible. Superusers can read the same history from `GET /api/novabase/log-monitors/notifications`.
