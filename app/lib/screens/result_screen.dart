import 'dart:async';
import 'dart:typed_data';

import 'package:flutter/material.dart';

import '../models/preset.dart';
import '../models/render_job.dart';
import '../services/api_client.dart';
import '../services/render_follower.dart';

/// Obrazovka s průběhem renderu a výsledkem.
class ResultScreen extends StatefulWidget {
  final ApiClient api;
  final RenderJob job;
  final Preset preset;
  final String? faceId;

  const ResultScreen({
    super.key,
    required this.api,
    required this.job,
    required this.preset,
    this.faceId,
  });

  @override
  State<ResultScreen> createState() => _ResultScreenState();
}

class _ResultScreenState extends State<ResultScreen>
    with WidgetsBindingObserver {
  late RenderJob _job;
  RenderFollower? _follower;
  bool _interrupted = false;
  Uint8List? _image;
  bool _loadingImage = false;
  String? _error;

  TrainStatus? _train;
  Timer? _trainTimer;
  bool _rerendering = false;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addObserver(this);
    _job = widget.job;
    _follow();
    if (widget.faceId != null) _watchTraining();
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    _follower?.dispose();
    // Uživatel odešel sám — po restartu appky ho sem nevracíme. (Zabití
    // appky systémem dispose nevolá, takže tam záznam zůstane.)
    unawaited(widget.api.clearPendingRender());
    _trainTimer?.cancel();
    super.dispose();
  }

  /// Uspání appky zabije spojení; po návratu se napojíme znovu
  /// (vzor z Ol1nLLM, `_resumeInFlightJob`).
  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    switch (state) {
      case AppLifecycleState.paused:
        _follower?.pause();
      case AppLifecycleState.resumed:
        _follower?.resume();
        // Stažení obrázku mohlo umřít uprostřed spánku.
        if (_job.status == JobStatus.done && _image == null) _loadImage();
      default:
    }
  }

  /// Sleduje trénink na pozadí. Interval je dlouhý schválně — je to
  /// nenápadná informace, ne něco, na co uživatel čeká (§9.1).
  void _watchTraining() {
    _trainTimer = Timer.periodic(const Duration(seconds: 5), (t) async {
      try {
        final st = await widget.api.trainingStatus(widget.faceId!);
        if (!mounted) return;
        setState(() => _train = st);
        if (!st.inProgress) t.cancel();
      } catch (_) {
        // Nedostupný stav tréninku nic nerozbíjí — výsledek už je vidět.
      }
    });
  }

  /// Zrenderuje tentýž recept znovu, teď už s natrénovanou LoRA.
  Future<void> _rerender() async {
    final recipeId = _job.recipeId;
    if (recipeId == null || _rerendering) return;

    setState(() {
      _rerendering = true;
      _image = null;
      _error = null;
    });

    try {
      final job = await widget.api.rerender(recipeId);
      if (!mounted) return;
      await widget.api.savePendingRender(
          jobId: job.id, presetId: widget.preset.id, faceId: widget.faceId);
      if (!mounted) return;
      setState(() => _job = job);
      _follow();
    } catch (e) {
      if (!mounted) return;
      setState(() => _error = e.toString());
    } finally {
      if (mounted) setState(() => _rerendering = false);
    }
  }

  void _follow() {
    _follower?.dispose();
    _interrupted = false;
    _follower = RenderFollower.forApi(
      widget.api,
      _job.id,
      onUpdate: _apply,
      onInterrupted: (v) {
        if (mounted) setState(() => _interrupted = v);
      },
    )..start();
  }

  void _apply(RenderJob j) {
    if (!mounted) return;
    setState(() => _job = j);

    if (j.status == JobStatus.done && _image == null) {
      _loadImage();
    } else if (j.status == JobStatus.error) {
      unawaited(widget.api.clearPendingRender());
      setState(() => _error = j.error ?? 'render selhal');
    }
  }

  /// Stáhne výsledek. Síťová chyba (uspání, blik) není selhání renderu:
  /// zkusí to znovu a pak znovu po návratu appky do popředí.
  Future<void> _loadImage() async {
    if (_loadingImage) return;
    _loadingImage = true;
    try {
      for (var attempt = 0;; attempt++) {
        try {
          final bytes = await widget.api.fetchResult(_job.id);
          if (!mounted) return;
          unawaited(widget.api.clearPendingRender());
          setState(() {
            _image = bytes;
            _interrupted = false;
          });
          return;
        } on ApiException catch (e) {
          // Server odpověděl, že výsledek nemá — opakování to nespraví.
          if (!mounted) return;
          unawaited(widget.api.clearPendingRender());
          setState(() => _error = e.toString());
          return;
        } catch (_) {
          if (!mounted) return;
          if (attempt >= 2) {
            setState(() => _interrupted = true);
            return;
          }
          await Future<void>.delayed(const Duration(seconds: 3));
          if (!mounted) return;
        }
      }
    } finally {
      _loadingImage = false;
    }
  }

  void _retry() {
    setState(() => _interrupted = false);
    if (_job.status == JobStatus.done) {
      _loadImage();
    } else {
      _follower?.resume();
    }
  }

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(title: Text(widget.preset.displayName)),
      body: Center(
        child: Padding(
          padding: const EdgeInsets.all(20),
          child: switch (_job.status) {
            JobStatus.done when _image != null => _Result(
                image: _image!,
                durationMs: _job.durationMs,
                degradedAttrs: _job.degradedAttrs,
                train: _train,
                onRerender: _rerender,
              ),
            JobStatus.error => _Failure(message: _error ?? 'render selhal'),
            _ when _error != null => _Failure(message: _error!),
            _ => RenderProgress(
                job: _job, interrupted: _interrupted, onRetry: _retry),
          },
        ),
      ),
    );
  }
}

