import 'dart:async';

import 'package:avatar_studio/models/render_job.dart';
import 'package:avatar_studio/services/render_follower.dart';
import 'package:flutter_test/flutter_test.dart';

RenderJob job(String status, [double percent = 0]) => RenderJob.fromJson({
  'job_id': 'j1',
  'status': status,
  'percent': percent,
  'stage': '',
});

/// Falešný server: každé napojení na SSE vrátí další připravený stream.
class FakeRender {
  final streams = <Stream<RenderJob> Function()>[];
  final fetches = <FutureOr<RenderJob> Function()>[];
  int watched = 0, fetched = 0;

  Stream<RenderJob> watch(String _) {
    final i = watched++;
    return i < streams.length ? streams[i]() : const Stream.empty();
  }

  Future<RenderJob> fetch(String _) async {
    final i = fetched++;
    if (i < fetches.length) return fetches[i]();
    throw Exception('offline');
  }
}

RenderFollower follower(
  FakeRender f,
  List<RenderJob> seen, {
  List<bool>? interrupted,
  int maxAttempts = 5,
}) => RenderFollower(
  jobId: 'j1',
  watch: f.watch,
  fetch: f.fetch,
  onUpdate: seen.add,
  onInterrupted: interrupted?.add,
  retryDelay: const Duration(milliseconds: 5),
  maxAttempts: maxAttempts,
);

Future<void> settle() => Future<void>.delayed(const Duration(milliseconds: 80));

void main() {
  test('stream skončí bez konce renderu: znovu se napojí a doběhne', () async {
    final f = FakeRender()
      ..streams.add(() => Stream.value(job('running', 40)))
      ..fetches.add(() => throw Exception('offline'))
      ..fetches.add(() => job('done', 100));
    final seen = <RenderJob>[];
    follower(f, seen).start();
    await settle();

    expect(seen.last.status, JobStatus.done);
  });

  test('chyba streamu (uspání) není selhání renderu', () async {
    final f = FakeRender()
      ..streams.add(() => Stream.error(Exception('socket closed')))
      ..fetches.add(() => job('running', 60))
      ..streams.add(() => Stream.value(job('done', 100)));
    final seen = <RenderJob>[];
    follower(f, seen).start();
    await settle();

    expect(seen.map((j) => j.status), isNot(contains(JobStatus.error)));
    expect(seen.last.status, JobStatus.done);
  });

  test('po vyčerpání pokusů měkké přerušení, resume začne znovu', () async {
    final f = FakeRender();
    final seen = <RenderJob>[];
    final interrupted = <bool>[];
    final fw = follower(f, seen, interrupted: interrupted, maxAttempts: 2)
      ..start();
    await settle();
    expect(fw.interrupted, isTrue);
    expect(f.watched, 3); // první napojení + 2 pokusy

    f.fetches.addAll(List.filled(10, () => job('done', 100)));
    fw.resume();
    await settle();
    expect(fw.interrupted, isFalse);
    expect(seen.last.status, JobStatus.done);
    expect(interrupted, [true, false]);
  });

  test('pauza na pozadí nic nepočítá ani nespouští', () async {
    final ctrl = StreamController<RenderJob>();
    final f = FakeRender()..streams.add(() => ctrl.stream);
    final seen = <RenderJob>[];
    final fw = follower(f, seen)..start();
    fw.pause();
    await ctrl.close();
    await settle();

    expect(f.watched, 1);
    expect(f.fetched, 0);
    expect(fw.interrupted, isFalse);
  });
}
