# Quiet profile for Android phone hosting

Set `NOVABASE_QUIET=1` when starting `serve`. This option works on Linux as well, so you can verify the same setting on a disposable copy before using it on a phone. The default is `0` (unchanged server behavior). There is no root requirement, device permission, or automatic change to CPU limits. Quiet mode does not suspend request handling, realtime subscriptions, call signaling or active media.

```sh
GOMAXPROCS=1 NOVABASE_ANDROID=1 NOVABASE_QUIET=1 \
  ./novabase serve --hooksPool=2 --hooksWatch=false
```

Use the existing `--dir` and listen flags of each instance. The example host settings remain independent of quiet mode. No special network configuration is implied. For native Android, use the Android ARM64 build. A Linux compatibility environment may require the Linux ARM64 binary instead; check the target ABI and its launcher.

## Runtime settings

These overrides apply only while `NOVABASE_QUIET=1`; they do not rewrite Studio settings or the data directory's stored configuration.

| Variable | Quiet default | Other values |
| --- | --- | --- |
| `NOVABASE_QUIET` | `0` (off) | `1` turns it on. |
| `NOVABASE_QUIET_LOG_LEVEL` | `WARN` | A Go slog level, for example `INFO`, `WARN` or `ERROR`. Successful request logs are `INFO` and skipped before building their log record by default. Request errors, including HTTP 4xx and 5xx responses sent directly by a handler, are `ERROR`. |
| `NOVABASE_QUIET_LOG_RETENTION_DAYS` | Inherit Studio `logs.maxDays` | Integer `0`–`365`. `0` prevents new DB log writes; the next retention pass can remove existing log rows. Choose a shorter retention only if you intend to remove older logs. This does not change the stored setting. |
| `NOVABASE_QUIET_LOG_IP` | `0` | `1` includes IP addresses in request logs. This has no effect on authentication, throttling or trusted-proxy rules. |
| `NOVABASE_QUIET_LOG_BATCH_SIZE` | `200` | Integer `1`–`1000`. Once this many eligible entries accumulate, a batch can write without waiting for the timer. |
| `NOVABASE_QUIET_LOG_BATCH_DELAY` | `5s` | Go duration `1s`–`1m`. Starts on the first queued entry and is rounded up by less than five seconds. A graceful stop flushes the remaining batch. A hard kill can lose buffered logs. |

Request-log streams and monitors see only eligible entries. If a request-rate monitor needs successful requests in its denominator, set the level to `INFO` or leave the profile off for that instance. Redaction and the server's authorization checks remain in effect.

## Maintenance schedule

Quiet maintenance that can wait uses one shared timer per process. The next real deadline arms it, rounded up by less than five seconds; the scheduler does not tick when no deadline is queued. State and configuration changes can request work immediately. Timer bounds below are **dispatch bounds** during ordinary operation on an awake, healthy host with no worker backlog. They do not include time spent in SQLite or a network call, time while the process is asleep or stopped, time under storage failure or retry backoff, or time waiting for worker capacity. Foreground checks such as expiry, auth, lockouts and access controls do not wait for cleanup. Live clients, explicitly configured functions, mail, active network sessions, Calls keepalives and other independent subsystems can still wake the process.

