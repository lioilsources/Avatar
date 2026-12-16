import 'package:avatar_studio/models/attribute.dart';
import 'package:avatar_studio/models/preset.dart';
import 'package:flutter_test/flutter_test.dart';

/// Výřez odpovědi `/v1/attributes` ve tvaru, v jakém ji posílá server.
const Map<String, dynamic> kCatalogJson = {
  'version': 2,
  'groups': [
    {'id': 'body', 'label': {'cs': 'Postava', 'en': 'Body'}},
    {'id': 'hair', 'label': {'cs': 'Vlasy', 'en': 'Hair'}},
    {'id': 'jewelry', 'label': {'cs': 'Šperky', 'en': 'Jewelry'}},
    {'id': 'skin', 'label': {'cs': 'Pleť', 'en': 'Skin'}},
    {'id': 'scene', 'label': {'cs': 'Póza', 'en': 'Pose'}},
  ],
  'attributes': {
    'build': {
      'layer': 'prompt',
      'type': 'discrete',
      'group': 'body',
      'order': 1,
      'label': {'cs': 'Stavba těla', 'en': 'Build'},
      'default': 'average',
      'options': ['average', 'slim', 'curvy'],
      'option_labels': {
        'cs': {'average': 'Běžná', 'slim': 'Štíhlá', 'curvy': 'S křivkami'},
      },
    },
    'bust': {
      'layer': 'prompt',
      'type': 'discrete',
      'group': 'body',
      'order': 4,
      'label': {'cs': 'Poprsí'},
      'default': 'average',
      'options': ['average', 'small', 'large'],
    },
    'hair_style': {
      'layer': 'mask',
      'type': 'discrete',
      'group': 'hair',
      'order': 1,
      'label': {'cs': 'Účes'},
      'default': 'original',
      'options': ['original', 'buzz', 'bob'],
      'option_labels': {
        'cs': {'original': 'Podle fotky', 'buzz': 'Ježek', 'bob': 'Mikádo'},
      },
    },
    'piercings': {
      'layer': 'prompt',
      'type': 'multi',
      'group': 'jewelry',
      'order': 3,
      'label': {'cs': 'Piercing'},
      'default': <String>[],
      'options': ['nose', 'septum', 'lip'],
      'option_labels': {
        'cs': {'nose': 'Nos', 'septum': 'Septum', 'lip': 'Ret'},
      },
      'max': 2,
    },
    'skin_tone': {
      'layer': 'mask',
      'type': 'continuous',
      'group': 'skin',
      'order': 1,
      'label': {'cs': 'Tón pleti'},
      'default': 0.0,
      'range': [-1.0, 1.0],
    },
    'pose': {
      'layer': 'control',
      'type': 'discrete',
      'group': 'scene',
      'order': 0,
      'label': {'cs': 'Póza'},
      'default': 'standing',
      'options': ['standing', 'sitting', 'walking'],
      'option_labels': {
        'cs': {'standing': 'Stojí', 'sitting': 'Sedí', 'walking': 'Jde'},
      },
    },
  },
};

Preset presetWith(List<String> attrs, {String? pose}) => Preset(
      id: 'test',
      version: 1,
      category: 'realistic',
      label: const {'cs': 'Test'},
      supportsAttrs: attrs,
      profile: 'final',
      licenseTier: 'safe',
      pose: pose,
    );

