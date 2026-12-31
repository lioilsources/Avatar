import 'dart:convert';
import 'dart:typed_data';

import 'package:avatar_studio/services/api_client.dart';
import 'package:avatar_studio/services/device_store.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';

/// Falešný server: zaznamená požadavky a odpoví podle cesty.
class FakeServer {
  final requests = <http.Request>[];
  int devices = 0;
  String validToken = 'tok-1';

  /// Identity na serveru, nejstarší první.
  final faces = <String>[];
  int faceLimit = 3;

  late final client = MockClient((req) async {
    requests.add(req);
    final path = req.url.path;
    if (path == '/v1/devices') {
      devices++;
      validToken = 'tok-$devices';
      return http.Response(jsonEncode({'device_id': 'd', 'device_token': validToken}), 201);
    }
    if (req.headers['Authorization'] != 'Bearer $validToken') {
      return http.Response(jsonEncode({'error': 'unauthorized'}), 401);
    }
    switch ((req.method, path)) {
      case ('POST', '/v1/consents'):
        return http.Response(jsonEncode({'accepted': true}), 201);
      case ('POST', '/v1/faces'):
        if (faces.length >= faceLimit) {
          return http.Response.bytes(
              utf8.encode(jsonEncode({'error': 'Máš už $faceLimit identity', 'code': 'face_limit', 'limit': faceLimit})),
              429);
        }
        final id = 'f-${requests.length}';
        faces.add(id);
        return http.Response(jsonEncode({'face_id': id}), 201);
      case ('GET', '/v1/faces'):
        return http.Response(
            jsonEncode({
              'limit': faceLimit,
              'faces': [
                for (final id in faces.reversed)
                  {'face_id': id, 'created_at': '2026-12-31T10:00:00Z', 'photos': 1, 'train_state': 'none'}
              ],
            }),
            200);
      case ('DELETE', _):
        faces.remove(path.split('/').last);
        return http.Response('', 204);
      case ('GET', '/v1/renders/j1'):
        return http.Response.bytes(
            utf8.encode(jsonEncode({'job_id': 'j1', 'status': 'queued', 'stage': 'čeká na GPU', 'percent': 0})), 200);
    }
    return http.Response(jsonEncode({'error': 'not found'}), 404);
  });
}

void main() {
  test('první požadavek zaregistruje zařízení a token uloží', () async {
    final server = FakeServer();
    final store = MemoryDeviceStore();
    final api = ApiClient(baseUrl: 'http://api', client: server.client, store: store);

    final job = await api.getRender('j1');
    expect(job.stage, 'čeká na GPU');
    expect(server.devices, 1);
    expect(store.token, 'tok-1');
    expect(server.requests.last.headers['Authorization'], 'Bearer tok-1');

    // Druhý požadavek už neregistruje.
    await api.getRender('j1');
    expect(server.devices, 1);
  });

  test('zneplatněný token: nová registrace a opakování požadavku', () async {
    final server = FakeServer();
    final store = MemoryDeviceStore(token: 'stary', consent: kConsentVersion);
    final api = ApiClient(baseUrl: 'http://api', client: server.client, store: store);

    await api.getRender('j1');
    expect(server.devices, 1);
    expect(store.token, 'tok-1');
    // Nové zařízení na serveru nemá souhlas — appka se musí zeptat znovu.
    expect(await api.hasConsent(), isFalse);
  });

  test('souhlas, upload a smazání všech dat', () async {
    final server = FakeServer();
    final store = MemoryDeviceStore();
    final api = ApiClient(baseUrl: 'http://api', client: server.client, store: store);

    expect(await api.hasConsent(), isFalse);
    await api.recordConsent();
    expect(await api.hasConsent(), isTrue);
    final body = jsonDecode(server.requests.last.body) as Map<String, dynamic>;
    expect(body, {'version': kConsentVersion, 'adult': true, 'own_face': true});

    final photo = (name: 'a.jpg', bytes: Uint8List.fromList([1, 2, 3]));
    final f1 = await api.createFace([photo]);
    final f2 = await api.createFace([photo]);
    expect(store.faces, [f1, f2]);

    expect(await api.deleteAllFaces(), 2);
    final deletes = server.requests.where((r) => r.method == 'DELETE').map((r) => r.url.path);
    expect(deletes, ['/v1/faces/$f2', '/v1/faces/$f1']);
    expect(store.faces, isEmpty);
  });

  test('smazání všech dat bere identity ze serveru, ne z lokálního seznamu', () async {
    final server = FakeServer()..faces.addAll(['stara-1', 'stara-2']);
    final store = MemoryDeviceStore();
    final api = ApiClient(baseUrl: 'http://api', client: server.client, store: store);

    // Zařízení o identitách neví (reinstalace), server je pořád drží.
    expect(store.faces, isEmpty);
    expect(await api.deleteAllFaces(), 2);
    expect(server.faces, isEmpty);
  });

  test('plný limit identit vrátí kód face_limit', () async {
    final server = FakeServer()..faceLimit = 1;
    final api = ApiClient(baseUrl: 'http://api', client: server.client, store: MemoryDeviceStore());
    final photo = (name: 'a.jpg', bytes: Uint8List.fromList([1]));
    await api.createFace([photo]);
    await expectLater(
      api.createFace([photo]),
      throwsA(isA<ApiException>()
          .having((e) => e.code, 'code', 'face_limit')
          .having((e) => e.statusCode, 'statusCode', 429)),
    );
  });
}
