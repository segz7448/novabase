#!/usr/bin/env python3
"""Soak a disposable NOVABASE binary over loopback (Linux, Python stdlib only)."""

import argparse
from collections import Counter, defaultdict
from concurrent.futures import ThreadPoolExecutor
import http.client
import json
import math
from pathlib import Path
import secrets
import socket
import subprocess
import tempfile
import threading
import time
from urllib.request import ProxyHandler, build_opener, install_opener

from smoke import HOST, Instance, expect

RECORDS = '/api/collections/soak_records/records'
WORKERS = 8
INTERVAL = 0.5
TIMEOUT = 5
MIB = 1024 ** 2
MAX_RSS = 1024 * MIB
MAX_RSS_GROWTH = 256 * MIB
MAX_DATA = 512 * MIB
P95_LIMIT_MS = 500


def seed(server, admin):
    email = 'soak-user@example.test'
    password = secrets.token_hex(20)
    server.request('POST', '/api/collections/users/records', {
        'email': email, 'password': password, 'passwordConfirm': password,
    }, token=admin)
    token = server.auth('users', email, password)
    member = '@request.auth.id != ""'
    server.request('POST', '/api/collections', {
        'name': 'soak_records', 'type': 'base',
        'fields': [{'name': 'value', 'type': 'text', 'required': True}],
        **{f'{operation}Rule': member for operation in ('list', 'view', 'create', 'update', 'delete')},
    }, token=admin)
    ids = [server.request('POST', RECORDS, {'value': f'seed-{i}'}, token=token)['id']
           for i in range(WORKERS)]
    return token, ids


def worker(port, token, record, number, start, stop_at, stop):
    conn = http.client.HTTPConnection(HOST, port, timeout=TIMEOUT)
    headers = {'Authorization': token, 'Content-Type': 'application/json'}
    samples, errors = defaultdict(list), Counter()
    cycles = 0

    def call(operation, method, path, check, payload=None, status=200):
        began = time.monotonic()
        conn.request(method, path, json.dumps(payload) if payload is not None else None, headers)
        response = conn.getresponse()
        body = response.read(65537)
        expect(response.status == status, f'{operation}: HTTP {response.status}, expected {status}')
        expect(len(body) <= 65536, f'{operation}: oversized response')
        expect(check(json.loads(body) if body else None), f'{operation}: field or response mismatch')
        samples[operation].append((time.monotonic() - began) * 1000)

    target = f'{RECORDS}/{record}'
    due = start + number * INTERVAL / WORKERS
    try:
        for step in range(math.ceil((stop_at - start) / INTERVAL)):
            if stop.wait(max(0, due - time.monotonic())) or time.monotonic() >= stop_at:
                break
            value = f'worker-{number}-iteration-{step}'
            try:
                if step % 10 == 0:
                    ids = []
                    def check_created(row):
                        ids.append(row['id'])
                        return row['value'] == value and bool(ids[0])
                    call('create', 'POST', RECORDS, check_created, {'value': value})
                    call('delete', 'DELETE', f'{RECORDS}/{ids[0]}', lambda body: body is None, status=204)
                elif step % 2:
                    call('update', 'PATCH', target, lambda row: row['id'] == record and row['value'] == value, {'value': value})
                    call('view', 'GET', target, lambda row: row['id'] == record and row['value'] == value)
                else:
                    call('list', 'GET', f'{RECORDS}?perPage={WORKERS}&skipTotal=true',
                         lambda page: len(page['items']) == WORKERS and all(row.get('id') and row.get('value') for row in page['items']))
                cycles += 1
            except (OSError, http.client.HTTPException, RuntimeError, ValueError, KeyError, TypeError) as error:
                # Do not log response bodies, credentials or server logs to public CI.
                label = str(error) if isinstance(error, RuntimeError) else type(error).__name__
                errors[label] += 1
                conn.close()
                if errors.total() >= 3:
                    stop.set()
            due = max(due + INTERVAL, time.monotonic())
    finally:
        conn.close()
    return samples, errors, cycles