/// Průběh renderu. Čekající job ukazuje „Čeká na GPU“: GPU stroj se
/// půjčuje přes broker a první render po pauze může chvíli trvat.
class RenderProgress extends StatelessWidget {
  final RenderJob job;

  /// Spojení se serverem se přerušilo a automatické pokusy došly.
  /// Render na serveru běží dál, jde jen o to znovu se napojit.
  final bool interrupted;
  final VoidCallback? onRetry;

  const RenderProgress(
      {super.key, required this.job, this.interrupted = false, this.onRetry});

  @override
  Widget build(BuildContext context) {
    // Dokud nepřijde první procento, ukážeme neurčitý indikátor —
    // pruh zaseknutý na nule vypadá jako zamrzlá appka.
    final value = job.percent > 0 ? job.percent / 100 : null;

    return Column(
      mainAxisSize: MainAxisSize.min,
      children: [
        SizedBox(
          width: 120,
          height: 120,
          child: CircularProgressIndicator(value: value, strokeWidth: 6),
        ),
        const SizedBox(height: 24),
        Text(
          switch (job.status) {
            JobStatus.queued => 'Čeká na GPU…',
            JobStatus.running => job.stage.isEmpty ? 'Renderuju…' : job.stage,
            _ => 'Pracuju…',
          },
          style: Theme.of(context).textTheme.titleMedium,
        ),
        if (job.status == JobStatus.queued) ...[
          const SizedBox(height: 4),
          Text(
            'Grafická karta se právě uvolňuje, může to chvíli trvat.',
            style: Theme.of(context).textTheme.bodySmall,
            textAlign: TextAlign.center,
          ),
        ],
        if (job.percent > 0) ...[
          const SizedBox(height: 4),
          Text('${job.percent.toStringAsFixed(0)} %'),
        ],
        if (interrupted) ...[
          const SizedBox(height: 16),
          Text(
            'Spojení se přerušilo. Render na serveru běží dál.',
            style: Theme.of(context).textTheme.bodySmall,
            textAlign: TextAlign.center,
          ),
          const SizedBox(height: 8),
          OutlinedButton.icon(
            onPressed: onRetry,
            icon: const Icon(Icons.refresh),
            label: const Text('Zkusit znovu'),
          ),
        ],
      ],
    );
  }
}

