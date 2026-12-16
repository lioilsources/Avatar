import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

/// Adresa zásad ochrany soukromí.
const String kPrivacyUrl = 'https://lioilsources.github.io/Avatar/privacy.html';

/// Souhlas před prvním uploadem. Fotka obličeje je biometrický údaj
/// (GDPR čl. 9), takže bez výslovného souhlasu neodejde z telefonu.
///
/// Vrací přes Navigator.pop `true`, když uživatel souhlasí.
class ConsentScreen extends StatefulWidget {
  const ConsentScreen({super.key});

  @override
  State<ConsentScreen> createState() => _ConsentScreenState();
}

class _ConsentScreenState extends State<ConsentScreen> {
  bool _adult = false;
  bool _ownFace = false;

  @override
  Widget build(BuildContext context) {
    final text = Theme.of(context).textTheme;
    return Scaffold(
      appBar: AppBar(title: const Text('Než nahraješ fotky')),
      body: ListView(
        padding: const EdgeInsets.all(16),
        children: [
          Text('Co se s fotkami stane', style: text.titleMedium),
          const SizedBox(height: 8),
          const _Point('Fotky se nahrají na náš server a z nich se na našem '
              'GPU stroji vytvoří tvůj avatar a osobní model podoby (LoRA).'),
          const _Point('Po natrénování modelu se zdrojové fotky smažou; zůstane '
              'jen jedna referenční fotka, bez které by nešly další portréty.'),
          const _Point('Hotové obrázky se mažou po 30 dnech.'),
          const _Point('Všechno, včetně modelu podoby, smažeš kdykoli přes '
              '„Smazat moje data“ v menu appky.'),
          const _Point('Fotky nikomu neprodáváme ani nesdílíme a netrénujeme '
              'na nich žádné jiné modely.'),
          const SizedBox(height: 8),
          Text('Podrobnosti:', style: text.bodySmall),
          Row(
            children: [
              const Expanded(child: SelectableText(kPrivacyUrl)),
              IconButton(
                tooltip: 'Zkopírovat odkaz',
                icon: const Icon(Icons.copy, size: 18),
                onPressed: () {
                  Clipboard.setData(const ClipboardData(text: kPrivacyUrl));
                  ScaffoldMessenger.of(context).showSnackBar(
                    const SnackBar(content: Text('Odkaz zkopírován')),
                  );
                },
              ),
            ],
          ),
          const Divider(height: 32),
          CheckboxListTile(
            key: const Key('consent-adult'),
            value: _adult,
            onChanged: (v) => setState(() => _adult = v ?? false),
            title: const Text('Je mi 18 let nebo víc.'),
            controlAffinity: ListTileControlAffinity.leading,
            contentPadding: EdgeInsets.zero,
          ),
          CheckboxListTile(
            key: const Key('consent-own-face'),
            value: _ownFace,
            onChanged: (v) => setState(() => _ownFace = v ?? false),
            title: const Text('Nahrávám jen fotky svého vlastního obličeje.'),
            controlAffinity: ListTileControlAffinity.leading,
            contentPadding: EdgeInsets.zero,
          ),
          const SizedBox(height: 16),
          FilledButton(
            onPressed: _adult && _ownFace
                ? () => Navigator.of(context).pop(true)
                : null,
            child: const Text('Souhlasím'),
          ),
          TextButton(
            onPressed: () => Navigator.of(context).pop(false),
            child: const Text('Teď ne'),
          ),
        ],
      ),
    );
  }
}

class _Point extends StatelessWidget {
  final String text;
  const _Point(this.text);

  @override
  Widget build(BuildContext context) {
    return Padding(
      padding: const EdgeInsets.only(bottom: 6),
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          const Text('•  '),
          Expanded(child: Text(text)),
        ],
      ),
    );
  }
}
