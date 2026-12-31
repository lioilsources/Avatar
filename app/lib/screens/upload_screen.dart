import 'dart:async';
import 'dart:typed_data';

import 'package:flutter/material.dart';
import 'package:image_picker/image_picker.dart';

import '../models/attribute.dart';
import '../models/preset.dart';
import '../models/render_job.dart';
import '../services/api_client.dart';
import '../services/quality_gate.dart';
import 'consent_screen.dart';
import 'identities_screen.dart';
import 'look_screen.dart';
import 'result_screen.dart';

/// Jedna vybraná fotka i s výsledkem quality gate.
class _Photo {
  final String name;
  final Uint8List bytes;
  final QualityResult? quality;
  const _Photo(this.name, this.bytes, this.quality);

  bool get ok => quality?.accepted ?? false;
}

class UploadScreen extends StatefulWidget {
  final ApiClient api;
  const UploadScreen({super.key, required this.api});

  @override
  State<UploadScreen> createState() => _UploadScreenState();
}

class _UploadScreenState extends State<UploadScreen> {
  static const int _maxPhotos = 5;

  final _picker = ImagePicker();
  final List<_Photo> _photos = [];

  List<Preset> _presets = const [];
  Preset? _selected;
  bool _busy = false;
  String? _error;

  AttributeCatalog? _catalog;
  Look _look = Look();

  /// Identita nahraná z aktuálního výběru fotek. Dokud se výběr nezmění,
  /// další render ji použije znovu — server má limit identit na zařízení.
  String? _faceId;

  /// Rysy přečtené ze selfie pro identitu [_faceId]. Null = ještě nejsou.
  Map<String, String>? _traits;

  @override
  void initState() {
    super.initState();
    _loadPresets();
    _loadAttributes();
  }

  /// Tabulka atributů je volitelná: když se nenačte, appka funguje dál,
  /// jen bez editoru vzhledu.
  Future<void> _loadAttributes() async {
    try {
      final catalog = await widget.api.getAttributes();
      if (!mounted) return;
      setState(() {
        _catalog = catalog;
        _prefillTraits();
      });
    } catch (e) {
      debugPrint('atributy se nenačetly, editor vzhledu nebude: $e');
    }
  }

  void _selectPreset(Preset p) {
    setState(() {
      _selected = p;
      // Jiný styl umí jinou sadu atributů; co neumí, server by odmítl.
      _look.retainSupported(p);
      _prefillTraits();
    });
  }

  /// Výběr fotek se změnil: identita i její rysy přestávají platit.
  void _forgetFace() {
    _faceId = null;
    _traits = null;
    _look.dropPrefilled();
  }

  /// Dosadí rysy ze selfie do vzhledu (jen kam uživatel nesáhl).
  void _prefillTraits() {
    final traits = _traits, catalog = _catalog, preset = _selected;
    if (traits == null || catalog == null || preset == null) return;
    _look.applyTraits(traits, catalog, preset);
  }

  /// Po uploadu chvíli čeká na rysy ze selfie, které server čte na GPU.
  /// Běží na pozadí; když nedorazí, appka jede bez nich.
  Future<void> _pollTraits(String faceId) async {
    for (var i = 0; i < 30; i++) {
      await Future<void>.delayed(const Duration(seconds: 3));
      if (!mounted || _faceId != faceId) return;
      try {
        final traits = await widget.api.faceTraits(faceId);
        if (traits == null) continue;
        if (!mounted || _faceId != faceId) return;
        setState(() {
          _traits = traits;
          _prefillTraits();
        });
        return;
      } on ApiException catch (e) {
        debugPrint('rysy ze selfie se nenačetly: $e');
        return;
      } catch (e) {
        // Síťový blik nebo uspání appky: další kolo to zkusí znovu.
        debugPrint('rysy ze selfie zatím nejdou načíst: $e');
      }
    }
  }