class _Result extends StatelessWidget {
  final Uint8List image;
  final int? durationMs;
  final List<String> degradedAttrs;
  final TrainStatus? train;
  final VoidCallback? onRerender;

  const _Result({
    required this.image,
    this.durationMs,
    this.degradedAttrs = const [],
    this.train,
    this.onRerender,
  });

  @override
  Widget build(BuildContext context) {
    return Column(
      mainAxisSize: MainAxisSize.min,
      children: [
        Expanded(
          child: InteractiveViewer(
            maxScale: 4,
            child: ClipRRect(
              borderRadius: BorderRadius.circular(16),
              child: Image.memory(image),
            ),
          ),
        ),
        const SizedBox(height: 12),
        if (durationMs != null)
          Text(
            'Hotovo za ${(durationMs! / 1000).toStringAsFixed(1)} s',
            style: Theme.of(context).textTheme.bodySmall,
          ),
        if (degradedAttrs.isNotEmpty) ...[
          const SizedBox(height: 8),
          Text(
            'Atributy ${degradedAttrs.join(", ")} zatím jedou jen přes prompt.',
            style: Theme.of(context).textTheme.bodySmall,
            textAlign: TextAlign.center,
          ),
        ],
        if (train != null) _TrainNotice(train: train!, onRerender: onRerender),
        const SizedBox(height: 12),
        OutlinedButton.icon(
          onPressed: () => Navigator.of(context).pop(),
          icon: const Icon(Icons.refresh),
          label: const Text('Zkusit jiný styl'),
        ),
      ],
    );
  }
}

/// Nenápadná informace o tréninku na pozadí a nabídka rerenderu,
/// jakmile je identita povýšená na face_v2.
class _TrainNotice extends StatelessWidget {
  final TrainStatus train;
  final VoidCallback? onRerender;

  const _TrainNotice({required this.train, this.onRerender});

  @override
  Widget build(BuildContext context) {
    final small = Theme.of(context).textTheme.bodySmall;

    if (train.inProgress) {
      return Padding(
        padding: const EdgeInsets.only(top: 8),
        child: Row(
          mainAxisAlignment: MainAxisAlignment.center,
          children: [
            SizedBox(
              width: 12,
              height: 12,
              child: CircularProgressIndicator(
                strokeWidth: 2,
                value: train.percent > 0 ? train.percent / 100 : null,
              ),
            ),
            const SizedBox(width: 8),
            Text('Dolaďuji tvůj avatar…', style: small),
          ],
        ),
      );
    }

    if (train.isUpgraded) {
      return Padding(
        padding: const EdgeInsets.only(top: 8),
        child: FilledButton.tonalIcon(
          onPressed: onRerender,
          icon: const Icon(Icons.auto_fix_high, size: 18),
          label: const Text('Tvůj avatar je připravený — přegenerovat'),
        ),
      );
    }

    // Selhaný trénink se uživateli neukazuje. Appka funguje dál,
    // jen o něco hůř — není co hlásit.
    return const SizedBox.shrink();
  }
}

class _Failure extends StatelessWidget {
  final String message;
  const _Failure({required this.message});

  @override
  Widget build(BuildContext context) {
    final scheme = Theme.of(context).colorScheme;
    return Column(
      mainAxisSize: MainAxisSize.min,
      children: [
        Icon(Icons.error_outline, size: 56, color: scheme.error),
        const SizedBox(height: 16),
        Text('Render selhal', style: Theme.of(context).textTheme.titleMedium),
        const SizedBox(height: 8),
        Text(message, textAlign: TextAlign.center),
        const SizedBox(height: 20),
        OutlinedButton(
          onPressed: () => Navigator.of(context).pop(),
          child: const Text('Zpět'),
        ),
      ],
    );
  }
}
