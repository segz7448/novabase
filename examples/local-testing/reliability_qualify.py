#!/usr/bin/env python3
"""Qualify a disposable NovaBase with mixed load and exact recovery evidence (Linux)."""

import argparse
import collections
import concurrent.futures
import http.client
import json
import math
import os
from pathlib import Path
import random
import secrets
import socket
import subprocess
import tempfile
import threading
import time

from smoke import HOST, expect

COLLECTION = 'qualification_counters'
RECORDS = f'/api/collections/{COLLECTION}/records'
NET = (OSError, http.client.HTTPException)


class Client:
    def __init__(self, port, token=None):
        self.conn = http.client.HTTPConnection(HOST, port, timeout=5)
        self.headers = {'Cache-Control': 'no-cache', 'Content-Type': 'application/json'}
        if token:
            self.headers['Authorization'] = token

    def request(self, method, path, data=None, etag=None):
        headers = self.headers | ({'If-Match': etag} if etag else {})
        self.conn.request(method, path, None if data is None else json.dumps(data), headers)
        with self.conn.getresponse() as response:
            raw = response.read()
            return response.status, response.getheader('ETag'), json.loads(raw) if raw else None

    def need(self, method, path, data=None, etag=None):
        status, version, item = self.request(method, path, data, etag)
        expect(status == 200, f'{method} {path}: HTTP {status}')
        return version, item

    def close(self):
        self.conn.close()


def writer(port, path, token, epoch, worker, released, cut, done):
    api = Client(port, token)
    known, unknown, conflicts, dropped_reads = set(), set(), 0, 0
    samples = collections.deque(maxlen=4096)
    released.wait()
    try:
        i = 0
        while not done.is_set():
            try:
                etag, row = api.need('GET', path + '?etag=1')
            except NET:
                if not cut.is_set():
                    raise
                dropped_reads += 1
                break
            expect(bool(etag), 'record version missing')
            ticket = f'{epoch}:{worker}:{i}'
            i += 1
            if done.is_set():
                break
            began = time.monotonic()
            try:
                status, _, result = api.request('PATCH', path, {'n': row['n'] + 1, 'ticket': ticket}, etag)
            except NET:
                if not cut.is_set():
                    raise
                unknown.add(ticket)
                break
            if status == 412:
                conflicts += 1
            else:
                expect(status == 200, f'write HTTP {status}')
                expect(result['n'] == row['n'] + 1 and result['ticket'] == ticket, 'write response does not match request')
                known.add(ticket)
                samples.append((time.monotonic() - began) * 1000)
    finally:
        api.close()
    return known, unknown, conflicts, dropped_reads, samples


def reader(port, path, token, released, cut, done):
    api = Client(port, token)
    samples = collections.deque(maxlen=4096)
    last, seen, dropped = -1, 0, 0
    released.wait()
    try:
        while not done.is_set():
            began = time.monotonic()
            try:
                _, row = api.need('GET', path)
            except NET:
                if not cut.is_set():
                    raise
                dropped += 1
                break
            expect(row['n'] >= last, 'an uncached read moved backward in one session')
            last = row['n']
            seen += 1
            samples.append((time.monotonic() - began) * 1000)
    finally:
        api.close()
    return seen, dropped, samples


