/// Native Flutter and Dart offline collections. No credential is saved to SQLite.
library;

import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:math';
import 'package:sqlite3/sqlite3.dart';

const _alphabet = 'abcdefghijklmnopqrstuvwxyz0123456789';
final _random = Random.secure();
final _writers = <String, Future<void>>{};
final _identity = RegExp(r'^[A-Za-z0-9_]{1,255}$');

class OfflineCollection {
  OfflineCollection({
    required String databasePath,
    required Uri server,
    required String authCollectionId,
    required String accountId,
    required String collection,
    required String Function() getToken,
  }) : _url = server.resolve('/api/novabase/sync/$collection'),
       _authCollection = authCollectionId,
       _account = accountId,
       _getToken = getToken,
       _scope = jsonEncode([
         server.origin,
         authCollectionId,
         accountId,
         collection,
       ]),
       _file = File(databasePath).absolute.path {
    if (!_identity.hasMatch(authCollectionId) ||
        !_identity.hasMatch(accountId) ||
        !RegExp(r'^[A-Za-z][A-Za-z0-9_]{0,99}$').hasMatch(collection) ||
        server.userInfo.isNotEmpty ||
        server.hasQuery ||
        server.hasFragment ||
        !(server.path.isEmpty || server.path == '/') ||
        !(server.scheme == 'https' ||
            (server.scheme == 'http' &&
                ['localhost', '127.0.0.1', '::1'].contains(server.host)))) {
      throw ArgumentError(
        'Use a NovaBase HTTPS origin and stable auth identity',
      );
    }
    _db = sqlite3.open(_file);
    _db.execute(
      'CREATE TABLE IF NOT EXISTS offline_scopes (scope TEXT PRIMARY KEY, state TEXT NOT NULL)',
    );
  }

  final Uri _url;
  final String _authCollection, _account, _scope, _file;
  final String Function() _getToken;
  late final Database _db;
  final _http = HttpClient()..connectionTimeout = const Duration(seconds: 15);
  bool _closed = false;

  Future<T> _serialize<T>(FutureOr<T> Function() fn) {
    final key = '$_file\n$_scope';
    final previous = _writers[key] ?? Future<void>.value();
    final done = Completer<void>();
    _writers[key] = done.future;
    return previous
        .then((_) async {
          if (_closed) throw StateError('Offline collection is closed');
          return await fn();
        })
        .whenComplete(() {
          done.complete();
          if (identical(_writers[key], done.future)) _writers.remove(key);
        });
  }

  String _token() {
    final token = _getToken();
    try {
      final claims = jsonDecode(
        utf8.decode(base64Url.decode(base64Url.normalize(token.split('.')[1]))),
      );
      if (claims['collectionId'] == _authCollection &&
          claims['id'] == _account &&
          claims['type'] == 'auth')
        return token;
    } catch (_) {
      /* A JWT hint is only a device scope check, never authorization. */
    }
    throw StateError('Sign in with the account that owns this cache');
  }

  Map<String, dynamic> _load() {
    final result = _db.select(
      'SELECT state FROM offline_scopes WHERE scope=?',
      [_scope],
    );
    if (result.isEmpty)
      return {'records': <String, dynamic>{}, 'pending': <String, dynamic>{}};
    return jsonDecode(result.single['state'] as String) as Map<String, dynamic>;
  }

  void _save(Map<String, dynamic> state) => _db.execute(
    'INSERT OR REPLACE INTO offline_scopes VALUES (?,?)',
    [_scope, jsonEncode(state)],
  );
  void _purge() =>
      _db.execute('DELETE FROM offline_scopes WHERE scope=?', [_scope]);

  Future<void> purge() => _serialize(_purge);
  Future<void> close() => _serialize(() {
    _closed = true;
    _http.close(force: true);
    _db.close();
  });

  Future<List<Map<String, dynamic>>> list() => _serialize(() {
    _token();
    final state = _load();
    final records = <String, Map<String, dynamic>>{};
    (state['records'] as Map<String, dynamic>).forEach(
      (id, row) =>
          records[id] = {...(row as Map<String, dynamic>), 'status': 'synced'},
    );
    (state['pending'] as Map<String, dynamic>).forEach((id, value) {
      final op = value as Map<String, dynamic>;
      if (op['kind'] == 'delete' && op['conflict'] == null) {
        records.remove(id);
        return;
      }
      records[id] = {
        'id': id,
        'values': {
          ...?records[id]?['values'] as Map<String, dynamic>?,
          ...?op['values'] as Map<String, dynamic>?,
        },
        'status': op['conflict'] == null ? 'pending' : 'conflict',
        'conflict': op['conflict'],
      };
    });
    return records.values.toList();
  });

  Future<String> create(Map<String, dynamic> values) => _queue(
    List.generate(15, (_) => _alphabet[_random.nextInt(36)]).join(),
    'create',
    values,
  );
  Future<void> update(String id, Map<String, dynamic> changes) =>
      _queue(id, 'update', changes);
  Future<void> remove(String id) => _queue(id, 'delete', null);
  Future<void> discard(String id) => _serialize(() {
    _token();
    final st = _load();
    (st['pending'] as Map).remove(id);
    _save(st);
  });

