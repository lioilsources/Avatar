import 'package:flutter_secure_storage/flutter_secure_storage.dart';

/// Úložiště přihlašovacích údajů zařízení.
///
/// Token zařízení je jediný klíč k identitám uživatele na serveru (fotky
/// obličeje, LoRA), proto patří do Keychainu / Keystore, ne do běžných
/// preferencí. Rozhraní existuje kvůli testům.
abstract class DeviceStore {
  Future<String?> readToken();
  Future<void> writeToken(String token);
  Future<void> deleteToken();

  /// Verze souhlasu, kterou uživatel potvrdil (null = ještě nepotvrdil).
  Future<String?> readConsent();
  Future<void> writeConsent(String version);
  Future<void> deleteConsent();

  /// Identity, které tohle zařízení nahrálo — kvůli „Smazat moje data“.
  Future<List<String>> readFaces();
  Future<void> writeFaces(List<String> ids);
}

class SecureDeviceStore implements DeviceStore {
  static const _token = 'device_token';
  static const _consent = 'consent_version';
  static const _faces = 'face_ids';

  final FlutterSecureStorage _s;
  SecureDeviceStore([FlutterSecureStorage? storage])
      : _s = storage ?? const FlutterSecureStorage();

  @override
  Future<String?> readToken() => _s.read(key: _token);
  @override
  Future<void> writeToken(String token) => _s.write(key: _token, value: token);
  @override
  Future<void> deleteToken() => _s.delete(key: _token);

  @override
  Future<String?> readConsent() => _s.read(key: _consent);
  @override
  Future<void> writeConsent(String version) =>
      _s.write(key: _consent, value: version);
  @override
  Future<void> deleteConsent() => _s.delete(key: _consent);

  @override
  Future<List<String>> readFaces() async {
    final raw = await _s.read(key: _faces);
    if (raw == null || raw.isEmpty) return const [];
    return raw.split(',');
  }

  @override
  Future<void> writeFaces(List<String> ids) =>
      _s.write(key: _faces, value: ids.join(','));
}

/// Paměťové úložiště pro testy a pro běh bez Keychainu.
class MemoryDeviceStore implements DeviceStore {
  String? token;
  String? consent;
  List<String> faces = [];

  MemoryDeviceStore({this.token, this.consent});

  @override
  Future<String?> readToken() async => token;
  @override
  Future<void> writeToken(String t) async => token = t;
  @override
  Future<void> deleteToken() async => token = null;

  @override
  Future<String?> readConsent() async => consent;
  @override
  Future<void> writeConsent(String version) async => consent = version;
  @override
  Future<void> deleteConsent() async => consent = null;

  @override
  Future<List<String>> readFaces() async => List.of(faces);
  @override
  Future<void> writeFaces(List<String> ids) async => faces = List.of(ids);
}
