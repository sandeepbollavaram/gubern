/// Hosts a plain-HTTP connection may go to: this device itself, or the
/// Android emulator's alias for its host's loopback (10.0.2.2), which never
/// leaves the developer's machine. Anything else must be https (R2): the
/// server serves plain HTTP on loopback only, and a pairing credential or an
/// approval must never cross a network in the clear.
bool isLocalHost(String host) {
  final h = host.toLowerCase();
  if (h == 'localhost' || h == '10.0.2.2' || h == '::1' || h == '[::1]') return true;
  return RegExp(r'^127\.(\d{1,3})\.(\d{1,3})\.(\d{1,3})$').hasMatch(h);
}

/// Thrown when a request would send credentials over plain HTTP to another
/// machine.
class InsecureTransportException implements Exception {
  InsecureTransportException(this.server);
  final Uri server;
  @override
  String toString() =>
      'This server uses plain HTTP over the network. Turn on its TLS listener (GUBERN_API_TLS_LISTEN) and pair again.';
}

/// Refuses [url] when it is plain HTTP to anything but this device.
void requireSecureTransport(Uri url) {
  if (url.scheme == 'http' && !isLocalHost(url.host)) throw InsecureTransportException(url);
}

/// Parses the pairing QR the Gubern dashboard shows:
/// `gubern://pair?v=1&u=<server URL>&c=<code>[&fp=<sha256 hex>]`
/// (docs/design/pairing.md §2).
class PairingLink {
  PairingLink({required this.server, required this.code, this.fingerprint, this.alternates = const []});

  /// Other addresses of the same server (a=), e.g. its VPN address; only
  /// https, and only with a pin.
  final List<Uri> alternates;

  /// The Gubern server's base URL.
  final Uri server;

  /// The one-time pairing code, XXXX-XXXX-XXXX.
  final String code;

  /// SHA-256 (lowercase hex) of the server's TLS certificate, when the
  /// server published one. The app pins it for every later request.
  final String? fingerprint;

  /// True when the connection would not be encrypted: plain HTTP. Only a
  /// server on this device (or the emulator's host) can be plain HTTP, and
  /// only after the person confirms; parse refuses it for any other host.
  bool get insecure => server.scheme != 'https';

  static final _code = RegExp(r'^[0-9A-Za-z]{4}-?[0-9A-Za-z]{4}-?[0-9A-Za-z]{4}$');
  static final _fp = RegExp(r'^[0-9a-f]{64}$');

  /// Parses [raw]; throws [FormatException] for anything that is not a
  /// well-formed version-1 pairing link.
  static PairingLink parse(String raw) {
    final uri = Uri.tryParse(raw.trim());
    if (uri == null || uri.scheme != 'gubern' || uri.host != 'pair') {
      throw const FormatException('Not a Gubern pairing code');
    }
    final q = uri.queryParameters;
    if (q['v'] != '1') {
      throw const FormatException('This pairing code needs a newer app');
    }
    final server = Uri.tryParse(q['u'] ?? '');
    if (server == null || (server.scheme != 'https' && server.scheme != 'http') || server.host.isEmpty) {
      throw const FormatException('The pairing code has no valid server address');
    }
    final code = q['c'] ?? '';
    if (!_code.hasMatch(code)) {
      throw const FormatException('The pairing code is malformed');
    }
    String? fp = q['fp']?.toLowerCase().replaceAll(':', '');
    if (fp != null && fp.isEmpty) fp = null;
    if (fp != null && !_fp.hasMatch(fp)) {
      throw const FormatException('The server fingerprint is malformed');
    }
    if (fp != null && server.scheme != 'https') {
      throw const FormatException('A pinned server must use https');
    }
    if (server.scheme == 'http' && !isLocalHost(server.host)) {
      throw const FormatException(
          'This server uses plain HTTP over the network. Turn on its TLS listener (GUBERN_API_TLS_LISTEN) and pair again.');
    }
    final alts = <Uri>[];
    if (fp != null) {
      for (final a in uri.queryParametersAll['a'] ?? const <String>[]) {
        final u = Uri.tryParse(a);
        if (u != null && u.scheme == 'https' && u.host.isNotEmpty && u != server) alts.add(u);
      }
    }
    return PairingLink(server: server, code: code.toUpperCase(), fingerprint: fp, alternates: alts);
  }
}
