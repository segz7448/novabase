import 'dart:convert';
import 'dart:io';
import 'package:novabase_offline/novabase_offline.dart';

Future<void> main() async {
  final args = jsonDecode(await stdin.transform(utf8.decoder).join());
  final token = args['token'] as String;
  final server = Uri.parse(args['origin'] as String);
  final path = args['local'] as String;
  final item = args['item'] as String;
  OfflineCollection open(String c) => OfflineCollection(
    databasePath: path,
    server: server,
    authCollectionId: args['authCollection'],
    accountId: args['account'],
    collection: c,
    getToken: () => token,
  );
  var first = open('work_items');
  final other = open('notes');
  try {
    await first.sync();
    await other.sync();
    await first.create({
      'owner': args['account'],
      'text': 'created by Dart client',
    });
    await first.update(item, {'text': 'changed by Dart client'});
    await other.remove(args['remove']);
    await first.close();
    first = open('work_items');
    final cached = await first.list();
    if (cached.where((r) => r['status'] == 'pending').length != 2)
      throw StateError('Pending writes did not survive reopening SQLite');
    final sent = await first.sync(), removed = await other.sync();
    if (sent.applied != 2 || sent.conflicts != 0 || removed.applied != 1)
      throw StateError('Unexpected sync results: $sent / $removed');
    final refreshed = await first.list();
    if (!refreshed.any((r) => r['values']['text'] == 'created by Dart client'))
      throw StateError('Missing created record');
    await first.purge();
    if ((await first.list()).isNotEmpty) throw StateError('Cache purge failed');
    stdout.writeln(
      'PASS native Dart SQLite: 2 collections, queue survives reopen, 3 writes applied, no conflicts, purge confirmed',
    );
  } finally {
    await first.close();
    await other.close();
  }
}
