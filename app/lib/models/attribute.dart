import 'preset.dart';

enum AttrType { continuous, discrete, multi }

AttrType _parseType(String? s) => switch (s) {
      'continuous' => AttrType.continuous,
      'multi' => AttrType.multi,
      _ => AttrType.discrete,
    };

/// Jeden atribut vzhledu tak, jak ho vrací `/v1/attributes`.
///
/// Server posílá jen to, co editor potřebuje k nabídce — jak se volba
/// promítne do promptu, klient neví a vědět nemá.
class AttributeDef {
  final String id;
  final AttrType type;
  final String group;
  final int order;
  final Map<String, String> label;
  final List<String> options;
  final Map<String, Map<String, String>> optionLabels;
  final double min;
  final double max;
  final Object? defaultValue;

  /// Strop počtu voleb u typu multi. 0 = bez stropu.
  final int maxCount;

  const AttributeDef({
    required this.id,
    required this.type,
    required this.group,
    required this.order,
    required this.label,
    required this.options,
    required this.optionLabels,
    required this.min,
    required this.max,
    required this.defaultValue,
    required this.maxCount,
  });

  /// Název pro UI. Preferuje češtinu, spadne na angličtinu, pak na id.
  String get displayName => label['cs'] ?? label['en'] ?? id;

  /// Název volby. Když ho server neposlal, zlidští se klíč.
  String optionName(String option) =>
      optionLabels['cs']?[option] ??
      optionLabels['en']?[option] ??
      option.replaceAll('_', ' ');

  double get defaultNumber => (defaultValue as num?)?.toDouble() ?? 0;

  factory AttributeDef.fromJson(String id, Map<String, dynamic> j) {
    final range = (j['range'] as List<dynamic>? ?? const [])
        .map((e) => (e as num).toDouble())
        .toList(growable: false);
    final labels = <String, Map<String, String>>{};
    (j['option_labels'] as Map<String, dynamic>? ?? const {}).forEach((lang, v) {
      labels[lang] = (v as Map<String, dynamic>)
          .map((k, name) => MapEntry(k, name as String));
    });

    return AttributeDef(
      id: id,
      type: _parseType(j['type'] as String?),
      group: j['group'] as String? ?? '',
      order: (j['order'] as num?)?.toInt() ?? 0,
      label: (j['label'] as Map<String, dynamic>? ?? const {})
          .map((k, v) => MapEntry(k, v as String)),
      options: (j['options'] as List<dynamic>? ?? const [])
          .map((e) => e as String)
          .toList(growable: false),
      optionLabels: labels,
      min: range.length == 2 ? range[0] : -1,
      max: range.length == 2 ? range[1] : 1,
      defaultValue: j['default'],
      maxCount: (j['max'] as num?)?.toInt() ?? 0,
    );
  }
}

class AttributeGroup {
  final String id;
  final Map<String, String> label;
  const AttributeGroup({required this.id, required this.label});

  String get displayName => label['cs'] ?? label['en'] ?? id;

  factory AttributeGroup.fromJson(Map<String, dynamic> j) => AttributeGroup(
        id: j['id'] as String,
        label: (j['label'] as Map<String, dynamic>? ?? const {})
            .map((k, v) => MapEntry(k, v as String)),
      );
}

/// Skupina i s atributy, které v ní daný preset umí.
typedef GroupedAttributes = ({AttributeGroup group, List<AttributeDef> attributes});

/// Celá tabulka atributů.
class AttributeCatalog {
  final Map<String, AttributeDef> attributes;
  final List<AttributeGroup> groups;

  const AttributeCatalog({required this.attributes, required this.groups});

  factory AttributeCatalog.fromJson(Map<String, dynamic> j) {
    final attrs = <String, AttributeDef>{};
    (j['attributes'] as Map<String, dynamic>? ?? const {}).forEach((id, v) {
      attrs[id] = AttributeDef.fromJson(id, v as Map<String, dynamic>);
    });
    return AttributeCatalog(
      attributes: attrs,
      groups: (j['groups'] as List<dynamic>? ?? const [])
          .map((e) => AttributeGroup.fromJson(e as Map<String, dynamic>))
          .toList(growable: false),
    );
  }

  /// Taby editoru pro daný preset: jen skupiny, ve kterých preset něco umí.
  ///
  /// Atributy mimo `supports_attrs` se skryjí, ne zašednou — viditelný
  /// ovladač, který nic nedělá, je horší než žádný.
  List<GroupedAttributes> forPreset(Preset preset) {
    final supported = preset.supportsAttrs.toSet();
    final out = <GroupedAttributes>[];
    for (final g in groups) {
      final list = attributes.values
          .where((a) => a.group == g.id && supported.contains(a.id))
          .toList()
        ..sort((a, b) {
          final byOrder = a.order.compareTo(b.order);
          return byOrder != 0 ? byOrder : a.id.compareTo(b.id);
        });
      if (list.isNotEmpty) out.add((group: g, attributes: list));
    }
    return out;
  }
}

