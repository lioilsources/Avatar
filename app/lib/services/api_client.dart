import 'dart:async';
import 'dart:convert';
import 'dart:typed_data';

import 'package:http/http.dart' as http;

import '../models/attribute.dart';
import '../models/preset.dart';
import '../models/render_job.dart';
import 'device_store.dart';

class ApiException implements Exception {
  final String message;
  final int? statusCode;

  /// Strojový kód chyby ze serveru (např. `face_limit`), jinak null.
  final String? code;
  ApiException(this.message, [this.statusCode, this.code]);
  @override
  String toString() => message;
}

/// Render, který appka sledovala, když ji systém uspal nebo zabil.
class PendingRender {
  final String jobId;
  final String presetId;
  final String? faceId;
  const PendingRender(
      {required this.jobId, required this.presetId, this.faceId});
}

/// Identita (sada fotek jednoho člověka) uložená na serveru.
class FaceSummary {
  final String id;
  final DateTime createdAt;
  final int photos;

  /// Stav tréninku modelu podoby: none, queued, running, done, failed.
  final String trainState;
  const FaceSummary(
      {required this.id,
      required this.createdAt,
      required this.photos,
      required this.trainState});

  factory FaceSummary.fromJson(Map<String, dynamic> j) => FaceSummary(
        id: j['face_id'] as String,
        createdAt: DateTime.parse(j['created_at'] as String).toLocal(),
        photos: (j['photos'] as num?)?.toInt() ?? 0,
        trainState: j['train_state'] as String? ?? 'none',
      );
}

/// Verze textu souhlasu. Změna textu = nová verze = souhlas znovu.
const String kConsentVersion = '2026-12-16';

/// Klient avatar-api.
///
/// Všechno kromě katalogu chce `Authorization: Bearer <device_token>`.
/// Token si klient vyžádá sám při prvním požadavku a uloží do [DeviceStore].
class ApiClient {
  final String baseUrl;
  final http.Client _http;
  final DeviceStore store;

  Future<String>? _registering;

  ApiClient({required this.baseUrl, http.Client? client, DeviceStore? store})
      : _http = client ?? http.Client(),
        store = store ?? MemoryDeviceStore();

  /// Jak dlouho smí SSE stream mlčet, než se bere jako mrtvý.
  Duration sseStallTimeout = const Duration(seconds: 45);

  Uri _uri(String path) => Uri.parse('$baseUrl$path');

  /// Vrátí token zařízení; když žádný není, zaregistruje zařízení.
  Future<String> _token() async {
    final existing = await store.readToken();
    if (existing != null && existing.isNotEmpty) return existing;
    // Souběžné požadavky nesmí založit víc zařízení.
    return _registering ??= _register().whenComplete(() => _registering = null);
  }

  Future<String> _register() async {
    final resp = await _http.post(_uri('/v1/devices'));
    final body = _decode(resp);
    final token = body['device_token'] as String?;
    if (token == null || token.isEmpty) {
      throw ApiException('server nevrátil token zařízení');
    }
    await store.writeToken(token);
    // Nové zařízení na serveru nemá souhlas ani identity.
    await store.deleteConsent();
    await store.writeFaces(const []);
    return token;
  }

  /// Pošle požadavek s tokenem. Při 401 (token zneplatněný, např. po
  /// obnově serveru) se zařízení zaregistruje znovu a požadavek zopakuje.
  Future<http.Response> _authed(
      Future<http.Response> Function(Map<String, String> headers) send) async {
    var resp = await send({'Authorization': 'Bearer ${await _token()}'});
    if (resp.statusCode == 401) {
      await store.deleteToken();
      resp = await send({'Authorization': 'Bearer ${await _token()}'});
    }
    return resp;
  }

  /// Má uživatel potvrzený aktuální souhlas?
  Future<bool> hasConsent() async =>
      await store.readConsent() == kConsentVersion;

  /// Zapíše souhlas na server a lokálně.
  Future<void> recordConsent() async {
    final resp = await _authed((h) => _http.post(
          _uri('/v1/consents'),
          headers: {...h, 'Content-Type': 'application/json'},
          body: jsonEncode({
            'version': kConsentVersion,
            'adult': true,
            'own_face': true,
          }),
        ));
    _decode(resp);
    await store.writeConsent(kConsentVersion);
  }

  /// Smaže identitu i všechno odvozené (výsledky, LoRA). 404 znamená,
  /// že už smazaná je — pro uživatele je to totéž.
  Future<void> deleteFace(String faceId) async {
    final resp = await _authed(
        (h) => _http.delete(_uri('/v1/faces/$faceId'), headers: h));
    if (resp.statusCode != 204 && resp.statusCode != 404) _decode(resp);
    final faces = await store.readFaces();
    await store.writeFaces(faces.where((f) => f != faceId).toList());
  }

