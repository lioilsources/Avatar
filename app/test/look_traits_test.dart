import 'package:avatar_studio/models/attribute.dart';
import 'package:avatar_studio/models/preset.dart';
import 'package:flutter_test/flutter_test.dart';

/// Výřez `/v1/attributes` s atributy, které server čte ze selfie.
final AttributeCatalog kCatalog = AttributeCatalog.fromJson(const {
  'groups': [
    {'id': 'subject', 'label': {'cs': 'Kdo'}},
    {'id': 'hair', 'label': {'cs': 'Vlasy'}},
    {'id': 'accessories', 'label': {'cs': 'Doplňky'}},
  ],
  'attributes': {
    'gender': {
      'type': 'discrete',
      'group': 'subject',
      'default': 'unspecified',
      'options': ['unspecified', 'woman', 'man', 'androgynous'],
    },
    'hair_color': {
      'type': 'discrete',
      'group': 'hair',
      'default': 'original',
      'options': ['original', 'black', 'auburn', 'blonde'],
    },
    'hair_style': {
      'type': 'discrete',
      'group': 'hair',
      'default': 'original',
      'options': ['original', 'short', 'bob'],
    },
    'glasses': {
      'type': 'discrete',
      'group': 'accessories',
      'default': 'none',
      'options': ['none', 'glasses', 'sunglasses'],
    },
  },
});

Preset preset(String category, {List<String>? supports}) => Preset(
      id: 'fullbody-$category',
      version: 1,
      category: category,
      label: const {'cs': 'Postava'},
      supportsAttrs:
          supports ?? const ['gender', 'hair_color', 'hair_style', 'glasses'],
      requiredAttrs: const ['gender'],
      profile: 'final',
      licenseTier: 'safe',
      pose: 'standing',
    );

const traits = {
  'gender': 'man',
  'hair_color': 'auburn',
  'hair_style': 'short',
  'glasses': 'glasses',
  'age': 'forties', // katalog ho nezná — nesmí se dosadit
};

void main() {
  test('stylizovaný preset dostane rysy, uživatelovy volby zůstanou', () {
    final look = Look()
      ..setDiscrete('hair_color', 'blonde', 'original')
      // Uživatel sáhl na účes a vrátil ho „podle fotky“ — taky volba.
      ..setDiscrete('hair_style', 'bob', 'original')
      ..setDiscrete('hair_style', 'original', 'original');

    look.applyTraits(traits, kCatalog, preset('anime'));

    expect(look.toJson(), {
      'gender': 'man',
      'hair_color': 'blonde',
      'glasses': 'glasses',
    });
    expect(look.missingRequired(preset('anime')), isEmpty,
        reason: 'povinné pohlaví je předvybrané');
  });

  test('realistický preset dostane jen povinné pohlaví', () {
    final look = Look()..applyTraits(traits, kCatalog, preset('realistic'));
    expect(look.toJson(), {'gender': 'man'});
  });

  test('změna předvyplněné volby na výchozí se pošle výslovně', () {
    final look = Look()..applyTraits(traits, kCatalog, preset('anime'));
    look.setDiscrete('glasses', 'none', 'none');
    expect(look.discrete('glasses'), 'none',
        reason: 'jinak by ji server doplnil z fotky zpátky');

    // Další dosazení (třeba po změně stylu) ji už nepřepíše.
    look.applyTraits(traits, kCatalog, preset('anime'));
    expect(look.discrete('glasses'), 'none');
  });

  test('změna stylu zahodí nepotvrzené předvyplnění, potvrzené drží', () {
    final look = Look()..applyTraits(traits, kCatalog, preset('anime'));
    look.setDiscrete('hair_color', 'black', 'original');

    final realistic = preset('realistic');
    look.retainSupported(realistic);
    look.applyTraits(traits, kCatalog, realistic);
    expect(look.toJson(), {'gender': 'man', 'hair_color': 'black'});
  });

  test('kopie z editoru si pamatuje, na co uživatel sáhl', () {
    final look = Look()..applyTraits(traits, kCatalog, preset('anime'));
    final edited = look.copy()..setDiscrete('gender', 'woman', 'unspecified');

    edited.dropPrefilled();
    expect(edited.toJson(), {'gender': 'woman'});
    expect(look.discrete('gender'), 'man', reason: 'originál se nezměnil');
  });
}
