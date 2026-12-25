import 'dart:async';

import '../models/render_job.dart';
import 'api_client.dart';

/// Sleduje jeden render tak, aby přežil uspání appky a síťové bliky.
///
/// Vzor z Ol1nLLM (docs/image-studio.md, „Resume po iOS suspenzi“):
/// přechodný výpadek není selhání. Spadlý nebo zamrzlý stream se strhne
/// a po krátké pauze se znovu napojí (nejdřív jeden GET kvůli
/// aktuálnímu stavu, pak znovu SSE). Čítač pokusů se nuluje při
/// skutečném postupu; po vyčerpání je stav [interrupted] — měkký,
/// bez červené chyby, a [resume] (návrat appky do popředí nebo tlačítko)
/// to zkusí znovu s čerstvým rozpočtem.
class RenderFollower {
  final String jobId;
  final Stream<RenderJob> Function(String jobId) watch;
  final Future<RenderJob> Function(String jobId) fetch;
  final void Function(RenderJob job) onUpdate;

  /// Volá se při změně [interrupted].
  final void Function(bool interrupted)? onInterrupted;

  final Duration retryDelay;
  final int maxAttempts;

  RenderFollower({
    required this.jobId,
    required this.watch,
    required this.fetch,
    required this.onUpdate,
    this.onInterrupted,
    this.retryDelay = const Duration(seconds: 3),
    this.maxAttempts = 5,
  });

  /// Napojí se na API klienta.
  factory RenderFollower.forApi(
    ApiClient api,
    String jobId, {
    required void Function(RenderJob job) onUpdate,
    void Function(bool interrupted)? onInterrupted,
  }) => RenderFollower(
    jobId: jobId,
    watch: api.watchRender,
    fetch: api.getRender,
    onUpdate: onUpdate,
    onInterrupted: onInterrupted,
  );

  StreamSubscription<RenderJob>? _sub;
  Timer? _retry;
  int _attempts = 0;
  bool _paused = false;
  bool _closed = false;
  bool _interrupted = false;
  RenderJob? _last;

  bool get interrupted => _interrupted;

  void start() => _attach();

  /// Appka jde na pozadí: nic neběží, nic se nepočítá jako pokus.
  void pause() {
    if (_closed) return;
    _paused = true;
    _detach();
  }

  /// Appka je zpět (nebo uživatel ťukl na „Zkusit znovu“): čerstvý
  /// rozpočet pokusů a okamžité znovu-napojení. Mrtvé spojení z doby
  /// spánku nemusí samo spadnout, proto se strhává vždy.
  void resume() {
    if (_closed || (_last?.isTerminal ?? false)) return;
    _paused = false;
    _attempts = 0;
    _setInterrupted(false);
    _detach();
    _refreshThenAttach();
  }

  void dispose() {
    _closed = true;
    _detach();
  }

  void _detach() {
    _retry?.cancel();
    _retry = null;
    _sub?.cancel();
    _sub = null;
  }

  void _attach() {
    if (_closed || _paused) return;
    _sub = watch(jobId).listen(
      _apply,
      onError: (Object _) => _lost(),
      onDone: () {
        if (!(_last?.isTerminal ?? false)) _lost();
      },
      cancelOnError: true,
    );
  }

  Future<void> _refreshThenAttach() async {
    try {
      _apply(await fetch(jobId));
    } catch (_) {
      // Jeden neúspěšný dotaz nic neznamená, SSE nebo další pokus to dožene.
    }
    if (_closed || _paused || (_last?.isTerminal ?? false)) return;
    _attach();
  }

  void _apply(RenderJob j) {
    if (_closed) return;
    final prev = _last;
    _last = j;
    // Skutečný postup nuluje rozpočet (jako v Ol1nLLM).
    final progressed =
        prev == null ||
        prev.status != j.status ||
        prev.percent != j.percent ||
        prev.stage != j.stage;
    if (progressed && !j.isTerminal) {
      _attempts = 0;
      _setInterrupted(false);
    }
    onUpdate(j);
    if (j.isTerminal) _detach();
  }

  void _lost() {
    _sub = null;
    if (_closed || _paused || (_last?.isTerminal ?? false)) return;
    if (_attempts >= maxAttempts) {
      _setInterrupted(true);
      return;
    }
    _attempts++;
    _retry?.cancel();
    _retry = Timer(retryDelay, _refreshThenAttach);
  }

  void _setInterrupted(bool v) {
    if (_interrupted == v) return;
    _interrupted = v;
    onInterrupted?.call(v);
  }
}