def resources(process, root):
    status = Path(f'/proc/{process.pid}/status').read_text()
    rss = int(next(line.split()[1] for line in status.splitlines() if line.startswith('VmRSS:'))) * 1024
    used = 0
    for path in root.rglob('*'):
        try:
            if path.is_file():
                used += path.stat().st_size
        except FileNotFoundError:
            continue  # SQLite may remove a journal while sampling.
    return rss, used


def percentile(values, fraction):
    return values[math.ceil(len(values) * fraction) - 1]


def exercise(server, process, root, token, ids, seconds):
    stop = threading.Event()
    failures, totals, errors, readings = [], defaultdict(list), Counter(), []
    start = time.monotonic() + 0.5
    deadline = start + seconds
    next_sample = start
    warmup = min(seconds / 4, 60)
    cycles = 0
    print(f'Starting {seconds}s of authenticated, loopback-only CRUD ({WORKERS} workers).', flush=True)
    with ThreadPoolExecutor(max_workers=WORKERS) as pool:
        futures = [pool.submit(worker, server.port, token, record, i, start, deadline, stop)
                   for i, record in enumerate(ids)]
        while True:
            now = time.monotonic()
            if now >= next_sample or stop.is_set():
                if process.poll() is not None:
                    failures.append(f'Server exited during the test (code {process.returncode}).')
                    stop.set()
                    break
                try:
                    rss, used = resources(process, root)
                except (OSError, StopIteration, ValueError):
                    failures.append('Could not sample server resources.')
                    stop.set()
                    break
                elapsed = max(0, now - start)
                readings.append((elapsed, rss, used))
                print(f'{elapsed:6.1f}s | server RSS {rss / MIB:.1f} MiB | data {used / MIB:.1f} MiB', flush=True)
                if rss > MAX_RSS or used > MAX_DATA:
                    failures.append('Server RSS or data size exceeded its bound.')
                    stop.set()
                next_sample = min(deadline, now + 30, start + warmup) if elapsed < warmup else min(deadline, now + 30)
            if now >= deadline or stop.is_set():
                break
            stop.wait(max(0, min(next_sample, deadline) - time.monotonic()))
        elapsed = max(0, min(time.monotonic(), deadline) - start)
        for result in futures:
            samples, failures_for_worker, completed = result.result()
            cycles += completed
            errors.update(failures_for_worker)
            for operation, values in samples.items():
                totals[operation].extend(values)

    if elapsed < seconds - 0.1:
        failures.append('Sustained load ended early.')
    if errors:
        failures.extend(f'{count} failed request sequence(s): {reason}.' for reason, count in errors.items())
    successes = sum(map(len, totals.values()))
    if cycles < seconds * WORKERS / INTERVAL * 0.75:
        failures.append('Throughput fell below 75% of the worker cycle rate.')
    lines = [f'## NovaBase soak: {elapsed:.1f} / {seconds}s', '',
             f'**{successes:,} successful requests** in {cycles:,} completed cycles; {errors.total():,} failed cycles.', '',
             '| Operation | Successes | p50 (ms) | p95 (ms) | p99 (ms) |', '|---|---:|---:|---:|---:|']
    for operation in ('list', 'view', 'create', 'update', 'delete'):
        values = sorted(totals[operation])
        if not values:
            failures.append(f'No successful {operation} requests.')
            continue
        p50, p95, p99 = (percentile(values, rank) for rank in (0.50, 0.95, 0.99))
        lines.append(f'| {operation} | {len(values):,} | {p50:.2f} | {p95:.2f} | {p99:.2f} |')
        if p95 > P95_LIMIT_MS:
            failures.append(f'{operation} p95 exceeded {P95_LIMIT_MS} ms.')
    if readings:
        warm_rss = next((rss for tick, rss, _ in readings if tick >= warmup), readings[0][1])
        peak_rss = max(rss for _, rss, _ in readings)
        peak_data = max(used for _, _, used in readings)
        growth = max(0, readings[-1][1] - warm_rss)
        if growth > MAX_RSS_GROWTH:
            failures.append('End-of-test RSS grew by more than 256 MiB after warmup.')
        lines.extend(['', f'Peak server RSS: **{peak_rss / MIB:.1f} MiB**. Peak temporary files: **{peak_data / MIB:.1f} MiB**.',
                      f'End-of-test RSS increase after warmup: **{growth / MIB:.1f} MiB**.'])
    try:
        expect(process.poll() is None, 'NovaBase process did not survive the test')
        server.request('GET', '/api/health')
        page = server.request('GET', RECORDS, token=token)
        expect({row['id'] for row in page['items']} == set(ids) and page['totalItems'] == len(ids),
               'final collection does not match the original seeded record IDs')
    except (RuntimeError, OSError, ValueError, KeyError, TypeError):
        failures.append('Post-run health or collection integrity check failed.')
    lines.extend(['', '**FAIL**' if failures else '**PASS**', *[f'- {failure}' for failure in failures]])
    return lines, bool(failures)