/// Zvolený vzhled: jen hodnoty, které se liší od výchozích.
///
/// Výchozí hodnoty se neposílají schválně — prázdný recept znamená
/// „nech to podle fotky a presetu“ a tak se i lépe čte historie receptů.
class Look {
  final Map<String, Object> _values;

  /// Atributy, na které uživatel sáhl. Rysy ze selfie je nepřepíšou.
  final Set<String> _touched;

  /// Atributy předvyplněné z rysů selfie, na které uživatel ještě nesáhl.
  final Set<String> _prefilled;

  Look([Map<String, Object>? values])
      : _values = {...?values},
        _touched = {},
        _prefilled = {};

  Look._(this._values, this._touched, this._prefilled);

  bool get isEmpty => _values.isEmpty;
  int get count => _values.length;

  /// Tělo pole `attrs` pro `POST /v1/renders`.
  Map<String, dynamic> toJson() => Map<String, dynamic>.of(_values);

  Look copy() => Look._({..._values}, {..._touched}, {..._prefilled});

  /// Zahodí předvyplněné volby, které uživatel nepotvrdil (jiné fotky).
  void dropPrefilled() {
    for (final id in _prefilled) {
      if (!_touched.contains(id)) _values.remove(id);
    }
    _prefilled.clear();
  }

  /// Předvyplní volby z rysů přečtených ze selfie (`traits` z
  /// `GET /v1/faces/{id}`). Jen u atributů, na které uživatel nesáhl.
  ///
  /// Stylizovaný preset dostane všechny rysy, které umí — podobu
  /// z fotky neudrží a „podle fotky“ nevidí. Realistický jen povinné
  /// (pohlaví), zbytek bere z fotky sám. Při změně stylu se staré
  /// nepotvrzené předvyplnění zahodí a dosadí znovu pro nový preset.
  void applyTraits(
      Map<String, String> traits, AttributeCatalog catalog, Preset preset) {
    dropPrefilled();

    final stylized = preset.category != 'realistic';
    final supported = preset.supportsAttrs.toSet();
    traits.forEach((id, value) {
      if (_touched.contains(id) || _values.containsKey(id)) return;
      if (!supported.contains(id)) return;
      if (!stylized && !preset.requiredAttrs.contains(id)) return;
      final def = catalog.attributes[id];
      if (def == null ||
          def.type != AttrType.discrete ||
          !def.options.contains(value) ||
          value == def.defaultValue) {
        return;
      }
      _values[id] = value;
      _prefilled.add(id);
    });
  }

  /// Povinné atributy presetu, které recept ještě nezvolil.
  List<String> missingRequired(Preset p) =>
      p.requiredAttrs.where((id) => !_values.containsKey(id)).toList();

  String? discrete(String id) => _values[id] as String?;
  double? number(String id) => (_values[id] as num?)?.toDouble();
  List<String> multi(String id) =>
      (_values[id] as List<Object?>? ?? const []).cast<String>();

  /// Nastaví diskrétní volbu. [fallback] je hodnota, která platí bez
  /// zásahu uživatele (výchozí volba, u pózy výchozí póza presetu) —
  /// její výběr atribut z receptu zase odebere.
  ///
  /// U předvyplněného atributu se i výchozí volba pošle výslovně — jinak
  /// by ji server u stylizovaného presetu doplnil z fotky zpátky.
  void setDiscrete(String id, String value, String fallback) {
    _touched.add(id);
    if (value == fallback && _prefilled.contains(id)) {
      _values[id] = value;
    } else if (value == fallback) {
      _values.remove(id);
    } else {
      _values[id] = value;
    }
  }

  void setNumber(AttributeDef def, double value) {
    // Zaokrouhlení na setiny: posuvník vrací šum v posledních řádech
    // a ten by dělal z téhož vzhledu jiný recept.
    _touched.add(def.id);
    final rounded = (value * 100).round() / 100;
    if ((rounded - def.defaultNumber).abs() < 0.005) {
      _values.remove(def.id);
    } else {
      _values[def.id] = rounded;
    }
  }

  /// Přepne jednu volbu atributu typu multi. Vrací false, když by tím
  /// přetekl strop voleb — pak se nic nezmění.
  bool toggleMulti(AttributeDef def, String option) {
    _touched.add(def.id);
    final current = [...multi(def.id)];
    if (current.contains(option)) {
      current.remove(option);
    } else {
      if (def.maxCount > 0 && current.length >= def.maxCount) return false;
      current.add(option);
    }
    if (current.isEmpty) {
      _values.remove(def.id);
    } else {
      _values[def.id] = current;
    }
    return true;
  }

  /// Vyhodí atributy, které preset neumí. Server by recept s nimi odmítl.
  void retainSupported(Preset preset) {
    final supported = preset.supportsAttrs.toSet();
    _values.removeWhere((id, _) => !supported.contains(id));
    _prefilled.removeWhere((id) => !supported.contains(id));
  }

  void clear() {
    _values.clear();
    _touched.clear();
    _prefilled.clear();
  }

  /// Počet změn slovy: „1 změna“, „3 změny“, „5 změn“.
  String get countLabel => switch (count) {
        1 => '1 změna',
        2 || 3 || 4 => '$count změny',
        _ => '$count změn',
      };
}
