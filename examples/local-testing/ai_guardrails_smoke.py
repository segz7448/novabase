#!/usr/bin/env python3
"""Smoke-test output policy with an isolated NovaBase and local fake provider."""
from http.server import BaseHTTPRequestHandler, ThreadingHTTPServer
import json
import os
from pathlib import Path
import secrets
import socket
import subprocess
import sys
import tempfile
from threading import Thread
import time

from smoke import HOST, Instance, expect


class Provider(BaseHTTPRequestHandler):
    requests = 0
    content = 'Local fixture answer'

    def do_POST(self):
        self.rfile.read(int(self.headers['Content-Length']))
        type(self).requests += 1
        result = json.dumps({'choices': [{'message': {'role': 'assistant', 'content': self.content}}]}).encode()
        self.send_response(200)
        self.send_header('Content-Type', 'application/json')
        self.send_header('Content-Length', str(len(result)))
        self.end_headers()
        self.wfile.write(result)

    def log_message(self, *_):
        pass


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    with tempfile.TemporaryDirectory() as temp, ThreadingHTTPServer((HOST, 0), Provider) as provider:
        worker = Thread(target=provider.serve_forever, daemon=True)
        worker.start()
        root = Path(temp)
        email, pw = 'guardrails@example.test', secrets.token_hex(20)
        opts = ['--dir', str(root/'data'), '--hooksWatch=false']
        env = os.environ.copy()
        subprocess.run([binary, 'superuser', 'upsert', email, pw, *opts], cwd=root, env=env, capture_output=True, check=True)
        with socket.socket() as sock:
            sock.bind((HOST, 0))
            port = sock.getsockname()[1]
        api = Instance(port)
        with (root/'server.log').open('wb') as sink:
            proc = subprocess.Popen([binary, 'serve', *opts, '--http', f'{HOST}:{port}'], cwd=root, env=env, stdout=sink, stderr=subprocess.STDOUT)
            try:
                for _ in range(100):
                    expect(proc.poll() is None, 'server exited early')
                    try:
                        api.request('GET', '/api/health')
                        break
                    except OSError:
                        time.sleep(.05)
                else:
                    raise RuntimeError('server not ready')
                admin = api.auth('_superusers', email, pw)
                records = '/api/collections/_nb_ai_providers/records'
                cfg = api.request('POST', records, {'name': 'local', 'enabled': True, 'cache_ttl': 60,
                    'default_model': 'fixture', 'base_url': f'http://{HOST}:{provider.server_port}/v1'}, token=admin)
                chat = '/api/novabase/ai/chat'
                call = {'temperature': 0, 'messages': [{'role': 'user', 'content': 'Please return a local fixture.'}]}
                expect(api.request('POST', chat, call, token=admin)['choices'][0]['message']['content'] == Provider.content, 'initial call did not return provider answer')
                api.request('POST', chat, call, token=admin)
                expect(Provider.requests == 1, 'expected subsequent call to come from cache')
                policy = {'output_tripwires': [{'name': 'fixture rule', 'pattern': Provider.content, 'action': 'block'}]}
                api.request('PATCH', records+'/'+cfg['id'], {'guardrails': policy}, token=admin)
                cached = api.request('POST', chat, call, token=admin, status=422)
                expect(Provider.content not in json.dumps(cached), 'blocked text reached client')
                api.request('POST', chat, {**call, 'stream': True}, token=admin, status=400)
                expect(Provider.requests == 1, 'guarded stream should be refused before contacting provider')
                api.request('POST', chat, {**call, 'temperature': 0.1}, token=admin, status=422)
                expect(Provider.requests == 2, 'expected noncached answer to come from provider')
                Provider.content = 'A safe response'
                api.request('POST', chat, {**call, 'temperature': 0.1}, token=admin)
                traces = api.request('GET', '/api/novabase/ai/traces', token=admin)
                expect(traces['summary'].get('blocked') == 2, 'missing output decisions in trace')
                print('PASS AI proxy: complete answers checked on cache hits and misses, unsafe streaming refused before egress, traces preserve decisions')
            finally:
                if proc.poll() is None:
                    proc.terminate(); proc.wait(timeout=10)
                provider.shutdown()
                worker.join(timeout=10)


if __name__ == '__main__':
    main()