  /// Smaže všechny identity zařízení. Bere je ze serveru, ne z lokálního
  /// seznamu: ten po reinstalaci nebo obnově zálohy nemusí být úplný.
  Future<int> deleteAllFaces() async {
    final (:faces, limit: _) = await listFaces();
    for (final f in faces) {
      await deleteFace(f.id);
    }
    return faces.length;
  }

  /// Identity zařízení podle serveru (nejnovější první) a jejich limit.
  /// Lokální seznam se srovná se serverem.
  Future<({List<FaceSummary> faces, int limit})> listFaces() async {
    final resp =
        await _authed((h) => _http.get(_uri('/v1/faces'), headers: h));
    final body = _decode(resp);
    final faces = [
      for (final f in body['faces'] as List<dynamic>? ?? const [])
        FaceSummary.fromJson(f as Map<String, dynamic>)
    ];
    await store.writeFaces([for (final f in faces) f.id]);
    return (faces: faces, limit: (body['limit'] as num?)?.toInt() ?? 0);
  }

  /// Referenční fotka identity pro náhled v seznamu.
  Future<Uint8List> faceThumb(String faceId) async {
    final resp = await _authed(
        (h) => _http.get(_uri('/v1/faces/$faceId/thumb'), headers: h));
    if (resp.statusCode != 200) _decode(resp);
    return resp.bodyBytes;
  }

  Future<List<Preset>> listPresets() async {
    final resp = await _http.get(_uri('/v1/presets'));
    final body = _decode(resp);
    final list = (body['presets'] as List<dynamic>? ?? const []);
    return list
        .map((e) => Preset.fromJson(e as Map<String, dynamic>))
        .toList(growable: false);
  }

  /// Tabulka atributů pro editor vzhledu.
  Future<AttributeCatalog> getAttributes() async {
    final resp = await _http.get(_uri('/v1/attributes'));
    return AttributeCatalog.fromJson(_decode(resp));
  }

  /// Nahraje fotky a založí identitu. Vrací face_id.
  ///
  /// Bez souhlasu server vrátí 403 — volající má nejdřív ukázat
  /// obrazovku souhlasu a zavolat [recordConsent].
  Future<String> createFace(List<({String name, Uint8List bytes})> photos) async {
    final resp = await _authed((h) async {
      final req = http.MultipartRequest('POST', _uri('/v1/faces'));
      req.headers.addAll(h);
      for (final p in photos) {
        req.files.add(http.MultipartFile.fromBytes('photos', p.bytes, filename: p.name));
      }
      return http.Response.fromStream(await _http.send(req));
    });
    final body = _decode(resp);

    final id = body['face_id'] as String?;
    if (id == null) throw ApiException('server nevrátil face_id');
    await store.writeFaces([...await store.readFaces(), id]);
    return id;
  }

  /// Rysy přečtené ze selfie (atribut → volba). Null, dokud analýza
  /// na serveru nedoběhne.
  Future<Map<String, String>?> faceTraits(String faceId) async {
    final resp =
        await _authed((h) => _http.get(_uri('/v1/faces/$faceId'), headers: h));
    final traits = _decode(resp)['traits'] as Map<String, dynamic>?;
    return traits?.map((k, v) => MapEntry(k, v as String));
  }

  /// Zapamatuje si rozběhnutý render, aby ho šlo napojit i po zabití appky.
  Future<void> savePendingRender(
          {required String jobId, required String presetId, String? faceId}) =>
      store.writePendingRender(jsonEncode(
          {'job_id': jobId, 'preset_id': presetId, 'face_id': ?faceId}));

  /// Rozběhnutý render z minula, nebo null.
  Future<PendingRender?> readPendingRender() async {
    final raw = await store.readPendingRender();
    if (raw == null || raw.isEmpty) return null;
    try {
      final j = jsonDecode(raw) as Map<String, dynamic>;
      return PendingRender(
        jobId: j['job_id'] as String,
        presetId: j['preset_id'] as String,
        faceId: j['face_id'] as String?,
      );
    } catch (_) {
      await store.writePendingRender(null);
      return null;
    }
  }

  Future<void> clearPendingRender() => store.writePendingRender(null);

  /// Zařadí render do fronty. Vrací job.
  Future<RenderJob> createRender({
    required String faceId,
    required String presetId,
    Map<String, dynamic> attrs = const {},
    int? seed,
  }) async {
    final resp = await _authed((h) => _http.post(
          _uri('/v1/renders'),
          headers: {...h, 'Content-Type': 'application/json'},
          body: jsonEncode({
            'face_id': faceId,
            'preset_id': presetId,
            'attrs': attrs,
            'seed': ?seed,
          }),
        ));
    final body = _decode(resp);
    return RenderJob.fromJson(body);
  }