  Future<void> _editLook() async {
    final catalog = _catalog;
    final preset = _selected;
    if (catalog == null || preset == null) return;

    final result = await Navigator.of(context).push<Look>(
      MaterialPageRoute(
        builder: (_) =>
            LookScreen(catalog: catalog, preset: preset, initial: _look),
      ),
    );
    if (result == null || !mounted) return;
    setState(() => _look = result);
  }

  Future<void> _openResult(RenderJob job, Preset preset, String? faceId) =>
      Navigator.of(context).push(
        MaterialPageRoute(
          builder: (_) => ResultScreen(
              api: widget.api, job: job, preset: preset, faceId: faceId),
        ),
      );

  /// Systém appku během renderu zabil: po startu se na render napojíme
  /// znovu (jako `_load()` v Ol1nLLM). Neznámý nebo smazaný job se zahodí.
  Future<void> _resumePendingRender() async {
    final pending = await widget.api.readPendingRender();
    if (pending == null) return;
    final preset = _presets.where((p) => p.id == pending.presetId).firstOrNull;
    if (preset == null) {
      await widget.api.clearPendingRender();
      return;
    }
    RenderJob job;
    try {
      job = await widget.api.getRender(pending.jobId);
    } on ApiException {
      await widget.api.clearPendingRender();
      return;
    } catch (e) {
      // Síť zatím není; záznam necháme na příští start.
      debugPrint('rozběhnutý render se nepodařilo dohledat: $e');
      return;
    }
    if (!mounted) return;
    await _openResult(job, preset, pending.faceId);
  }

  Future<void> _loadPresets() async {
    try {
      final list = await widget.api.listPresets();
      if (!mounted) return;
      setState(() {
        _presets = list;
        // Preview preset je pro slider drag, ne pro první dojem —
        // ve výchozím výběru chceme finální kvalitu.
        _selected = list.where((p) => p.profile == 'final').firstOrNull ??
            list.firstOrNull;
      });
      unawaited(_resumePendingRender());
    } catch (e) {
      if (!mounted) return;
      setState(() => _error = 'Nepodařilo se načíst presety: $e');
    }
  }

  Future<void> _pick() async {
    final remaining = _maxPhotos - _photos.length;
    if (remaining <= 0) return;

    final picked = await _picker.pickMultiImage(limit: remaining);
    if (picked.isEmpty) return;

    setState(() => _busy = true);

    for (final x in picked.take(remaining)) {
      final bytes = await x.readAsBytes();
      // Quality gate běží před uploadem — nekvalitní fotka telefon
      // vůbec neopustí (§3.1).
      final q = QualityGate.check(bytes);
      if (!mounted) return;
      setState(() {
        _photos.add(_Photo(x.name, bytes, q));
        _forgetFace();
      });
    }

    if (!mounted) return;
    setState(() => _busy = false);
  }

  /// Ukáže obrazovku souhlasu, pokud ho uživatel ještě nedal.
  /// Vrací false, když uživatel nesouhlasil.
  Future<bool> _ensureConsent({bool force = false}) async {
    if (!force && await widget.api.hasConsent()) return true;
    if (!mounted) return false;
    final ok = await Navigator.of(context).push<bool>(
      MaterialPageRoute(builder: (_) => const ConsentScreen()),
    );
    if (ok != true) return false;
    await widget.api.recordConsent();
    return true;
  }

  Future<String?> _uploadFace() async {
    if (!await _ensureConsent()) return null;
    final usable = _photos.where((p) => p.ok).toList();
    final photos = usable.map((p) => (name: p.name, bytes: p.bytes)).toList();
    try {
      return await widget.api.createFace(photos);
    } on ApiException catch (e) {
      if (e.code == 'face_limit') {
        // Plno identit: nabídni výběr staré ke smazání a zkus to znovu.
        if (!await _offerIdentityCleanup(e.message)) return null;
        return widget.api.createFace(photos);
      }
      // Server o souhlasu neví (např. nové zařízení po obnově serveru).
      if (e.statusCode != 403) rethrow;
      if (!await _ensureConsent(force: true)) return null;
      return widget.api.createFace(photos);
    }
  }

