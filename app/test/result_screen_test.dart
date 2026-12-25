import 'dart:convert';
import 'dart:typed_data';

import 'package:avatar_studio/models/preset.dart';
import 'package:avatar_studio/models/render_job.dart';
import 'package:avatar_studio/screens/result_screen.dart';
import 'package:avatar_studio/services/api_client.dart';
import 'package:avatar_studio/services/device_store.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:http/http.dart' as http;
import 'package:http/testing.dart';

// 1×1 PNG, aby šel výsledek dekódovat.
final _png = base64Decode(
  'iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8BQDwAEhQGAhKmMIQAAAABJRU5ErkJggg==',
);

void main() {
  // Regrese: po uspání appky SSE skončí bez konce renderu a první dotaz
  // na stav spadne (síť se teprve probouzí). Stará verze to zkusila jen
  // jednou a zůstala viset na průběhu navždy.
  testWidgets('po uspání se render znovu napojí a ukáže výsledek', (
    tester,
  ) async {
    var gets = 0;
    final client = MockClient((req) async {
      final path = req.url.path;
      if (path == '/v1/renders/j1/events') {
        return http.Response(
          'event: progress\ndata: ${jsonEncode({'job_id': 'j1', 'status': 'running', 'percent': 40})}\n\n',
          200,
        );
      }
      if (path == '/v1/renders/j1') {
        if (gets++ == 0) throw http.ClientException('network is down');
        return http.Response(
          jsonEncode({'job_id': 'j1', 'status': 'done', 'percent': 100}),
          200,
        );
      }
      if (path == '/v1/renders/j1/result') {
        return http.Response.bytes(Uint8List.fromList(_png), 200);
      }
      return http.Response('{}', 404);
    });
    final api = ApiClient(
      baseUrl: 'http://api',
      client: client,
      store: MemoryDeviceStore(token: 't'),
    );

    // Skutečné časovače: HTTP mock i znovu-napojení běží v reálném čase.
    await tester.runAsync(() async {
      await tester.pumpWidget(
        MaterialApp(
          home: ResultScreen(
            api: api,
            job: RenderJob.fromJson({'job_id': 'j1', 'status': 'queued'}),
            preset: Preset.fromJson({'id': 'p', 'display_name': 'Test'}),
          ),
        ),
      );

      for (var i = 0; i < 16; i++) {
        await Future<void>.delayed(const Duration(milliseconds: 500));
        await tester.pump();
        if (find.text('Zkusit jiný styl').evaluate().isNotEmpty) break;
      }
    });
    await tester.pump();

    expect(find.text('Zkusit jiný styl'), findsOneWidget);
  });
}
