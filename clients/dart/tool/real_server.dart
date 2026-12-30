import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'package:novabase_offline/novabase_offline.dart';

Future<void> main() async {
  final args = jsonDecode(await stdin.transform(utf8.decoder).join());
  final token = args['token'] as String;
  var wireToken = token;
  final server = Uri.parse(args['origin'] as String);
  final path = args['local'] as String;
  final item = args['item'] as String;
  OfflineCollection open(
    String c, {
    String? local,
    ({String field, Object equals})? slice,
  }) => OfflineCollection(
    databasePath: local ?? path,
    slice: slice,
    server: server,
    authCollectionId: args['authCollection'],
    accountId: args['account'],
    collection: c,
    getToken: () => wireToken,
  );
  var first = open('work_items');
  final other = open('notes');
  final peer = open('work_items', local: '$path.peer');
  final slice = open('work_items', slice: (field: 'text', equals: 'Fixture 1'));
  try {
    await first.sync();
    await other.sync();
    await peer.sync();
    await slice.sync();
    if ((await slice.list()).length != 1)
      throw StateError('Slice did not isolate a single record');
    await first.create({
      'owner': args['account'],
      'text': 'created by Dart client',
    });
    await first.update(item, {'text': 'changed by Dart client'});
    await peer.update(item, {'detail': 'independent Dart device edit'});
    await other.remove(args['remove']);
    await first.close();
    first = open('work_items');
    final cached = await first.list();
    if (cached.where((r) => r['status'] == 'pending').length != 2)
      throw StateError('Pending writes did not survive reopening SQLite');
    final sent = await first.sync(), removed = await other.sync();
    if (sent.applied != 2 || sent.conflicts != 0 || removed.applied != 1)
      throw StateError('Unexpected sync results: $sent / $removed');
    final merged = await peer.sync();
    if (merged.applied != 1 || merged.conflicts != 0)
      throw StateError('Disjoint writes did not merge');
    await first.sync();
    final refreshed = await first.list();
    if (!refreshed.any(
      (r) =>
          r['id'] == item &&
          r['values']['text'] == 'changed by Dart client' &&
          r['values']['detail'] == 'independent Dart device edit',
    ))
      throw StateError('Merged device writes missing');
    if (!refreshed.any((r) => r['values']['text'] == 'created by Dart client'))
      throw StateError('Missing created record');
    final current = refreshed.firstWhere((r) => r['id'] == item);
    await first.queueChangeSet([
      {
        'kind': 'update',
        'id': item,
        'revision': current['revision'],
        'values': {'text': 'atomic Dart change'},
      },
      {
        'kind': 'create',
        'collection': 'notes',
        'id': 'dartreceipt0001',
        'values': {'content': 'atomic Dart receipt'},
      },
    ]);
    await first.close();
    first = open('work_items');
    if (!(await first.list()).any(
      (r) => r['id'] == item && r['status'] == 'pending',
    ))
      throw StateError('Atomic outbox did not survive reopening SQLite');
    final group = await first.sync();
    if (group.applied != 1 || group.conflicts != 0)
      throw StateError('Atomic change set did not commit: $group');
    final initial = Completer<void>(),
        updated = Completer<void>(),
        cleared = Completer<void>();
    final authChanges = StreamController<void>();
    final watcher = first.watch(authChanges: authChanges.stream).listen((s) {
      if (s.source == 'server' && !initial.isCompleted) initial.complete();
      if (s.items.any(
            (r) =>
                r['status'] == 'confirmed' &&
                r['values']['text'] == 'Remote live Dart update',
          ) &&
          !updated.isCompleted)
        updated.complete();
      if (s.source == 'signed-out' && s.items.isEmpty && !cleared.isCompleted)
        cleared.complete();
    });
    try {
      await initial.future.timeout(const Duration(seconds: 6));
      // Allow the subscription to settle, then perform an independent HTTP
      // write. The expected notification is quicker than periodic catch-up.
      await Future<void>.delayed(const Duration(milliseconds: 450));
      final http = HttpClient();
      try {
        final r = await http.patchUrl(
          server.resolve('/api/collections/work_items/records/$item'),
        );
        r.headers.set(HttpHeaders.authorizationHeader, token);
        r.headers.contentType = ContentType.json;
        r.write(jsonEncode({'text': 'Remote live Dart update'}));
        final resp = await r.close();
        await resp.drain<void>();
        if (resp.statusCode != 200)
          throw StateError('Independent write blocked');
      } finally {
        http.close(force: true);
      }
      await updated.future.timeout(const Duration(seconds: 6));
      wireToken = '';
      authChanges.add(null);
      await cleared.future.timeout(const Duration(seconds: 3));
    } finally {
      await watcher.cancel();
      await authChanges.close();
      wireToken = token;
    }
    await first.purge();
    if ((await first.list()).isNotEmpty) throw StateError('Cache purge failed');
    stdout.writeln(
      'PASS native Dart SQLite: two device caches merged disjoint writes, isolated slice, atomic queue survives reopen, real SSE update, auth purge',
    );
  } finally {
    await first.close();
    await other.close();
    await peer.close();
    await slice.close();
  }
}
