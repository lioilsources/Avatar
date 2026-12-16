import 'package:avatar_studio/models/render_job.dart';
import 'package:avatar_studio/screens/consent_screen.dart';
import 'package:avatar_studio/screens/result_screen.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

void main() {
  testWidgets('souhlas jde potvrdit až po obou zaškrtnutích', (tester) async {
    // Vyšší plocha, ať je celý formulář vidět bez scrollování.
    tester.view.physicalSize = const Size(800, 1600);
    tester.view.devicePixelRatio = 1;
    addTearDown(tester.view.reset);
    bool? result;
    await tester.pumpWidget(MaterialApp(
      home: Builder(
        builder: (context) => Scaffold(
          body: TextButton(
            onPressed: () async {
              result = await Navigator.of(context).push<bool>(
                MaterialPageRoute(builder: (_) => const ConsentScreen()),
              );
            },
            child: const Text('otevřít'),
          ),
        ),
      ),
    ));
    await tester.tap(find.text('otevřít'));
    await tester.pumpAndSettle();

    expect(find.text(kPrivacyUrl), findsOneWidget);
    FilledButton agree() => tester.widget<FilledButton>(find.widgetWithText(FilledButton, 'Souhlasím'));
    expect(agree().onPressed, isNull);

    await tester.tap(find.byKey(const Key('consent-adult')));
    await tester.pump();
    expect(agree().onPressed, isNull, reason: 'jen 18+ nestačí');

    await tester.tap(find.byKey(const Key('consent-own-face')));
    await tester.pump();
    expect(agree().onPressed, isNotNull);

    await tester.tap(find.text('Souhlasím'));
    await tester.pumpAndSettle();
    expect(result, isTrue);
  });

  testWidgets('čekající render ukazuje „Čeká na GPU“', (tester) async {
    await tester.pumpWidget(const MaterialApp(
      home: Scaffold(
        body: RenderProgress(
          job: RenderJob(id: 'j', status: JobStatus.queued, percent: 0, stage: 'čeká na GPU'),
        ),
      ),
    ));
    expect(find.text('Čeká na GPU…'), findsOneWidget);

    await tester.pumpWidget(const MaterialApp(
      home: Scaffold(
        body: RenderProgress(
          job: RenderJob(id: 'j', status: JobStatus.running, percent: 40, stage: 'renderuju'),
        ),
      ),
    ));
    expect(find.text('renderuju'), findsOneWidget);
    expect(find.text('40 %'), findsOneWidget);
  });
}