  Future<String> _queue(
    String id,
    String kind,
    Map<String, dynamic>? values,
  ) => _serialize(() {
    _token();
    if (!_identity.hasMatch(id)) throw ArgumentError('Invalid record ID');
    final st = _load();
    final Map<String, dynamic> pending = st['pending'];
    final Map<String, dynamic>? row = st['records'][id], prior = pending[id];
    if (prior?['conflict'] != null)
      throw StateError('Resolve the conflict first');
    if (kind != 'create' && row == null && prior == null)
      throw StateError('Record is not cached');
    if (prior?['kind'] == 'delete')
      throw StateError('Record is queued for deletion');
    if (prior?['kind'] == 'create' && prior?['attempted'] == true)
      throw StateError('Reconnect and confirm the pending create first');
    if (kind == 'delete' && prior?['kind'] == 'create') {
      pending.remove(id);
    } else {
      final action = prior?['kind'] == 'create' ? 'create' : kind;
      pending[id] = {
        'kind': action,
        'rev': prior?['rev'] ?? row?['revision'],
        if (action != 'delete')
          'values': {...?prior?['values'] as Map<String, dynamic>?, ...?values},
      };
    }
    _save(st);
    return id;
  });

  Future<(int, Map<String, dynamic>?)> _send(
    String method,
    Uri uri, {
    Object? body,
    String? rev,
  }) async {
    final token = _token();
    final req = await _http
        .openUrl(method, uri)
        .timeout(const Duration(seconds: 15));
    req.followRedirects = false;
    req.headers.set(HttpHeaders.authorizationHeader, token);
    if (rev != null) req.headers.set(HttpHeaders.ifMatchHeader, rev);
    if (body != null) {
      req.headers.contentType = ContentType.json;
      req.write(jsonEncode(body));
    }
    final res = await req.close().timeout(const Duration(seconds: 15));
    final raw = await res
        .transform(utf8.decoder)
        .join()
        .timeout(const Duration(seconds: 15));
    if (_token() != token)
      throw StateError('The active session changed during sync');
    Map<String, dynamic>? data;
    if (raw.isNotEmpty &&
        res.headers.contentType?.mimeType == 'application/json')
      data = jsonDecode(raw) as Map<String, dynamic>;
    return (res.statusCode, data);
  }

  Future<({int applied, int conflicts})> sync() => _serialize(() async {
    _token();
    final records = <String, dynamic>{};
    var cursor = '';
    for (var page = 0; ; page++) {
      if (page >= 200)
        throw StateError(
          'Offline cache supports at most 10,000 visible records',
        );
      final (status, data) = await _send(
        'GET',
        _url.replace(queryParameters: {'after': cursor}),
      );
      if ([401, 403, 404].contains(status)) _purge();
      if (status != 200 || data == null)
        throw StateError('Offline list failed ($status)');
      for (final row in data['items']) {
        records[row['id'] as String] = row;
      }
      cursor = data['nextCursor'] as String;
      if (cursor.isEmpty) break;
    }
    final state = _load();
    final pending = state['pending'] as Map<String, dynamic>;
    pending.removeWhere(
      (id, row) => row['kind'] != 'create' && !records.containsKey(id),
    );
    state['records'] = records;
    _save(state);
    var applied = 0, conflicts = 0;
    for (final id in pending.keys.toList()) {
      final op = pending[id] as Map<String, dynamic>;
      if (op['conflict'] != null) {
        conflicts++;
        continue;
      }
      final path = _url.replace(pathSegments: [..._url.pathSegments, id]);
      final kind = op['kind'];
      if (kind == 'create') {
        op['attempted'] = true;
        _save(state);
      }
      final (status, data) = switch (kind) {
        'create' => await _send(
          'POST',
          _url,
          body: {'id': id, 'values': op['values']},
        ),
        'update' => await _send(
          'PATCH',
          path,
          body: {'revision': op['rev'], 'changes': op['values']},
        ),
        'delete' => await _send('DELETE', path, rev: op['rev'] as String),
        _ => throw StateError('Unknown offline operation'),
      };
      if (status == 401) {
        _purge();
        throw StateError('Sign in again to sync');
      }
      if (status == 429 || status >= 500)
        throw StateError('Sync paused ($status); changes remain queued');
      if (status == 409 && data != null) {
        op['conflict'] = data;
        if (data['revision'] is String &&
            (data['revision'] as String).isNotEmpty)
          records[id] = data;
        conflicts++;
      } else if ([200, 204, 403, 404].contains(status)) {
        final revision = data?['revision'];
        if (status == 200 && revision is String && revision.isNotEmpty) {
          records[id] = data;
        } else {
          records.remove(id);
        }
        pending.remove(id);
        if (status == 200 || status == 204) applied++;
      } else {
        op['conflict'] = {'message': 'Write rejected ($status)'};
        conflicts++;
      }
      _save(state);
    }
    return (applied: applied, conflicts: conflicts);
  });
}