void main() {
  final catalog = AttributeCatalog.fromJson(kCatalogJson);

  group('AttributeCatalog', () {
    test('načte typy, názvy a rozsahy', () {
      expect(catalog.attributes, hasLength(6));

      final build = catalog.attributes['build']!;
      expect(build.type, AttrType.discrete);
      expect(build.displayName, 'Stavba těla');
      expect(build.optionName('curvy'), 'S křivkami');

      final piercings = catalog.attributes['piercings']!;
      expect(piercings.type, AttrType.multi);
      expect(piercings.maxCount, 2);

      final skin = catalog.attributes['skin_tone']!;
      expect(skin.type, AttrType.continuous);
      expect((skin.min, skin.max), (-1.0, 1.0));
    });

    test('volba bez názvu dostane zlidštěný klíč', () {
      expect(catalog.attributes['bust']!.optionName('small'), 'small');
      expect(catalog.attributes['build']!.optionName('plus_size'), 'plus size');
    });

    test('taby obsahují jen to, co preset umí, v pořadí skupin', () {
      final tabs = catalog.forPreset(presetWith(['piercings', 'bust', 'build']));

      expect(tabs.map((t) => t.group.id), ['body', 'jewelry']);
      // Uvnitř skupiny podle `order`, ne podle abecedy ani pořadí v presetu.
      expect(tabs.first.attributes.map((a) => a.id), ['build', 'bust']);
    });

    test('preset bez atributů nemá žádný tab', () {
      expect(catalog.forPreset(presetWith(const [])), isEmpty);
    });
  });

  group('Look', () {
    test('výchozí volba se do receptu neposílá', () {
      final look = Look();
      look.setDiscrete('build', 'curvy', 'average');
      expect(look.toJson(), {'build': 'curvy'});

      look.setDiscrete('build', 'average', 'average');
      expect(look.isEmpty, isTrue);
    });

    test('multi hlídá strop a prázdný výběr zmizí', () {
      final def = catalog.attributes['piercings']!;
      final look = Look();

      expect(look.toggleMulti(def, 'nose'), isTrue);
      expect(look.toggleMulti(def, 'lip'), isTrue);
      expect(look.toggleMulti(def, 'septum'), isFalse, reason: 'strop je 2');
      expect(look.multi('piercings'), ['nose', 'lip']);

      look.toggleMulti(def, 'nose');
      look.toggleMulti(def, 'lip');
      expect(look.isEmpty, isTrue);
    });

    test('posuvník se zaokrouhlí a návrat na výchozí hodnotu ho odebere', () {
      final def = catalog.attributes['skin_tone']!;
      final look = Look();

      look.setNumber(def, 0.7000000001);
      expect(look.toJson(), {'skin_tone': 0.7});

      look.setNumber(def, 0.001);
      expect(look.isEmpty, isTrue);
    });

    test('změna stylu vyhodí atributy, které nový styl neumí', () {
      final look = Look({'build': 'curvy', 'hair_style': 'buzz'});
      look.retainSupported(presetWith(['hair_style']));
      expect(look.toJson(), {'hair_style': 'buzz'});
    });

    test('počet změn se skloňuje', () {
      expect(Look({'a': 'x'}).countLabel, '1 změna');
      expect(Look({'a': 'x', 'b': 'x', 'c': 'x'}).countLabel, '3 změny');
      expect(Look({'a': 'x', 'b': 'x', 'c': 'x', 'd': 'x', 'e': 'x'}).countLabel, '5 změn');
    });

    test('kopie je nezávislá — zavření editoru bez uložení nic nezmění', () {
      final original = Look({'build': 'curvy'});
      final edited = original.copy()..setDiscrete('bust', 'small', 'average');

      expect(original.count, 1);
      expect(edited.count, 2);
    });
  });

  test('povinné pohlaví chybí, dokud ho recept nezvolí', () {
    final p = Preset(
      id: 'fullbody',
      version: 1,
      category: 'realistic',
      label: const {'cs': 'Postava'},
      supportsAttrs: const ['gender', 'pose'],
      requiredAttrs: const ['gender'],
      profile: 'final',
      licenseTier: 'safe',
      pose: 'standing',
    );
    final look = Look();
    expect(look.missingRequired(p), ['gender']);
    look.setDiscrete('gender', 'man', 'unspecified');
    expect(look.missingRequired(p), isEmpty);
    look.setDiscrete('gender', 'unspecified', 'unspecified');
    expect(look.missingRequired(p), ['gender']);
  });
}
