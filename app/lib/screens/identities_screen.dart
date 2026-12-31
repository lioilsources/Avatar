import 'dart:typed_data';

import 'package:flutter/material.dart';

import '../services/api_client.dart';

/// „Moje identity“: seznam identit na serveru s mazáním po jedné.
///
/// Server drží nejvýš `limit` identit na zařízení. Když je plno, nahrání
/// nových fotek selže — tady si uživatel vybere, kterou starou smaže.
/// Vrací true, když se něco smazalo.
class IdentitiesScreen extends StatefulWidget {
  final ApiClient api;
  const IdentitiesScreen({super.key, required this.api});

  @override
  State<IdentitiesScreen> createState() => _IdentitiesScreenState();
}

class _IdentitiesScreenState extends State<IdentitiesScreen> {
  List<FaceSummary>? _faces;
  int _limit = 0;
  String? _error;
  bool _busy = false;
  bool _deleted = false;
  final _thumbs = <String, Future<Uint8List>>{};

  @override
  void initState() {
    super.initState();
    _load();
  }

  Future<void> _load() async {
    setState(() => _error = null);
    try {
      final (:faces, :limit) = await widget.api.listFaces();
      if (!mounted) return;
      setState(() {
        _faces = faces;
        _limit = limit;
      });
    } catch (e) {
      if (!mounted) return;
      setState(() => _error = 'Seznam se nepodařilo načíst: $e');
    }
  }

  Future<void> _delete(FaceSummary f) async {
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (ctx) => AlertDialog(
        title: const Text('Smazat identitu?'),
        content: Text('Smaže fotky z ${_date(f.createdAt)}, obrázky z nich '
            'vytvořené i model podoby. Nejde to vrátit.'),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(ctx).pop(false),
            child: const Text('Zrušit'),
          ),
          FilledButton(
            key: const Key('confirm-delete'),
            onPressed: () => Navigator.of(ctx).pop(true),
            child: const Text('Smazat'),
          ),
        ],
      ),
    );
    if (confirmed != true || !mounted) return;

    setState(() => _busy = true);
    try {
      await widget.api.deleteFace(f.id);
      _deleted = true;
      _thumbs.remove(f.id);
      await _load();
    } catch (e) {
      if (!mounted) return;
      setState(() => _error = 'Mazání selhalo: $e');
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  static String _date(DateTime d) => '${d.day}. ${d.month}. ${d.year}';

  static String _trainLabel(String s) => switch (s) {
        'done' => 'model podoby hotový',
        'queued' || 'running' => 'model podoby se učí',
        'failed' => 'model podoby se nepovedl',
        _ => 'bez modelu podoby',
      };

  static String _photosLabel(int n) => switch (n) {
        1 => '1 fotka',
        2 || 3 || 4 => '$n fotky',
        _ => '$n fotek',
      };

  Widget _thumb(FaceSummary f) {
    final future = _thumbs.putIfAbsent(f.id, () => widget.api.faceThumb(f.id));
    return ClipRRect(
      borderRadius: BorderRadius.circular(8),
      child: SizedBox.square(
        dimension: 56,
        child: FutureBuilder<Uint8List>(
          future: future,
          builder: (_, snap) => snap.hasData
              ? Image.memory(snap.data!,
                  fit: BoxFit.cover,
                  cacheWidth: 168,
                  errorBuilder: (_, _, _) => const Icon(Icons.person))
              : const Icon(Icons.person),
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final faces = _faces;
    return PopScope(
      canPop: false,
      onPopInvokedWithResult: (didPop, _) {
        if (!didPop) Navigator.of(context).pop(_deleted);
      },
      child: Scaffold(
        appBar: AppBar(title: const Text('Moje identity')),
        body: ListView(
          padding: const EdgeInsets.all(16),
          children: [
            if (faces != null)
              Text(
                'Identita je sada fotek, ze které appka kreslí tvou podobu. '
                'Na zařízení se jich vejde $_limit, teď máš ${faces.length}.',
                style: Theme.of(context).textTheme.bodySmall,
              ),
            if (_error != null) ...[
              const SizedBox(height: 12),
              Text(_error!,
                  style: TextStyle(color: Theme.of(context).colorScheme.error)),
            ],
            const SizedBox(height: 12),
            if (faces == null && _error == null)
              const Center(child: CircularProgressIndicator())
            else if (faces != null && faces.isEmpty)
              const Text('Na serveru nemáš žádnou identitu.')
            else if (faces != null)
              for (final f in faces)
                ListTile(
                  key: Key('face-${f.id}'),
                  contentPadding: EdgeInsets.zero,
                  leading: _thumb(f),
                  title: Text('Identita z ${_date(f.createdAt)}'),
                  subtitle: Text(
                      '${_photosLabel(f.photos)} · ${_trainLabel(f.trainState)}'),
                  trailing: IconButton(
                    key: Key('delete-${f.id}'),
                    tooltip: 'Smazat',
                    icon: const Icon(Icons.delete_outline),
                    onPressed: _busy ? null : () => _delete(f),
                  ),
                ),
          ],
        ),
      ),
    );
  }
}