def run(binary, seconds):
    email, password = 'soak-admin@example.test', secrets.token_hex(20)
    with tempfile.TemporaryDirectory(prefix='novabase-soak-') as temp:
        root = Path(temp)
        data = root / 'data'
        # Do not inherit SDK, plugin, or production configuration from the shell.
        env = {'HOME': temp, 'TMPDIR': temp, 'TZ': 'UTC'}
        options = ['--dir', str(data), '--hooksWatch=false']
        setup = subprocess.run([str(binary), 'superuser', 'upsert', email, password, *options],
                               cwd=root, env=env, capture_output=True, timeout=30)
        expect(setup.returncode == 0, 'Failed to initialize the temporary instance.')
        with socket.socket() as sock:
            sock.bind((HOST, 0))
            port = sock.getsockname()[1]
        with (root / 'server.log').open('wb') as sink:
            process = subprocess.Popen([str(binary), 'serve', *options, '--http', f'{HOST}:{port}'],
                                       cwd=root, env=env, stdout=sink, stderr=subprocess.STDOUT)
            try:
                server = Instance(port)
                for _ in range(60):
                    expect(process.poll() is None, 'Temporary server exited during startup.')
                    try:
                        server.request('GET', '/api/health')
                        break
                    except OSError:
                        time.sleep(0.1)
                else:
                    raise RuntimeError('Temporary server did not become healthy.')
                token, ids = seed(server, server.auth('_superusers', email, password))
                return exercise(server, process, root, token, ids, seconds)
            finally:
                if process.poll() is None:
                    process.terminate()
                    try:
                        process.wait(timeout=5)
                    except subprocess.TimeoutExpired:
                        process.kill()
                        process.wait()


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('binary', type=Path)
    parser.add_argument('--seconds', type=int, default=1800)
    parser.add_argument('--summary', type=Path)
    args = parser.parse_args()
    if not 5 <= args.seconds <= 3600:
        parser.error('--seconds must be between 5 and 3600')
    install_opener(build_opener(ProxyHandler({})))  # The fixture uses loopback even with proxy env set.
    try:
        lines, failed = run(args.binary.resolve(strict=True), args.seconds)
    except (RuntimeError, OSError, ValueError, KeyError, subprocess.TimeoutExpired) as error:
        reason = str(error) if isinstance(error, RuntimeError) else type(error).__name__
        lines, failed = ['## NovaBase soak', '', f'**FAIL:** {reason}'], True
    report = '\n'.join(lines) + '\n'
    print(report)
    if args.summary:
        with args.summary.open('a', encoding='utf-8') as summary:
            summary.write(report)
    return int(failed)


if __name__ == '__main__':
    raise SystemExit(main())