def percentiles(values):
    values = sorted(values)
    expect(bool(values), 'latency sample is empty')
    return ', '.join(f'{values[math.ceil(len(values) * p)-1]:.2f}' for p in (.5, .95, .99))


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('binary', type=Path)
    parser.add_argument('--seconds', type=float, default=900, help='total load time, excluding recovery checks')
    parser.add_argument('--kills', type=int, default=12)
    parser.add_argument('--readers', type=int, default=16)
    parser.add_argument('--writers', type=int, default=8)
    args = parser.parse_args()
    if not 5 <= args.seconds <= 3600 or not 1 <= args.kills <= 60 or not 1 <= args.readers <= 128 or not 2 <= args.writers <= 128 or args.seconds / args.kills < .5:
        parser.error('use 5-3600 seconds, 1-60 kills, >=0.5 seconds per kill, 1-128 readers and 2-128 writers')
    binary = str(args.binary.resolve(strict=True))
    with tempfile.TemporaryDirectory(prefix='novabase-qualification-') as root:
        data = str(Path(root) / 'data')
        options = ['--dir', data, '--hooksWatch=false']
        env = {'HOME': root, 'TMPDIR': root, 'TZ': 'UTC', 'NOVABASE_CDC': COLLECTION, 'NOVABASE_CDC_BEFORE': '1'}
        identity, password = 'qualification@example.test', secrets.token_hex(20)
        subprocess.run([binary, 'superuser', 'upsert', identity, password, *options], cwd=root, env=env, check=True, capture_output=True, timeout=30)
        with socket.socket() as sock:
            sock.bind((HOST, 0))
            port = sock.getsockname()[1]

        def start():
            process = subprocess.Popen([binary, 'serve', *options, '--http', f'{HOST}:{port}'], cwd=root, env=env,
                                       stdout=subprocess.DEVNULL, stderr=subprocess.DEVNULL)
            began = time.monotonic()
            client = Client(port)
            try:
                while time.monotonic() - began < 15:
                    expect(process.poll() is None, 'server exited before health check')
                    try:
                        client.need('GET', '/api/health')
                        return process, (time.monotonic() - began) * 1000
                    except NET:
                        client.close()
                        time.sleep(.025)
                raise RuntimeError('server did not become healthy')
            except BaseException:
                if process.poll() is None:
                    process.kill()
                process.wait()
                raise
            finally:
                client.close()

        process, _ = start()
        clients = []
        try:
            guest = Client(port)
            clients.append(guest)
            _, auth = guest.need('POST', '/api/collections/_superusers/auth-with-password', {'identity': identity, 'password': password})
            token = auth['token']
            api = Client(port, token)
            clients.append(api)
            api.need('POST', '/api/collections', {'name': COLLECTION, 'type': 'base', 'fields': [
                {'name': 'n', 'type': 'number', 'onlyInt': True}, {'name': 'ticket', 'type': 'text'},
            ]})
            _, initial = api.need('POST', RECORDS, {'n': 0, 'ticket': 'seed'})
            path = RECORDS + '/' + initial['id']
            known, unknown, live_tickets = set(), set(), set()
            conflict_count = read_count = dropped_reads = cursor = validated = 0
            read_samples, write_samples, restarts = [], [], []
            active_seconds = 0.0
            last_ticket = None
            peak_wal = {}
            # Keep total load time fixed while varying when a failure arrives.
            rng = random.Random(27163)
            weights = [rng.uniform(.8, 1.2) for _ in range(args.kills)]
            for epoch, weight in enumerate(weights, 1):
                released, cut, done = threading.Event(), threading.Event(), threading.Event()
                span = args.seconds * weight / sum(weights)
                with concurrent.futures.ThreadPoolExecutor(max_workers=args.readers + args.writers) as pool:
                    writers = [pool.submit(writer, port, path, token, epoch, i, released, cut, done) for i in range(args.writers)]
                    readers = [pool.submit(reader, port, path, token, released, cut, done) for _ in range(args.readers)]
                    began = time.monotonic()
                    try:
                        released.set()
                        # Wake promptly if a worker exits before the deliberate cut.
                        finished, _ = concurrent.futures.wait(writers + readers, timeout=span,
                                                               return_when=concurrent.futures.FIRST_COMPLETED)
                        for future in finished:
                            future.result()
                        expect(not finished, 'load stopped before the scheduled failure')
                        expect(process.poll() is None, 'unplanned server exit during load')
                        active_seconds += time.monotonic() - began
                        cut.set()
                        process.kill()
                        process.wait(timeout=5)
                    finally:
                        done.set()
                    for future in writers:
                        acked, uncertain, conflicts, dropped, lat = future.result()
                        known.update(acked)
                        unknown.update(uncertain)
                        conflict_count += conflicts
                        dropped_reads += dropped
                        write_samples.extend(lat)
                    for future in readers:
                        seen, dropped, lat = future.result()
                        read_count += seen
                        dropped_reads += dropped
                        read_samples.extend(lat)
                # A WAL that only grows fills the disk and slows every restart.
                for name, limit in (('auxiliary.db-wal', 64), ('data.db-wal', 256)):
                    wal = Path(data, name)
                    size = wal.stat().st_size if wal.exists() else 0
                    peak_wal[name] = max(peak_wal.get(name, 0), size)
                    expect(size <= limit << 20, f'{name} grew to {size >> 20} MiB (limit {limit} MiB)')
                process, recovery = start()
                restarts.append(recovery)
                # The shared checker had a persistent connection before SIGKILL.
                api.close()
                _, fresh = api.need('GET', path)
                while True:
                    _, page = api.need('GET', f'/api/novabase/changes?after={cursor}&limit=250&collection={COLLECTION}')
                    if not page['items']:
                        break
                    for event in page['items']:
                        if validated == 0 and not live_tickets:
                            expect(event['op'] == 'insert' and event['data']['n'] == 0 and event['data']['ticket'] == 'seed', 'initial CDC event missing')
                            live_tickets.add('seed')
                            last_ticket = 'seed'
                            continue
                        old, new = event['before'], event['data']
                        expect(event['op'] == 'update' and old['n'] == validated and new['n'] == validated + 1, 'change-feed gap or duplicate')
                        expect(old['ticket'] == last_ticket and new['ticket'] not in live_tickets, 'change-feed ticket mismatch or replay')
                        expect(new['ticket'] in known or new['ticket'] in unknown, 'write appeared without a corresponding successful or in-flight request')
                        live_tickets.add(new['ticket'])
                        last_ticket = new['ticket']
                        validated += 1
                    expect(page['cursor'] > cursor, 'change-feed cursor did not advance')
                    cursor = page['cursor']
                expect(known <= live_tickets, 'acknowledged write missing after restart')
                expect(fresh['n'] == validated and fresh['ticket'] == last_ticket, 'record and change-feed disagree')
                print(f'round {epoch}: {validated} committed writes; restart {recovery:.1f} ms', flush=True)
            expect(conflict_count > 0, 'test did not exercise a conflict')
            expect(read_count > 0 and bool(known), 'qualification did not exercise read/write load')
            print(f'PASS {active_seconds:.1f}s load, {args.kills} process kills, {read_count} successful reads, '
                  f'{len(known)} acknowledged writes all recovered, {len(unknown & live_tickets)}/{len(unknown)} '
                  f'in-flight writes committed, {conflict_count} rejected conflicts, {dropped_reads} interrupted reads, '
                  f'{validated + 1} exact change events')
            print(f'HTTP p50/p95/p99 ms: reads {percentiles(read_samples)}; acknowledged PATCH {percentiles(write_samples)}; '
                  f'restart {percentiles(restarts)} (process launch to healthy)')
            print('Largest WAL at a kill: ' + ', '.join(f'{k} {v / (1 << 20):.1f} MiB' for k, v in sorted(peak_wal.items())))
            print('Process crash test only: no host reboot, power loss, or device claim.')
        finally:
            for client in clients:
                client.close()
            if process.poll() is None:
                process.terminate()
                try:
                    process.wait(timeout=5)
                except subprocess.TimeoutExpired:
                    process.kill()
                    process.wait()


if __name__ == '__main__':
    main()
