import 'package:avatar_studio/models/attribute.dart';
import 'package:avatar_studio/screens/look_screen.dart';
import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';

import 'look_test.dart' show kCatalogJson, presetWith;

void main() {
  final catalog = AttributeCatalog.fromJson(kCatalogJson);

  /// Otevře editor nad tlačítkem a zachytí, co vrátí přes Navigator.pop.
  Future<Look? Function()> openEditor(
    WidgetTester tester, {
    required List<String> attrs,
    String? pose,
    Look? initial,
  }) async {
    Look? result;
    await tester.pumpWidget(MaterialApp(
      home: Builder(
        builder: (context) => Scaffold(
          body: TextButton(
            onPressed: () async {
              result = await Navigator.of(context).push<Look>(
                MaterialPageRoute(
                  builder: (_) => LookScreen(
                    catalog: catalog,
                    preset: presetWith(attrs, pose: pose),
                    initial: initial ?? Look(),
                  ),
                ),
              );
            },
            child: const Text('otevřít'),
          ),
        ),
      ),
    ));
    await tester.tap(find.text('otevřít'));
    await tester.pumpAndSettle();
    return () => result;
  }

  testWidgets('ukáže jen taby, které preset umí', (tester) async {
    await openEditor(tester, attrs: ['build', 'hair_style']);

    expect(find.widgetWithText(Tab, 'Postava'), findsOneWidget);
    expect(find.widgetWithText(Tab, 'Vlasy'), findsOneWidget);
    expect(find.widgetWithText(Tab, 'Šperky'), findsNothing);
    expect(find.widgetWithText(Tab, 'Póza'), findsNothing);
  });

  testWidgets('volby se vrátí jako recept jen se změnami', (tester) async {
    final result = await openEditor(
      tester,
      attrs: ['build', 'bust', 'hair_style', 'piercings'],
    );

    await tester.tap(find.byKey(const ValueKey('build:curvy')));
    await tester.pump();

    await tester.tap(find.widgetWithText(Tab, 'Vlasy'));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const ValueKey('hair_style:buzz')));
    await tester.pump();

    await tester.tap(find.widgetWithText(Tab, 'Šperky'));
    await tester.pumpAndSettle();
    await tester.tap(find.byKey(const ValueKey('piercings:nose')));
    await tester.pump();

    expect(find.text('Hotovo (3 změny)'), findsOneWidget);
    await tester.tap(find.text('Hotovo (3 změny)'));
    await tester.pumpAndSettle();

    expect(result()!.toJson(), {
      'build': 'curvy',
      'hair_style': 'buzz',
      'piercings': ['nose'],
    });
  });

  testWidgets('na stropu voleb jde už jen odebírat', (tester) async {
    await openEditor(tester, attrs: ['piercings']);

    await tester.tap(find.byKey(const ValueKey('piercings:nose')));
    await tester.pump();
    await tester.tap(find.byKey(const ValueKey('piercings:lip')));
    await tester.pump();

    FilterChip chip(String o) =>
        tester.widget<FilterChip>(find.byKey(ValueKey('piercings:$o')));
    expect(chip('septum').onSelected, isNull, reason: 'strop 2 je vyčerpaný');
    expect(chip('nose').onSelected, isNotNull);
  });

  testWidgets('póza se předvolí podle presetu a její výběr nic neposílá',
      (tester) async {
    final result =
        await openEditor(tester, attrs: ['pose'], pose: 'sitting');

    ChoiceChip chip(String o) =>
        tester.widget<ChoiceChip>(find.byKey(ValueKey('pose:$o')));
    // Tabulka má výchozí „standing“, preset ale říká „sitting“.
    expect(chip('sitting').selected, isTrue);
    expect(chip('standing').selected, isFalse);

    await tester.tap(find.byKey(const ValueKey('pose:walking')));
    await tester.pump();
    await tester.tap(find.byKey(const ValueKey('pose:sitting')));
    await tester.pump();

    await tester.tap(find.text('Hotovo'));
    await tester.pumpAndSettle();
    expect(result()!.isEmpty, isTrue);
  });

  testWidgets('vynulování smaže všechny změny', (tester) async {
    await openEditor(
      tester,
      attrs: ['build'],
      initial: Look({'build': 'slim'}),
    );
    expect(find.text('Hotovo (1 změna)'), findsOneWidget);

    await tester.tap(find.text('Vynulovat'));
    await tester.pump();
    expect(find.text('Hotovo'), findsOneWidget);
  });

  testWidgets('šipka zpět změny zahodí', (tester) async {
    final result = await openEditor(tester, attrs: ['build']);

    await tester.tap(find.byKey(const ValueKey('build:slim')));
    await tester.pump();
    await tester.pageBack();
    await tester.pumpAndSettle();

    expect(result(), isNull);
  });
}