| Work | Quiet cadence and wake trigger | Maximum scheduled delay |
| --- | --- | --- |
| Presence | Join/leave and access reconciliation are immediate. Last-seen checkpoint runs each minute while a room has active members. History and expired leases are cleaned hourly at :11 while there is retained state. | Up to 65 seconds between eligible checkpoints; up to 1 hour and 5 seconds for the history sweep. Leases are checked on access. |
| Queues | Restore due state once at startup. Committed job/queue changes and worker completion wake the dispatcher. Future jobs, retries and expired leases have their own due times. Pull queues still use their pull API. Completed-job retention sweeps hourly at :17. | No intentional wait for ready work if a worker is free; less than 5 seconds after a future due time; up to 1 hour and 5 seconds for retention sweep. |
| Workflows | Committed start, approval, queue completion and free function worker wake immediately. A sleeping step or a recoverable function lease arms a deadline; approvals without an answer do not poll. Terminal history sweeps hourly at :23. | No intentional wait for a ready step with capacity; less than 5 seconds after a scheduled ready time; up to 1 hour and 5 seconds for retention sweep. |
| Push | Startup loads the outbox once. Committed campaigns and sends wake dispatch. Scheduled campaigns, retries and leases wake at their exact due time instead of being rounded, to preserve immediate-only delivery windows. Audit/subscription retention runs hourly at :17 while rows exist. Restore-paused dispatch never sends and checks the hold only if delivery is pending. | No intentional wait for new/due work; up to 1 hour and 5 seconds for retention sweep; up to 10 seconds between checks of a hold with pending work. |
| Auth guard | First eligible request schedules in-memory cleanup for `last seen + 2 × window` or lock expiry, whichever is later. Recomputes from existing entries only. Lockouts still take effect on the request path. | Less than 5 seconds beyond the entry's cleanup eligibility. |
| Live telemetry cleanup | An existing or newly created debug session enables the minute sweep. No debug session, no recurring cleanup. | Up to 65 seconds after expiry for physical cleanup; expiry is enforced on use. |
| TTL | A configured rule enables minute sweeps; adding the rule also sweeps immediately. | Up to 65 seconds after the stored expiry, for enabled rules. |
| Storage lifecycle | An enabled lifecycle rule enables cleanup every 10 minutes. No enabled rule, no cleanup timer. Manual sweep and preview remain available. | Up to 10 minutes and 5 seconds to start a sweep. Existing scan caps and continuation behavior still apply to large stores. |
| File-version cleanup | Hourly at :29 when `NOVABASE_FILE_VERSION_FIELD` sets a field; otherwise the plugin is off. | Up to 1 hour and 5 seconds after an untracked file reaches its 24-hour cleanup age. |
| Upload cleanup | Hourly at :17 when an upload exists. Startup checks for previous upload metadata; creation/finish/deletion updates the gate. | Up to 1 hour and 5 seconds after upload cleanup eligibility. |
| Crash sweep | Reports and group state activate cleanup hourly at :23 while there are aggregation rows or resolved groups. | Up to 1 hour and 5 seconds to start a retention sweep. |
| Rate limiter cleanup | First matching request arms a 30-minute maintenance slot, continuing only while client state remains. Throttling itself is immediate. | Up to 30 minutes and 5 seconds after an entry becomes eligible for cleanup. |
| Cron | User/extension jobs retain their original calendar expression and timezone. Registration schedules the next matching slot, not a repeating poll. | Less than 5 seconds after a due slot under normal conditions. Missed slots while stopped are not replayed. |
| Log streams | Successful DB log writes wake delivery; a saved stream or existing spool is checked at startup. Retries follow stored deadlines; retained spool rows get hourly age cleanup. | No intentional extra wait after a log batch commits when a worker is free; less than 5 seconds beyond a retry deadline; up to 1 hour and 5 seconds beyond spool age eligibility. |
| Point-in-time recovery | Disabled without `NOVABASE_PITR_DIR`. An explicitly configured archive syncs at startup and at the next 5-second slot after each completed attempt. It also captures raw SQLite commits, which may bypass application hooks. | Up to 5 seconds to start the next attempt after the previous one completes; a sync attempt may itself take up to 20 seconds. Verify the last successful archive time independently. |
| WAL maintenance | SQLite's write-triggered autocheckpoint replaces the Turbo WAL polling loop and quiet mode skips the unconditional midnight optimize/checkpoint. With PITR configured, its archiver owns checkpoint coordination instead. | SQLite defaults apply (normally 1,000 pages); no promised wall-clock checkpoint during an idle period or if a reader prevents it. |

## Staging, upgrade and rollback

1. Stop the original instance cleanly. Take a verified copy of its whole data directory, including files, config, and any SQLite sidecars. Keep the old binary. Never point two running binaries at the same data directory.
2. Stage one instance on a separate disposable copy. Run the exact wrapper and flags intended for the host. Check auth, storage reads, realtime and Calls, then measure a quiet screen-off window with the host's own accounting. A Linux benchmark does not prove an Android phone's background survival.
3. Quiet mode adds no schema migration and does not rewrite saved settings. To turn the profile off, restart with `NOVABASE_QUIET=0`. To roll back the binary, stop the candidate and launch v0.1.9 on the staged directory without the quiet overrides. Verify data integrity and core endpoints. Compare against the untouched backup before promoting a staged copy. A rollback does not undo normal application writes or retention deletions.
4. If staging fails, use the verified backup with v0.1.9. Retain it independently of the data directory and do not overwrite the only copy when restoring.

The Linux verifier is `examples/local-testing/quiet_profile.py`. Its raw system-call traces are from separate `strace`-instrumented diagnostic runs, not the CPU measurements. It reports per-thread context switches and selected syscall counts as wake proxies, not kernel or device wakeup counters. Goroutine snapshots identify registered loops, not a per-function attribution of observed CPU time. Both measured binaries use the same fixture and environment for a given workload; desk/tenant fixtures are synthetic and do not contain customer data.