  /// Dialog při plném limitu identit. True = uživatel nějakou smazal.
  Future<bool> _offerIdentityCleanup(String message) async {
    final go = await showDialog<bool>(
      context: context,
      builder: (ctx) => AlertDialog(
        title: const Text('Plno identit'),
        content: Text(message),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(ctx).pop(false),
            child: const Text('Zrušit'),
          ),
          FilledButton(
            key: const Key('open-identities'),
            onPressed: () => Navigator.of(ctx).pop(true),
            child: const Text('Vybrat ke smazání'),
          ),
        ],
      ),
    );
    if (go != true || !mounted) return false;
    return _openIdentities();
  }

  /// Otevře „Moje identity“. True = něco se smazalo.
  Future<bool> _openIdentities() async {
    final deleted = await Navigator.of(context).push<bool>(
      MaterialPageRoute(builder: (_) => IdentitiesScreen(api: widget.api)),
    );
    if (deleted != true) return false;
    // Smazaná mohla být i identita z aktuálních fotek.
    final current = _faceId;
    if (current != null && !(await widget.api.store.readFaces()).contains(current)) {
      if (mounted) setState(_forgetFace);
    }
    return true;
  }

  Future<void> _generate() async {
    final preset = _selected;
    if (preset == null || _photos.isEmpty) return;

    setState(() {
      _busy = true;
      _error = null;
    });

    try {
      var faceId = _faceId;
      if (faceId == null) {
        faceId = await _uploadFace();
        if (faceId == null) return;
        _faceId = faceId;
        _traits = null;
        unawaited(_pollTraits(faceId));

        // Trénink LoRA se pouští hned, ale na pozadí a bez čekání (§9.1 krok 3).
        // Když selže, uživatel to nepozná — appka jede dál na instant tracku.
        unawaited(widget.api.startTraining(faceId).catchError((Object e) {
          debugPrint('trénink se nepodařilo spustit, jedeme na instant tracku: $e');
          return const TrainStatus(
            faceId: '', faceVersion: 1, state: TrainState.failed);
        }));
      }

      final job = await widget.api.createRender(
        faceId: faceId,
        presetId: preset.id,
        attrs: _look.toJson(),
      );

      await widget.api.savePendingRender(
          jobId: job.id, presetId: preset.id, faceId: faceId);
      if (!mounted) return;
      await _openResult(job, preset, faceId);
    } catch (e) {
      if (!mounted) return;
      setState(() => _error = e.toString());
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  /// „Smazat moje data“: smaže na serveru všechny identity zařízení
  /// včetně výsledků a modelu podoby (LoRA).
  Future<void> _deleteMyData() async {
    final confirmed = await showDialog<bool>(
      context: context,
      builder: (ctx) => AlertDialog(
        title: const Text('Smazat moje data?'),
        content: const Text('Smaže na serveru nahrané fotky, vytvořené obrázky '
            'i model tvé podoby. Nejde to vrátit.'),
        actions: [
          TextButton(
            onPressed: () => Navigator.of(ctx).pop(false),
            child: const Text('Zrušit'),
          ),
          FilledButton(
            onPressed: () => Navigator.of(ctx).pop(true),
            child: const Text('Smazat'),
          ),
        ],
      ),
    );
    if (confirmed != true || !mounted) return;

    setState(() => _busy = true);
    try {
      final n = await widget.api.deleteAllFaces();
      if (!mounted) return;
      setState(() {
        _forgetFace();
        _photos.clear();
      });
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(
        content: Text(n == 0 ? 'Na serveru nic nemáš.' : 'Data smazána.'),
      ));
    } catch (e) {
      if (!mounted) return;
      setState(() => _error = 'Mazání selhalo: $e');
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final usable = _photos.where((p) => p.ok).length;
    final missing = _selected == null
        ? const <String>[]
        : _look.missingRequired(_selected!);
    final canGenerate =
        usable > 0 && _selected != null && missing.isEmpty && !_busy;

    return Scaffold(
      appBar: AppBar(
        title: const Text('Avatar Studio'),
        actions: [
          PopupMenuButton<String>(
            key: const Key('menu'),
            enabled: !_busy,
            onSelected: (v) {
              if (v == 'identities') _openIdentities();
              if (v == 'delete') _deleteMyData();
            },
            itemBuilder: (_) => const [
              PopupMenuItem(value: 'identities', child: Text('Moje identity')),
              PopupMenuItem(value: 'delete', child: Text('Smazat moje data')),
            ],
          ),
        ],
      ),
      body: ListView(
        padding: const EdgeInsets.all(16),
        children: [
          Text('Vyber 3–5 fotek', style: Theme.of(context).textTheme.titleMedium),
          const SizedBox(height: 4),
          Text(
            'Víc fotek z různých úhlů a světel dá výrazně lepší podobu.',
            style: Theme.of(context).textTheme.bodySmall,
          ),
          const SizedBox(height: 12),

          _PhotoGrid(
            photos: _photos,
            onAdd: _photos.length < _maxPhotos && !_busy ? _pick : null,
            onRemove: (i) => setState(() {
              _photos.removeAt(i);
              _forgetFace();
            }),
          ),

          for (final (i, p) in _photos.indexed)
            if (p.quality?.hasIssues ?? false)
              _QualityNotice(index: i + 1, quality: p.quality!),

          const SizedBox(height: 20),
          Text('Styl', style: Theme.of(context).textTheme.titleMedium),
          const SizedBox(height: 8),

          if (_presets.isEmpty)
            const Text('Načítám presety…')
          else
            Wrap(
              spacing: 8,
              runSpacing: 8,
              children: [
                for (final p in _presets)
                  ChoiceChip(
                    label: Text(p.displayName),
                    selected: _selected?.id == p.id,
                    onSelected: (_) => _selectPreset(p),
                  ),
              ],
            ),

          // Povinné volby (u celé postavy pohlaví) přímo tady: bez nich
          // model volí tělo sám a tvář z fotky skončí na cizí postavě.
          if (_catalog != null && _selected != null)
            for (final id in _selected!.requiredAttrs)
              if (_catalog!.attributes[id] case final def?) ...[
                const SizedBox(height: 12),
                Text(def.displayName,
                    style: Theme.of(context).textTheme.titleSmall),
                const SizedBox(height: 4),
                Wrap(
                  spacing: 8,
                  children: [
                    for (final o in def.options)
                      if (o != def.defaultValue)
                        ChoiceChip(
                          label: Text(def.optionName(o)),
                          selected: _look.discrete(id) == o,
                          onSelected: _busy
                              ? null
                              : (_) => setState(() => _look.setDiscrete(
                                  id, o, def.defaultValue as String? ?? '')),
                        ),
                  ],
                ),
              ],

          if (_catalog != null &&
              _selected != null &&
              _selected!.supportsAttrs.isNotEmpty) ...[
            const SizedBox(height: 12),
            OutlinedButton.icon(
              onPressed: _busy ? null : _editLook,
              icon: const Icon(Icons.tune),
              label: Text(
                _look.isEmpty
                    ? (_selected!.isFullBody
                        ? 'Postava, oblečení a vzhled'
                        : 'Upravit vzhled')
                    : 'Vzhled: ${_look.countLabel}',
              ),
            ),
          ],

          if (_error != null) ...[
            const SizedBox(height: 16),
            _ErrorBox(message: _error!),
          ],

          const SizedBox(height: 24),
          FilledButton.icon(
            onPressed: canGenerate ? _generate : null,
            icon: _busy
                ? const SizedBox(
                    width: 16, height: 16,
                    child: CircularProgressIndicator(strokeWidth: 2))
                : const Icon(Icons.auto_awesome),
            label: Text(_busy ? 'Pracuju…' : 'Vytvořit avatar'),
            style: FilledButton.styleFrom(
              padding: const EdgeInsets.symmetric(vertical: 16),
            ),
          ),

          if (_photos.isNotEmpty && usable == 0) ...[
            const SizedBox(height: 8),
            Text(
              'Ani jedna fotka neprošla kontrolou kvality.',
              style: TextStyle(color: Theme.of(context).colorScheme.error),
            ),
          ],
        ],
      ),
    );
  }
}

class _PhotoGrid extends StatelessWidget {
  final List<_Photo> photos;
  final VoidCallback? onAdd;
  final void Function(int) onRemove;

  const _PhotoGrid({required this.photos, required this.onAdd, required this.onRemove});

  @override
  Widget build(BuildContext context) {
    return Wrap(
      spacing: 8,
      runSpacing: 8,
      children: [
        for (final (i, p) in photos.indexed)
          Stack(
            children: [
              ClipRRect(
                borderRadius: BorderRadius.circular(10),
                child: Image.memory(p.bytes, width: 96, height: 96, fit: BoxFit.cover),
              ),
              // Stav kontroly kvality přímo na miniatuře — uživatel hned
              // vidí, která fotka je problém, bez hledání v seznamu.
              Positioned(
                right: 4,
                top: 4,
                child: CircleAvatar(
                  radius: 11,
                  backgroundColor: p.ok ? Colors.green.shade600 : Colors.red.shade600,
                  child: Icon(
                    p.ok ? Icons.check : Icons.priority_high,
                    size: 14,
                    color: Colors.white,
                  ),
                ),
              ),
              Positioned(
                left: 0,
                bottom: 0,
                child: IconButton(
                  icon: const Icon(Icons.close, size: 16),
                  style: IconButton.styleFrom(
                    backgroundColor: Colors.black54,
                    foregroundColor: Colors.white,
                    minimumSize: const Size(28, 28),
                    padding: EdgeInsets.zero,
                  ),
                  onPressed: () => onRemove(i),
                ),
              ),
            ],
          ),
        if (onAdd != null)
          InkWell(
            onTap: onAdd,
            borderRadius: BorderRadius.circular(10),
            child: Container(
              width: 96,
              height: 96,
              decoration: BoxDecoration(
                borderRadius: BorderRadius.circular(10),
                border: Border.all(color: Theme.of(context).dividerColor),
              ),
              child: const Icon(Icons.add_a_photo_outlined),
            ),
          ),
      ],
    );
  }
}

class _QualityNotice extends StatelessWidget {
  final int index;
  final QualityResult quality;
  const _QualityNotice({required this.index, required this.quality});

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    final blocking = quality.errors.isNotEmpty;

    return Padding(
      padding: const EdgeInsets.only(top: 8),
      child: Container(
        padding: const EdgeInsets.all(10),
        decoration: BoxDecoration(
          color: (blocking ? scheme.errorContainer : scheme.secondaryContainer)
              .withValues(alpha: 0.5),
          borderRadius: BorderRadius.circular(8),
        ),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Text('Fotka $index', style: const TextStyle(fontWeight: FontWeight.w600)),
            for (final e in quality.errors) Text('• $e'),
            for (final wmsg in quality.warnings) Text('• $wmsg'),
          ],
        ),
      ),
    );
  }
}

class _ErrorBox extends StatelessWidget {
  final String message;
  const _ErrorBox({required this.message});

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Container(
      padding: const EdgeInsets.all(12),
      decoration: BoxDecoration(
        color: scheme.errorContainer,
        borderRadius: BorderRadius.circular(8),
      ),
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Icon(Icons.error_outline, color: scheme.onErrorContainer),
          const SizedBox(width: 8),
          Expanded(child: Text(message, style: TextStyle(color: scheme.onErrorContainer))),
        ],
      ),
    );
  }
}

extension _FirstOrNull<T> on Iterable<T> {
  T? get firstOrNull => isEmpty ? null : first;
}
