#!/usr/bin/env python3
"""Check NOVABASE recovery commands against an isolated loopback fixture."""
import secrets
import socket
import sqlite3
import subprocess
import sys
import tempfile
import time
import zipfile
from pathlib import Path
from smoke import HOST, Instance, expect


def main():
    binary = Path(sys.argv[1]).resolve(strict=True)
    with tempfile.TemporaryDirectory(prefix='novabase-recovery-smoke-') as base:
        root = Path(base)
        data, migrations, candidate = (root / name for name in ('data', 'live-migrations', 'candidate'))
        migrations.mkdir()
        candidate.mkdir()
        options = ['--dir', str(data), '--migrationsDir', str(migrations), '--hooksWatch=false']
        email, password = 'recovery-admin@example.test', secrets.token_hex(20)
        subprocess.run([binary, 'superuser', 'upsert', email, password, *options], cwd=root, capture_output=True, check=True)
        with socket.socket() as sock:
            sock.bind((HOST, 0))
            port = sock.getsockname()[1]
        with (root / 'server.log').open('wb') as log:
            proc = subprocess.Popen([binary, 'serve', *options, '--http', f'{HOST}:{port}'], cwd=root, stdout=log, stderr=subprocess.STDOUT)
            try:
                server = Instance(port)
                for _ in range(100):
                    expect(proc.poll() is None, 'temporary server stopped early')
                    try:
                        server.request('GET', '/api/health')
                        break
                    except OSError:
                        time.sleep(.1)
                else:
                    raise RuntimeError('temporary server not ready')
                def run(*args):
                    return subprocess.run([binary, *args, *options], cwd=root, capture_output=True, text=True, timeout=60)
                migration = candidate / '1900000000_rehearsal.js'
                migration.write_text('migrate((app) => { app.db().newQuery("CREATE TABLE isolated_fixture (id INTEGER PRIMARY KEY)").execute(); }, () => {});\n')
                ok = run('rehearse-migrations', '--migration-source', candidate)
                expect(ok.returncode == 0 and 'Added: table isolated_fixture' in ok.stdout, ok.stdout + ok.stderr)
                with sqlite3.connect((data / "data.db").as_uri() + "?mode=ro", uri=True) as conn:
                    expect(not conn.execute("SELECT 1 FROM sqlite_schema WHERE name='isolated_fixture'").fetchone(), 'primary schema changed')
                migration.write_text('migrate(() => { throw new Error("fixture failure") }, () => {});\n')
                failure = run('rehearse-migrations', '--migration-source', candidate)
                expect(failure.returncode != 0 and 'migration failed' in failure.stderr, 'failed migration was not rejected')
                print('PASS migration rehearsal: copied live SQLite state, reported added table, refused failing migration, primary schema stayed unchanged')
                admin = server.auth('_superusers', email, password)
                server.request('POST', '/api/backups', {'name': 'fixture.zip'}, token=admin, status=204)
                zip_path = data / 'backups' / 'fixture.zip'
                verified = run('verify-backup', zip_path)
                expect(verified.returncode == 0 and 'Both SQLite databases passed integrity checks' in verified.stdout, verified.stdout + verified.stderr)
                bad_zip = root / 'bad.zip'
                with zipfile.ZipFile(bad_zip, 'w') as z:
                    z.writestr('data.db', b'not a SQLite database')
                rejected = run('verify-backup', bad_zip)
                expect(rejected.returncode != 0, 'corrupt archive database was not rejected')
                incomplete_zip = root / 'incomplete.zip'
                unrelated = root / 'unrelated.db'
                with sqlite3.connect(unrelated) as conn:
                    conn.execute('CREATE TABLE unrelated (id INTEGER)')
                with zipfile.ZipFile(incomplete_zip, 'w') as z:
                    z.write(unrelated, 'data.db')
                    z.write(unrelated, 'auxiliary.db')
                rejected = run('verify-backup', incomplete_zip)
                expect(rejected.returncode != 0 and 'required application table' in rejected.stderr,
                       'unrelated SQLite databases were accepted')
                print('PASS backup check: restored actual live-server backup to a temp copy, checked both databases, rejected corrupt and unrelated backups')
            finally:
                proc.terminate()
                proc.wait(timeout=10)


if __name__ == '__main__':
    main()
