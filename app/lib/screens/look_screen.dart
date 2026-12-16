import 'package:flutter/material.dart';

import '../models/attribute.dart';
import '../models/preset.dart';

/// Editor vzhledu: postava, vlasy, oblečení, šperky, póza.
///
/// Vrací přes `Navigator.pop` nový [Look]; zavření šipkou zpět změny zahodí.
/// Taby a ovladače se řídí tím, co umí zvolený preset.
class LookScreen extends StatefulWidget {
  final AttributeCatalog catalog;
  final Preset preset;
  final Look initial;

  const LookScreen({
    super.key,
    required this.catalog,
    required this.preset,
    required this.initial,
  });

  @override
  State<LookScreen> createState() => _LookScreenState();
}

class _LookScreenState extends State<LookScreen> {
  late final Look _look = widget.initial.copy();
  late final List<GroupedAttributes> _tabs =
      widget.catalog.forPreset(widget.preset);

  /// Hodnota, která platí, když uživatel na atribut nesáhne.
  String _fallback(AttributeDef def) {
    // U pózy rozhoduje preset, ne tabulka.
    if (def.id == 'pose' && widget.preset.pose != null) {
      return widget.preset.pose!;
    }
    return def.defaultValue as String? ?? def.options.first;
  }

  @override
  Widget build(BuildContext context) {
    if (_tabs.isEmpty) {
      return Scaffold(
        appBar: AppBar(title: const Text('Vzhled')),
        body: const Center(
          child: Padding(
            padding: EdgeInsets.all(24),
            child: Text('Tenhle styl nemá co nastavovat.'),
          ),
        ),
      );
    }

    return DefaultTabController(
      length: _tabs.length,
      child: Scaffold(
        appBar: AppBar(
          title: const Text('Vzhled'),
          actions: [
            TextButton(
              onPressed:
                  _look.isEmpty ? null : () => setState(_look.clear),
              child: const Text('Vynulovat'),
            ),
          ],
          bottom: TabBar(
            isScrollable: true,
            tabAlignment: TabAlignment.start,
            tabs: [for (final t in _tabs) Tab(text: t.group.displayName)],
          ),
        ),
        body: TabBarView(
          children: [
            for (final t in _tabs)
              ListView(
                padding: const EdgeInsets.fromLTRB(16, 16, 16, 24),
                children: [
                  for (final def in t.attributes) _section(context, def),
                ],
              ),
          ],
        ),
        bottomNavigationBar: SafeArea(
          minimum: const EdgeInsets.fromLTRB(16, 8, 16, 12),
          child: FilledButton(
            onPressed: () => Navigator.of(context).pop(_look),
            style: FilledButton.styleFrom(
              padding: const EdgeInsets.symmetric(vertical: 16),
            ),
            child: Text(
              _look.isEmpty ? 'Hotovo' : 'Hotovo (${_look.countLabel})',
            ),
          ),
        ),
      ),
    );
  }

  Widget _section(BuildContext context, AttributeDef def) {
    return Padding(
      padding: const EdgeInsets.only(bottom: 20),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(def.displayName, style: Theme.of(context).textTheme.titleSmall),
          const SizedBox(height: 8),
          switch (def.type) {
            AttrType.discrete => _discrete(def),
            AttrType.multi => _multi(def),
            AttrType.continuous => _continuous(def),
          },
        ],
      ),
    );
  }

  Widget _discrete(AttributeDef def) {
    final fallback = _fallback(def);
    final current = _look.discrete(def.id) ?? fallback;
    return Wrap(
      spacing: 8,
      runSpacing: 8,
      children: [
        for (final o in def.options)
          ChoiceChip(
            key: ValueKey('${def.id}:$o'),
            label: Text(def.optionName(o)),
            selected: current == o,
            onSelected: (_) =>
                setState(() => _look.setDiscrete(def.id, o, fallback)),
          ),
      ],
    );
  }

  Widget _multi(AttributeDef def) {
    final current = _look.multi(def.id);
    final full = def.maxCount > 0 && current.length >= def.maxCount;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Wrap(
          spacing: 8,
          runSpacing: 8,
          children: [
            for (final o in def.options)
              FilterChip(
                key: ValueKey('${def.id}:$o'),
                label: Text(def.optionName(o)),
                selected: current.contains(o),
                // Na stropu jde už jen odebírat.
                onSelected: full && !current.contains(o)
                    ? null
                    : (_) => setState(() => _look.toggleMulti(def, o)),
              ),
          ],
        ),
        if (def.maxCount > 0)
          Padding(
            padding: const EdgeInsets.only(top: 4),
            child: Text(
              'Nejvýš ${def.maxCount}',
              style: Theme.of(context).textTheme.bodySmall,
            ),
          ),
      ],
    );
  }

  Widget _continuous(AttributeDef def) {
    final value = _look.number(def.id) ?? def.defaultNumber;
    return Slider(
      key: ValueKey(def.id),
      min: def.min,
      max: def.max,
      divisions: 20,
      value: value.clamp(def.min, def.max),
      label: value.toStringAsFixed(1),
      onChanged: (v) => setState(() => _look.setNumber(def, v)),
    );
  }
}
