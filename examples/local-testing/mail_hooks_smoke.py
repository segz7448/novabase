#!/usr/bin/env python3
"""Deliver real SMTP over STARTTLS to an isolated NovaBase and check SQLite jobs."""
import argparse
import os
from pathlib import Path
import secrets
import smtplib
import ssl
import subprocess
import tempfile
import time

from smoke import HOST, Instance, expect
from workflows_smoke import free_port


def main(binary):
    binary = Path(binary).resolve(strict=True)
    with tempfile.TemporaryDirectory() as path:
        root = Path(path)
        functions = root / 'functions'
        functions.mkdir()
        function = functions / 'ticket.js'
        function.write_text('// @auth superuser\n// @egress none\nreturn {status:503};\n')
        password = secrets.token_hex(24)
        email = 'mail-hook-admin@example.test'
        cfg = ['--dir', str(root/'data'), '--functionsDir', str(functions), '--hooksWatch=false']
        subprocess.run([binary, 'superuser', 'upsert', email, password, *cfg], check=True, stdout=subprocess.PIPE)
        port, smtp_port = free_port(), free_port()
        cert, key = root/'cert.pem', root/'key.pem'
        host = 'mx.example.test'
        subprocess.run(['openssl', 'req', '-x509', '-newkey', 'ec', '-pkeyopt', 'ec_paramgen_curve:P-256', '-nodes', '-days', '1',
                        '-subj', f'/CN={host}', '-addext', f'subjectAltName=DNS:{host}', '-keyout', key, '-out', cert],
                       check=True, capture_output=True)
        env = dict(os.environ,
                   NOVABASE_MAIL_LISTEN=f'{HOST}:{smtp_port}', NOVABASE_MAIL_HOSTNAME=host,
                   NOVABASE_MAIL_CERT=str(cert), NOVABASE_MAIL_KEY=str(key), NOVABASE_MAIL_REQUIRE_TLS='true',
                   NOVABASE_MAIL_MAX_BYTES='8192',
                   NOVABASE_MAIL_ROUTES='[{"recipient":"support@example.test","function":"ticket"}]')
        tls = ssl.create_default_context(cafile=str(cert))
        api, status_path = Instance(port), '/api/novabase/mail-hooks/status'

        def boot():
            log = (root/'server.log').open('a')
            with log:
                p = subprocess.Popen([binary, 'serve', *cfg, '--http', f'{HOST}:{port}'], env=env, stdout=log, stderr=log)
            try:
                until = time.monotonic() + 8
                while time.monotonic() < until and p.poll() is None:
                    try:
                        api.request('GET', '/api/health')
                        return p
                    except OSError:
                        time.sleep(.05)
                raise RuntimeError((root/'server.log').read_text())
            except BaseException:
                if p.poll() is None:
                    p.terminate()
                    p.wait(timeout=5)
                raise

        def smtp():
            conn = smtplib.SMTP(HOST, smtp_port, timeout=5)
            # Dial loopback but use the certificate's real hostname for SNI and validation.
            conn._host = host
            return conn

        p = boot()
        try:
            admin = api.auth('_superusers', email, password)
            api.request('GET', status_path, status=401)
            api.request('POST', '/api/collections/users/records', {'email':'mail-hook-user@example.test', 'password':password,'passwordConfirm':password}, token=admin)
            regular = api.auth('users', 'mail-hook-user@example.test', password)
            api.request('GET', status_path, token=regular, status=403)
            api.request('POST', '/api/collections', {'name':'mail_test_tickets', 'type':'base', 'fields':[
                {'name':'delivery', 'type':'text','required':True}, {'name':'subject', 'type':'text','required':True},
                {'name':'body', 'type':'text','required':True}, {'name':'sender','type':'text','required':True},
                {'name':'attempt','type':'number'},
            ]}, token=admin)
            raw = (b'From: Header Alias <spoofed@example.test>\r\nTo: nobody@example.test\r\n'
                   b'Subject: =?UTF-8?Q?Support_case?=\r\nMessage-ID: <support-demo@example.test>\r\n'
                   b'Content-Type: text/plain; charset=utf-8\r\n\r\n'
                   b'Check my order.\r\n.leading-dot\r\n')
            with smtp() as conn:
                expect(conn.ehlo()[0] == 250, 'EHLO failed')
                expect(conn.mail('actual@example.test')[0] == 530, 'cleartext mail accepted with TLS required')
                expect(conn.starttls(context=tls)[0] == 220, 'STARTTLS failed')
                expect(conn.mail('actual@example.test')[0] == 503, 'did not require EHLO again after STARTTLS')
                conn.ehlo()
                expect(conn.mail('actual@example.test', options=['SIZE=9000'])[0] == 552, 'oversize MAIL did not fail')
                expect(conn.mail('actual@example.test')[0] == 250, 'valid MAIL rejected')
                expect(conn.rcpt('nobody@thirdparty.example')[0] == 550, 'attempted relay accepted')
                expect(conn.rcpt('SUPPORT@example.test')[0] == 250, 'configured recipient rejected')
                expect(conn.data(raw)[0] == 250, 'valid message was not committed')
                expect(conn.mail('actual@example.test')[0] == 250 and conn.rcpt('support@example.test')[0] == 250,
                       'second SMTP transaction did not reset')
                expect(conn.data(raw)[0] == 250, 'identical retransmit failed')

            jobs_path = '/api/collections/_nb_jobs/records?filter=queue%3D%22__nb_internal.mailhooks%22'
            until = time.monotonic() + 7
            while time.monotonic() < until:
                jobs = api.request('GET', jobs_path, token=admin)
                if jobs['totalItems'] == 1 and jobs['items'][0]['last_error'] == 'mail function failed':
                    break
                time.sleep(.1)
            else:
                raise RuntimeError(f'durable failed job not found: {jobs}')
            queued = jobs['items'][0]
            p.kill()
            p.wait(timeout=5)
            function.write_text('''// @auth superuser
// @egress none
const m = ctx.body;
if (m.source !== "mail" || m.envelopeTo !== "support@example.test" || ctx.auth !== null || m.senderAuthenticated || m.headers.To !== "nobody@example.test") return {status:400};
const r = new Record($app.findCollectionByNameOrId("mail_test_tickets"));
r.set("delivery",m.deliveryId); r.set("subject",m.subject); r.set("body",m.text);
r.set("sender",m.envelopeFrom); r.set("attempt",m.attempt); $app.save(r);
return {status:201};
''')
            p = boot()
            admin = api.auth('_superusers', email, password)
            until = time.monotonic() + 12
            while time.monotonic() < until:
                counts = api.request('GET', status_path, token=admin)
                if counts['jobs']['done'] == 1:
                    break
                time.sleep(.15)
            else:
                raise RuntimeError(f'job was not retried and completed after restart: {counts}')
            jobs = api.request('GET', jobs_path, token=admin)
            tickets = api.request('GET', '/api/collections/mail_test_tickets/records', token=admin)
            expect(jobs['totalItems'] == 1 and jobs['items'][0]['id'] == queued['id'], 'job was duplicated or lost')
            expect(tickets['totalItems'] == 1, 'expected exactly one ticket for identical retransmission')
            ticket = tickets['items'][0]
            expect(ticket['subject'] == 'Support case' and '.leading-dot' in ticket['body'] and ticket['attempt'] >= 2,
                   f'incorrect decoded ticket: {ticket}')
            expect(ticket['sender'] == 'actual@example.test' and ticket['delivery'] == jobs['items'][0]['dedupe_key'], 'envelope or dedupe ID changed')
            print('PASS Mail Hooks: real SMTP + verified STARTTLS, no relay, SQLite enqueue, identical retransmit dedupe, SIGKILL + restart retry, NovaFunction-created ticket, and admin-only status')
        finally:
            if p.poll() is None:
                p.terminate()
                p.wait(timeout=5)


if __name__ == '__main__':
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument('binary')
    main(parser.parse_args().binary)