  Future<RenderJob> getRender(String jobId) async {
    final resp =
        await _authed((h) => _http.get(_uri('/v1/renders/$jobId'), headers: h));
    return RenderJob.fromJson(_decode(resp));
  }

  /// Sleduje průběh renderu přes SSE.
  ///
  /// Server posílá `event: progress` s JSON stavem a na konci `event: end`.
  /// Když stream spadne, dopadne to na volajícího — ten má fallback
  /// na polling přes [getRender].
  Stream<RenderJob> watchRender(String jobId) async* {
    final req = http.Request('GET', _uri('/v1/renders/$jobId/events'));
    req.headers['Authorization'] = 'Bearer ${await _token()}';
    req.headers['Accept'] = 'text/event-stream';
    req.headers['Cache-Control'] = 'no-cache';

    final resp = await _http.send(req);
    if (resp.statusCode != 200) {
      throw ApiException('SSE stream selhal', resp.statusCode);
    }

    String? event;
    // Server posílá heartbeat každých 15 s. Ticho delší než [sseStallTimeout]
    // znamená mrtvé spojení (typicky po uspání appky) — volající se napojí
    // znovu.
    await for (final line in resp.stream
        .transform(utf8.decoder)
        .transform(const LineSplitter())
        .timeout(sseStallTimeout)) {
      if (line.startsWith(':')) continue; // heartbeat

      if (line.startsWith('event:')) {
        event = line.substring(6).trim();
        continue;
      }

      if (line.startsWith('data:')) {
        final payload = line.substring(5).trim();
        if (event == 'end') return;
        if (payload.isEmpty) continue;
        try {
          yield RenderJob.fromJson(jsonDecode(payload) as Map<String, dynamic>);
        } catch (_) {
          // Poškozený rámec radši přeskočíme, než abychom shodili stream.
          continue;
        }
      }
    }
  }

  /// Spustí trénink per-user LoRA na pozadí.
  ///
  /// Vrací se okamžitě — appka mezitím jede dál na instant tracku.
  Future<TrainStatus> startTraining(String faceId) async {
    final resp = await _authed(
        (h) => _http.post(_uri('/v1/faces/$faceId/train'), headers: h));
    final body = _decode(resp);
    return TrainStatus(
      faceId: faceId,
      faceVersion: 1,
      state: _parseState(body['state'] as String?),
      steps: (body['steps'] as num?)?.toInt() ?? 0,
    );
  }

  Future<TrainStatus> trainingStatus(String faceId) async {
    final resp = await _authed(
        (h) => _http.get(_uri('/v1/faces/$faceId/train'), headers: h));
    return TrainStatus.fromJson(_decode(resp));
  }

  /// Zrenderuje uložený recept znovu.
  ///
  /// Hlavní použití: po dotrénování LoRA dá tentýž recept výrazně
  /// podobnější výsledek, protože identita mezitím povýšila na face_v2.
  Future<RenderJob> rerender(String recipeId, {String? presetId}) async {
    final resp = await _authed((h) => _http.post(
          _uri('/v1/renders/rerender'),
          headers: {...h, 'Content-Type': 'application/json'},
          body: jsonEncode({'recipe_id': recipeId, 'preset_id': ?presetId}),
        ));
    return RenderJob.fromJson(_decode(resp));
  }

  /// Stáhne hotový obrázek.
  Future<Uint8List> fetchResult(String jobId) async {
    final resp = await _authed(
        (h) => _http.get(_uri('/v1/renders/$jobId/result'), headers: h));
    if (resp.statusCode != 200) {
      throw ApiException('výsledek se nepodařilo stáhnout', resp.statusCode);
    }
    return resp.bodyBytes;
  }

  TrainState _parseState(String? s) => switch (s) {
        'queued' => TrainState.queued,
        'running' => TrainState.running,
        'done' => TrainState.done,
        'failed' => TrainState.failed,
        _ => TrainState.none,
      };

  Map<String, dynamic> _decode(http.Response resp) {
    Map<String, dynamic> body;
    try {
      body = jsonDecode(utf8.decode(resp.bodyBytes)) as Map<String, dynamic>;
    } catch (_) {
      throw ApiException(
        'server vrátil neočekávanou odpověď (HTTP ${resp.statusCode})',
        resp.statusCode,
      );
    }
    if (resp.statusCode >= 400) {
      throw ApiException(body['error'] as String? ?? 'chyba serveru',
          resp.statusCode, body['code'] as String?);
    }
    return body;
  }

  void dispose() => _http.close();
}
