"""A device-local SQLite cache and conflict queue for one offline collection."""
from __future__ import annotations

import json
import os
import sqlite3
import base64
from urllib.parse import quote

import httpx

from ._core import build_headers, check
from .errors import NovaBaseError


class OfflineStore:
    """Use a dedicated local file, stable account identity and a signed-in NovaBase client.

    Never opens an offline cache as authorization to the server. No tokens are
    stored. Keep the file private and purge it when this account signs out.
    """

    def __init__(self, path, client, *, account: str, collection: str):
        if not account or not collection:
            raise ValueError('account and collection are required')
        try:
            fd = os.open(path, os.O_CREAT | os.O_EXCL | os.O_WRONLY, 0o600)
        except FileExistsError:
            if os.path.islink(path) or not os.path.isfile(path) or (os.name == 'posix' and os.stat(path).st_mode & 0o077):
                raise ValueError('offline database must be a private regular file')
        else:
            os.close(fd)
        self.client = client
        self.account = account
        self.scope = json.dumps([client.base_url, account, collection], separators=(',', ':'))
        self.db = sqlite3.connect(path)
        self.db.row_factory = sqlite3.Row
        self.db.executescript('''
        CREATE TABLE IF NOT EXISTS snapshot(scope TEXT, id TEXT, revision TEXT, values_json TEXT, PRIMARY KEY(scope,id));
        CREATE TABLE IF NOT EXISTS pending(scope TEXT,id TEXT,revision TEXT, changes_json TEXT,
          state TEXT, conflict_json TEXT,PRIMARY KEY(scope,id));
        ''')

    def close(self):
        self.db.close()

    def _store(self, record: str, snapshot):
        if not snapshot.get('revision'):
            self.db.execute('DELETE FROM snapshot WHERE scope=? AND id=?', (self.scope, record))
            return
        self.db.execute('INSERT OR REPLACE INTO snapshot VALUES (?,?,?,?)',
                        (self.scope, record, snapshot['revision'], json.dumps(snapshot['values'])))

    def _check_identity(self):
        # Local guard only; server still verifies signature and authorization.
        try:
            payload = self.client.token.split('.')[1]
            claims = json.loads(base64.urlsafe_b64decode(payload + '=' * (-len(payload) % 4)))
        except (AttributeError, IndexError, TypeError, ValueError) as exc:
            raise ValueError('a signed-in client for the cache account is required') from exc
        if claims.get('id') != self.account:
            raise ValueError('client is signed in as a different cache account')

    def _endpoint(self, record: str):
        return '/api/novabase/offline-sync/' + quote(record, safe='')

    def refresh(self, record: str):
        """Cache a known record after server authorization. Remove revoked data on 404."""
        self._check_identity()
        try:
            snapshot = self.client._req('GET', self._endpoint(record))
        except NovaBaseError as error:
            if error.status in (401, 403, 404):
                with self.db:
                    self._hide(record)
            raise
        with self.db:
            self._store(record, snapshot)
        return snapshot

    def _hide(self, record: str):
        self.db.execute('DELETE FROM snapshot WHERE scope=? AND id=?', (self.scope, record))
        self.db.execute('DELETE FROM pending WHERE scope=? AND id=?', (self.scope, record))

    def cached(self, record: str):
        """Read cached server values and an optional separate queued edit."""
        row = self.db.execute('SELECT * FROM snapshot WHERE scope=? AND id=?', (self.scope, record)).fetchone()
        if row is None:
            return None
        pending = self.db.execute('SELECT * FROM pending WHERE scope=? AND id=?', (self.scope, record)).fetchone()
        return {'revision': row['revision'], 'values': json.loads(row['values_json']),
                'changes': json.loads(pending['changes_json']) if pending else None,
                'state': pending['state'] if pending else 'clean'}

    def queue(self, record: str, changes: dict):
        """Persist an edit before connecting; coalesce edits based on the same revision."""
        if not isinstance(changes, dict) or not changes:
            raise ValueError('a nonempty field map is required')
        with self.db:
            row = self.cached(record)
            if row is None:
                raise ValueError('cache the record first')
            if row['state'] not in ('clean', 'pending'):
                raise ValueError('resolve the prior conflict before editing')
            old = self.db.execute('SELECT revision FROM pending WHERE scope=? AND id=?', (self.scope, record)).fetchone()
            merged = {**(row['changes'] or {}), **changes}
            if not set(merged).issubset(row['values']):
                raise ValueError('the edit includes fields outside the cached snapshot')
            rev = old['revision'] if old else row['revision']
            self.db.execute('INSERT OR REPLACE INTO pending VALUES (?,?,?,?,?,NULL)',
                            (self.scope, record, rev, json.dumps(merged, allow_nan=False), 'pending'))

    def flush(self):
        """Try pending edits. Network failures leave them queued; conflicts require a decision."""
        self._check_identity()
        rows = self.db.execute('SELECT * FROM pending WHERE scope=? AND state=? ORDER BY rowid',
                               (self.scope, 'pending')).fetchall()
        results = []
        for row in rows:
            record = row['id']
            try:
                response = self.client._http.request('PATCH', self._endpoint(record),
                    json={'revision': row['revision'], 'changes': json.loads(row['changes_json'])},
                    headers=build_headers(self.client.token, self.client.api_key))
            except httpx.TransportError:
                results.append({'id': record, 'state': 'pending'})
                break
            status = response.status_code
            with self.db:
                if status == 409:
                    snap = response.json()
                    self._store(record, snap)
                    self.db.execute('UPDATE pending SET state=?,conflict_json=? WHERE scope=? AND id=?',
                                    ('conflict', json.dumps(snap), self.scope, record))
                    state = 'conflict'
                elif status in (401, 403, 404):
                    self._hide(record)
                    state = 'inaccessible'
                else:
                    snap = check(response)
                    self._store(record, snap)
                    self.db.execute('DELETE FROM pending WHERE scope=? AND id=?', (self.scope, record))
                    state = 'applied'
            results.append({'id': record, 'state': state})
        return results

    def discard(self, record: str):
        """Drop this queued change or conflict. Refresh and queue a new edit to rebase."""
        with self.db:
            self.db.execute('DELETE FROM pending WHERE scope=? AND id=?', (self.scope, record))

    def purge(self):
        """Remove all locally cached rows and edits for this account and collection."""
        with self.db:
            self.db.execute('DELETE FROM pending WHERE scope=?', (self.scope,))
            self.db.execute('DELETE FROM snapshot WHERE scope=?', (self.scope,))
