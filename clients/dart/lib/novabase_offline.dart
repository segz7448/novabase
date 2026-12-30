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
    ({String field, Object equals})? slice,
  }) : _collection = collection,
       _setUrl = server.resolve('/api/novabase/sync/change-sets'),
       _url = server.resolve('/api/novabase/sync/$collection'),
       _authCollection = authCollectionId,
       _account = accountId,
       _getToken = getToken,
       _slice = slice,
       _scope = jsonEncode([
         server.origin,
         authCollectionId,
         accountId,
         collection,
         if (slice != null) [slice.field, slice.equals],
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
    final equal = slice?.equals;
    if (slice != null &&
        (!RegExp(r'^[A-Za-z_][A-Za-z0-9_]{0,99}$').hasMatch(slice.field) ||
            !(equal is String ||
                equal is bool ||
                (equal is num && equal.isFinite)))) {
      throw ArgumentError('Use a slice field and scalar equals value');
    }
    _db = sqlite3.open(_file);
    _db.execute(
      'CREATE TABLE IF NOT EXISTS offline_scopes (scope TEXT PRIMARY KEY, state TEXT NOT NULL)',
    );
  }

  final Uri _url, _setUrl;
  final String _collection;
  final ({String field, Object equals})? _slice;
  final _changes = StreamController<bool>.broadcast();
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

  Future<void> purge() => _serialize(() {
    _purge();
    _changes.add(false);
  });
  Future<void> close() => _serialize(() {
    _closed = true;
    _http.close(force: true);
    _db.close();
    unawaited(_changes.close());
  });

  Future<List<Map<String, dynamic>>> list() => _serialize(() => _state().items);

  ({List<Map<String, dynamic>> items, List<Map<String, dynamic>> changes})
  _state() {
    _token();
    final state = _load();
    final records = <String, Map<String, dynamic>>{};
    (state['records'] as Map<String, dynamic>).forEach(
      (id, row) =>
          records[id] = {...(row as Map<String, dynamic>), 'status': 'synced'},
    );
    final changes = <Map<String, dynamic>>[];
    void add(String id, Map<String, dynamic> op, [String? group]) {
      changes.add({
        'id': id,
        'kind': op['kind'],
        'status': op['conflict'] == null ? 'pending' : 'conflict',
        'conflict': op['conflict'],
        'group': group,
      });
      if (op['kind'] == 'delete' && op['conflict'] == null) {
        records.remove(id);
        return;
      }
      records[id] = {
        'id': id,
        'revision': records[id]?['revision'],
        'values': {
          ...?records[id]?['values'] as Map<String, dynamic>?,
          ...?op['values'] as Map<String, dynamic>?,
        },
        'status': op['conflict'] == null ? 'pending' : 'conflict',
        'conflict': op['conflict'],
      };
    }

    (state['pending'] as Map<String, dynamic>).forEach(
      (id, op) => add(id, op as Map<String, dynamic>),
    );
    (state['groups'] as Map<String, dynamic>?)?.forEach((group, row) {
      for (final op in row['operations']) {
        if (op['collection'] == _collection)
          add(op['id'] as String, {
            ...op as Map<String, dynamic>,
            'conflict': row['conflict'],
          }, group);
      }
    });
    return (items: records.values.where(_matches).toList(), changes: changes);
  }

  bool _matches(Map? row) {
    final slice = _slice;
    final values = row?['values'];
    return slice == null ||
        (values is Map &&
            values.containsKey(slice.field) &&
            values[slice.field] == slice.equals);
  }

  static Map<String, dynamic>? _baseFor(
    Map fields,
    Map? prior,
    Map? row,
    Object? revision,
  ) {
    final frozen = prior?['baseValues'] as Map? ?? {};
    final confirmed = row?['revision'] == revision
        ? (row?['values'] as Map? ?? {})
        : {};
    final out = <String, dynamic>{};
    for (final key in fields.keys.cast<String>()) {
      if (frozen.containsKey(key)) {
        out[key] = frozen[key];
      } else if (confirmed.containsKey(key)) {
        out[key] = confirmed[key];
      } else {
        return null;
      }
    }
    return out;
  }

  static String _requestId() =>
      List.generate(32, (_) => _alphabet[_random.nextInt(36)]).join();

  /// Stores a group in this instance's durable outbox. Each update or delete
  /// carries its explicit base revision; create IDs are generated if omitted.
  Future<String> queueChangeSet(
    List<Map<String, dynamic>> operations,
  ) => _serialize(() {
    _token();
    if (operations.isEmpty || operations.length > 25)
      throw ArgumentError('Pass 1 to 25 operations');
    final state = _load();
    final groups =
        (state['groups'] ??= <String, dynamic>{}) as Map<String, dynamic>;
    final seen = <String>{};
    final prepared = operations.map((op) {
      final kind = op['kind'], collection = op['collection'] ?? _collection;
      if (!['create', 'update', 'delete'].contains(kind) ||
          collection is! String ||
          !RegExp(r'^[A-Za-z][A-Za-z0-9_]{0,99}$').hasMatch(collection))
        throw ArgumentError('Invalid change set operation');
      final id =
          op['id'] ??
          (kind == 'create'
              ? List.generate(15, (_) => _alphabet[_random.nextInt(36)]).join()
              : null);
      final revision = op['revision'];
      if (id is! String ||
          !_identity.hasMatch(id) ||
          !seen.add('$collection/$id') ||
          (kind != 'create' && (revision is! String || revision.length != 32)))
        throw ArgumentError(
          'A unique record ID and base revision are required',
        );
      if ((collection == _collection && state['pending'][id] != null) ||
          groups.values.any(
            (g) => (g['operations'] as List).any(
              (other) => other['collection'] == collection && other['id'] == id,
            ),
          ))
        throw StateError('Record already has an offline write');
      return {
        'id': id,
        'collection': collection,
        'kind': kind,
        if (kind != 'create') 'revision': revision,
        if (kind != 'delete') 'values': op['values'] ?? <String, dynamic>{},
      };
    }).toList();
    final id = _requestId();
    groups[id] = {'operations': prepared};
    _save(state);
    _changes.add(true);
    return id;
  });

  Future<void> discardChangeSet(String id) => _serialize(() {
    _token();
    final state = _load();
    final group = (state['groups'] as Map?)?[id];
    if (group?['attempted'] == true && group?['conflict'] == null)
      throw StateError('Reconcile the attempted change set before discarding');
    (state['groups'] as Map?)?.remove(id);
    _save(state);
    _changes.add(true);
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
    final op = (st['pending'] as Map)[id];
    if (op?['attempted'] == true && op?['conflict'] == null)
      throw StateError('Reconcile the attempted write before discarding');
    (st['pending'] as Map).remove(id);
    _save(st);
    _changes.add(true);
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
    if ((st['groups'] as Map?)?.values.any(
          (g) => (g['operations'] as List).any(
            (op) => op['collection'] == _collection && op['id'] == id,
          ),
        ) ==
        true)
      throw StateError('Record belongs to an atomic change set');
    if (prior?['conflict'] != null)
      throw StateError('Resolve the conflict first');
    if (kind != 'create' && row == null && prior == null)
      throw StateError('Record is not cached');
    if (prior?['kind'] == 'delete')
      throw StateError('Record is queued for deletion');
    if (prior?['attempted'] == true)
      throw StateError('Reconnect and confirm the pending create first');
    if (kind == 'delete' && prior?['kind'] == 'create') {
      pending.remove(id);
    } else {
      final action = prior?['kind'] == 'create' ? 'create' : kind;
      final rev = prior?['rev'] ?? row?['revision'];
      final edits = {...?prior?['values'] as Map<String, dynamic>?, ...?values};
      final base = action == 'update' ? _baseFor(edits, prior, row, rev) : null;
      pending[id] = {
        'kind': action,
        'rev': rev,
        'requestId': prior?['requestId'] ?? _requestId(),
        if (action != 'delete') 'values': edits,
        if (base != null) 'baseValues': base,
      };
    }
    _save(st);
    _changes.add(true);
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
    final state = _load();
    final groups = state['groups'] as Map<String, dynamic>? ?? {};
    final completed = <String>[];
    var conflicts = 0;
    for (final MapEntry(key: id, value: g) in groups.entries) {
      if (g['conflict'] != null) {
        conflicts++;
        continue;
      }
      g['attempted'] = true;
      _save(state);
      final (status, data) = await _send(
        'POST',
        _setUrl,
        body: {'id': id, 'operations': g['operations']},
      );
      if (status == 401 || status == 429 || status >= 500)
        throw StateError('Sync paused ($status); changes remain queued');
      if (status == 200 && data?['committed'] == true && data?['id'] == id)
        completed.add(id);
      else {
        g['conflict'] = {
          'code': data?['code'],
          'operation': data?['operation'],
          'message': 'Change set rejected; no rows were applied',
        };
        conflicts++;
        _save(state);
      }
    }
    final records = <String, dynamic>{};
    var cursor = '';
    final slice = _slice;
    for (var page = 0; ; page++) {
      if (page >= 200)
        throw StateError(
          'Offline cache supports at most 10,000 visible records',
        );
      final (status, data) = slice == null
          ? await _send('GET', _url.replace(queryParameters: {'after': cursor}))
          : await _send(
              'POST',
              _url.replace(pathSegments: [..._url.pathSegments, 'slice']),
              body: {
                'field': slice.field,
                'equals': slice.equals,
                'cursor': cursor,
              },
            );
      if ([401, 403, 404].contains(status)) _purge();
      if (status != 200 || data == null)
        throw StateError('Offline list failed ($status)');
      for (final row in data['items']) {
        if (_matches(row as Map)) records[row['id'] as String] = row;
      }
      cursor = data['nextCursor'] as String;
      if (cursor.isEmpty) break;
    }
    for (final id in completed) {
      groups.remove(id);
    }
    final pending = state['pending'] as Map<String, dynamic>;
    pending.removeWhere(
      (id, row) =>
          row['requestId'] == null &&
          row['kind'] != 'create' &&
          !records.containsKey(id),
    );
    state['records'] = records;
    _save(state);
    var applied = completed.length;
    for (final id in pending.keys.toList()) {
      final op = pending[id] as Map<String, dynamic>;
      if (op['conflict'] != null) {
        conflicts++;
        continue;
      }
      final path = _url.replace(pathSegments: [..._url.pathSegments, id]);
      final kind = op['kind'];
      if (op['requestId'] != null) {
        final requestId = op['requestId'];
        op['attempted'] = true;
        _save(state);
        final (status, data) = await _send(
          'POST',
          _setUrl,
          body: {
            'id': requestId,
            'operations': [
              {
                'id': id,
                'collection': _collection,
                'kind': kind,
                if (kind != 'create') 'revision': op['rev'],
                if (kind != 'delete') 'values': op['values'],
                if (op['baseValues'] != null) 'baseValues': op['baseValues'],
              },
            ],
          },
        );
        if (status == 401 || status == 429 || status >= 500)
          throw StateError('Sync paused ($status); changes remain queued');
        if (status == 200 &&
            data?['committed'] == true &&
            data?['id'] == requestId) {
          final (view, record) = await _send('GET', path);
          if (view == 200 && record?['revision'] != null && _matches(record))
            records[id] = record;
          else if ([200, 403, 404].contains(view))
            records.remove(id);
          else
            throw StateError('Could not verify committed record ($view)');
          pending.remove(id);
          applied++;
        } else {
          final server = records[id] as Map<String, dynamic>?;
          if (server == null && kind != 'create') {
            op.remove('values');
            op.remove('baseValues');
          }
          op['conflict'] = {
            ...?server,
            'code': data?['code'],
            'message': 'Write rejected; review current data',
          };
          conflicts++;
        }
        _save(state);
        continue;
      }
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
          body: {
            'revision': op['rev'],
            'changes': op['values'],
            if (op['baseValues'] != null) 'baseValues': op['baseValues'],
          },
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
            (data['revision'] as String).isNotEmpty &&
            _matches(data)) {
          records[id] = data;
        } else {
          records.remove(id);
        }
        conflicts++;
      } else if ([200, 204, 403, 404].contains(status)) {
        final revision = data?['revision'];
        if (status == 200 &&
            revision is String &&
            revision.isNotEmpty &&
            _matches(data)) {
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

  /// One watch stream for cache, optimistic changes, confirmed rows and
  /// conflicts. Supply authChanges from the app to clear immediately on sign-out.
  Stream<
    ({
      String source,
      List<Map<String, dynamic>> items,
      List<Map<String, dynamic>> changes,
    })
  >
  watch({Stream<void>? authChanges}) {
    late final StreamController<
      ({
        String source,
        List<Map<String, dynamic>> items,
        List<Map<String, dynamic>> changes,
      })
    >
    controller;
    Timer? catchup, scheduled, retry;
    StreamSubscription? edits, auth, socket;
    HttpClient? sse;
    var closed = false, confirmed = false, syncing = false, dirty = false;
    var generation = 0;
    Future<void> stop() async {
      if (closed) return;
      closed = true;
      generation++;
      catchup?.cancel();
      scheduled?.cancel();
      retry?.cancel();
      sse?.close(force: true);
      await Future.wait([
        if (edits != null) edits!.cancel(),
        if (auth != null) auth!.cancel(),
        if (socket != null) socket!.cancel(),
      ]);
    }

    Future<void> emit() async {
      if (closed) return;
      try {
        final token = _token();
        final g = ++generation;
        final state = await _serialize(_state);
        if (closed || g != generation || _token() != token) return;
        for (final r in state.items) {
          if (r['status'] == 'synced')
            r['status'] = confirmed ? 'confirmed' : 'cached';
        }
        controller.add((
          source: confirmed ? 'server' : 'cache',
          items: state.items,
          changes: state.changes,
        ));
      } on StateError {
        if (!closed && !_closed) {
          controller.add((source: 'signed-out', items: [], changes: []));
          unawaited(controller.close());
        }
      }
    }

    void refresh() {
      if (closed) return;
      dirty = true;
      if (syncing || scheduled != null) return;
      scheduled = Timer(const Duration(milliseconds: 120), () async {
        scheduled = null;
        dirty = false;
        syncing = true;
        try {
          await sync();
          confirmed = true;
        } catch (_) {
          confirmed = false;
        } finally {
          syncing = false;
          unawaited(emit());
          if (dirty) refresh();
        }
      });
    }

    Future<void> connect() async {
      if (closed) return;
      final streamClient = HttpClient()
        ..connectionTimeout = const Duration(seconds: 12);
      sse = streamClient;
      void reconnect() {
        streamClient.close(force: true);
        if (closed) return;
        confirmed = false;
        unawaited(emit());
        retry?.cancel();
        retry = Timer(const Duration(seconds: 5), () => unawaited(connect()));
      }

      try {
        final token = _token();
        final upstream = await streamClient.getUrl(
          _url.resolve('/api/realtime'),
        );
        upstream.followRedirects = false;
        final response = await upstream.close().timeout(
          const Duration(seconds: 12),
        );
        if (response.statusCode != 200 || closed) {
          reconnect();
          return;
        }
        var event = '', data = '';
        socket = response
            .transform(utf8.decoder)
            .transform(const LineSplitter())
            .listen(
              (line) {
                if (line.startsWith('event:'))
                  event = line.substring(6).trim();
                else if (line.startsWith('data:'))
                  data = line.substring(5).trim();
                else if (line.isEmpty) {
                  if (event == 'PB_CONNECT') {
                    unawaited(() async {
                      try {
                        final clientId =
                            (jsonDecode(data) as Map)['clientId'] as String;
                        final (status, _) = await _send(
                          'POST',
                          _url.resolve('/api/realtime'),
                          body: {
                            'clientId': clientId,
                            'subscriptions': [
                              'novabase-live/$_collection?invalidate=1',
                            ],
                          },
                        );
                        if (status != 204 || token != _token()) {
                          reconnect();
                          return;
                        }
                        refresh();
                      } catch (_) {
                        reconnect();
                      }
                    }());
                  } else if (event == 'novabase-live/$_collection?invalidate=1')
                    refresh();
                  event = '';
                  data = '';
                }
              },
              onDone: reconnect,
              onError: (Object _) => reconnect(),
              cancelOnError: true,
            );
      } catch (_) {
        reconnect();
      }
    }

    controller = StreamController(
      onListen: () {
        edits = _changes.stream.listen((local) {
          unawaited(emit());
          if (local) refresh();
        }, onDone: () => unawaited(controller.close()));
        auth = authChanges?.listen((_) {
          unawaited(emit());
        });
        catchup = Timer.periodic(const Duration(seconds: 15), (_) => refresh());
        unawaited(
          emit().then((_) {
            refresh();
            return connect();
          }),
        );
      },
      onCancel: stop,
    );
    return controller.stream;
  }
}
