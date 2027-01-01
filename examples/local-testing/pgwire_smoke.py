#!/usr/bin/env python3
"""A real psql client reads NovaBase over TLS, cannot write, and recovers after a kill."""
import os
from pathlib import Path
import secrets
import socket
import subprocess
import sys
import tempfile
import time


def free_port():
    with socket.socket() as s:
        s.bind(('127.0.0.1', 0))
        return s.getsockname()[1]


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    with tempfile.TemporaryDirectory(prefix='nb-pgwire-') as tmp:
        root = Path(tmp)
        data, cert, key = root/'data', root/'cert.pem', root/'key.pem'
        subprocess.run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1',
                        '-subj', '/CN=localhost', '-keyout', key, '-out', cert], check=True, capture_output=True)
        http, pg = free_port(), free_port()
        email, password = 'pg-test@example.test', secrets.token_hex(24)
        env = {k: v for k, v in os.environ.items() if not k.startswith(('NOVABASE_', 'PG'))}
        env.update(NOVABASE_PGWIRE=f'127.0.0.1:{pg}', NOVABASE_PGWIRE_CERT=str(cert), NOVABASE_PGWIRE_KEY=str(key))
        subprocess.run([binary, 'superuser', 'upsert', email, password, '--dir', data],
                       env=env, cwd=root, check=True, capture_output=True, timeout=20)

        def serve():
            with (root/'server.log').open('ab') as log:
                proc = subprocess.Popen([binary, 'serve', '--dir', data, '--http', f'127.0.0.1:{http}',
                                         '--hooksWatch=false'], env=env, cwd=root, stdout=log, stderr=log)
            for _ in range(100):
                try:
                    socket.create_connection(('127.0.0.1', pg), timeout=1).close()
                    return proc
                except OSError:
                    time.sleep(.1)
            raise RuntimeError('pgwire did not start')

        def psql(*queries, secret=password, sslmode='require'):
            args = ['psql', f'host=127.0.0.1 port={pg} user={email} dbname=novabase sslmode={sslmode} connect_timeout=5',
                    '-X', '-A', '-t', '-w']
            for q in queries:
                args += ['-c', q]
            return subprocess.run(args, env={**env, 'PGPASSWORD': secret}, capture_output=True, text=True, timeout=40)

        server = serve()
        try:
            ok = psql('select email from _superusers')
            assert ok.returncode == 0 and email in ok.stdout.split(), (ok.stdout, ok.stderr)
            assert psql('select 1', secret='not the password').returncode != 0
            plain = psql('select 1', sslmode='disable')
            assert plain.returncode != 0 and 'TLS' in plain.stderr, plain.stderr
            for write in ('delete from _superusers', 'with a as (select 1) delete from _superusers',
                          'drop table _superusers'):
                refused = psql(write)
                assert refused.returncode != 0 and 'read-only' in refused.stderr, (write, refused.stderr)
            tx = psql('begin', 'select count(*) from _superusers', 'commit')
            assert tx.returncode == 0 and '1' in tx.stdout.split(), (tx.stdout, tx.stderr)

            # Kill the server under a long query; the client gets an error, not rows.
            slow = subprocess.Popen(['psql', f'host=127.0.0.1 port={pg} user={email} dbname=novabase sslmode=require',
                                     '-X', '-A', '-t', '-w', '-c',
                                     'with recursive n(i) as (select 1 union all select i+1 from n) select count(*) from n'],
                                    env={**env, 'PGPASSWORD': password}, stdout=subprocess.PIPE, stderr=subprocess.PIPE, text=True)
            time.sleep(1)
            assert slow.poll() is None, slow.communicate()
            server.kill()
            server.wait(timeout=6)
            out, err = slow.communicate(timeout=10)
            assert slow.returncode != 0 and not out.strip(), (out, err)
            server = serve()
            again = psql('select count(*) from _superusers', 'select 2')
            assert again.returncode == 0 and again.stdout.split() == ['1', '2'], (again.stdout, again.stderr)
            print('PASS: psql over TLS, wrong password and plaintext refused, writes refused, transaction, kill and restart')
        except BaseException:
            print((root/'server.log').read_text(errors='replace')[-2000:], file=sys.stderr)
            raise
        finally:
            server.kill()
            server.wait(timeout=6)


if __name__ == '__main__':
    main()
