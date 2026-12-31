import 'dart:convert';

import 'package:avatar_studio/screens/identities_screen.dart';
import 'package:avatar_studio/services/api_client.dart';
import 'package:avatar_studio/services/device_store.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';

/// Server se dvěma identitami; zařízení lokálně zná jen jednu
/// (např. po reinstalaci), limit je 2.
class _Server {
  final faces = <String>['f2', 'f1'];
  final deleted = <String>[];

  late final client = MockClient((req) async {
    final path = req.url.path;
    if (path == '/v1/devices') {
      return http.Response(jsonEncode({'device_token': 'tok'}), 201);
    }
    if (req.method == 'GET' && path == '/v1/faces') {
      return http.Response(
          jsonEncode({
            'limit': 2,
            'faces': [
              for (final (i, id) in faces.indexed)
                {
                  'face_id': id,
                  'created_at': '2026-12-${29 - i}T10:00:00Z',
                  'photos': 3,
                  'train_state': i == 0 ? 'done' : 'none',
                }
            ],
          }),
          200);
    }
    if (req.method == 'GET' && path.endsWith('/thumb')) {
      return http.Response(jsonEncode({'error': 'identita nenalezena'}), 404);
    }
    if (req.method == 'DELETE' && path.startsWith('/v1/faces/')) {
      final id = path.split('/').last;
      deleted.add(id);
      faces.remove(id);
      return http.Response('', 204);
    }
    return http.Response(jsonEncode({'error': 'not found'}), 404);
  });
}

void main() {
  testWidgets('identitu jde smazat po jedné a seznam se obnoví',
      (tester) async {
    final server = _Server();
    final store = MemoryDeviceStore()..faces = ['f1'];
    final api =
        ApiClient(baseUrl: 'http://api', client: server.client, store: store);
    bool? result;

    await tester.pumpWidget(MaterialApp(
      home: Builder(
        builder: (context) => Scaffold(
          body: TextButton(
            onPressed: () async {
              result = await Navigator.of(context).push<bool>(
                MaterialPageRoute(builder: (_) => IdentitiesScreen(api: api)),
              );
            },
            child: const Text('otevřít'),
          ),
        ),
      ),
    ));
    await tester.tap(find.text('otevřít'));
    await tester.pumpAndSettle();

    // Server je zdroj pravdy: ukáže i identitu, kterou zařízení neznalo.
    expect(find.byKey(const Key('face-f1')), findsOneWidget);
    expect(find.byKey(const Key('face-f2')), findsOneWidget);
    expect(find.textContaining('vejde 2, teď máš 2'), findsOneWidget);
    expect(find.textContaining('model podoby hotový'), findsOneWidget);
    expect(store.faces, ['f2', 'f1']);

    // Zrušení nic nesmaže.
    await tester.tap(find.byKey(const Key('delete-f2')));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Zrušit'));
    await tester.pumpAndSettle();
    expect(server.deleted, isEmpty);

    await tester.tap(find.byKey(const Key('delete-f2')));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const Key('confirm-delete')));
    await tester.pumpAndSettle();

    expect(server.deleted, ['f2']);
    expect(find.byKey(const Key('face-f2')), findsNothing);
    expect(find.byKey(const Key('face-f1')), findsOneWidget);
    expect(store.faces, ['f1']);

    // Zpět: obrazovka hlásí, že se mazalo.
    await tester.pageBack();
    await tester.pumpAndSettle();
    expect(result, isTrue);
  });
}
