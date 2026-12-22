import 'package:flutter_test/flutter_test.dart';
import 'package:gubern_mobile/src/pairing_link.dart';

void main() {
  final fp = 'ab' * 32;

  test('parses a pinned https link', () {
    final l = PairingLink.parse('gubern://pair?v=1&u=https%3A%2F%2Fhome.example%3A9443&c=abcd-efgh-jkmn&fp=$fp');
    expect(l.server.toString(), 'https://home.example:9443');
    expect(l.code, 'ABCD-EFGH-JKMN');
    expect(l.fingerprint, fp);
    expect(l.insecure, isFalse);
  });

  // R2: plain HTTP never crosses a network. A LAN or internet server must be
  // https; only this device (or the emulator's host loopback) may be http.
  test('refuses plain http to another machine', () {
    for (final host in ['192.168.1.5%3A9090', '10.26.17.29%3A9090', 'home.example', 'gubern.local%3A9090']) {
      expect(() => PairingLink.parse('gubern://pair?v=1&u=http%3A%2F%2F$host&c=ABCDEFGHJKMN'), throwsFormatException, reason: host);
    }
  });

  test('accepts plain http only on this device, marked insecure', () {
    for (final host in ['127.0.0.1%3A9090', 'localhost%3A9090', '10.0.2.2%3A9090']) {
      final l = PairingLink.parse('gubern://pair?v=1&u=http%3A%2F%2F$host&c=ABCDEFGHJKMN');
      expect(l.insecure, isTrue, reason: host);
      expect(l.fingerprint, isNull);
    }
  });

  test('requests refuse plain http to another machine (servers paired before R2)', () {
    expect(() => requireSecureTransport(Uri.parse('http://192.168.1.5:9090/api/approvals')), throwsA(isA<InsecureTransportException>()));
    requireSecureTransport(Uri.parse('http://127.0.0.1:9090/api/approvals'));
    requireSecureTransport(Uri.parse('http://10.0.2.2:9090/api/approvals'));
    requireSecureTransport(Uri.parse('https://192.168.1.5:9443/api/approvals'));
  });

  test('rejects malformed links', () {
    for (final bad in [
      'https://evil.example/pair?c=ABCD-EFGH-JKMN',
      'gubern://pair?v=2&u=https%3A%2F%2Fx&c=ABCD-EFGH-JKMN',
      'gubern://pair?v=1&c=ABCD-EFGH-JKMN',
      'gubern://pair?v=1&u=ftp%3A%2F%2Fx&c=ABCD-EFGH-JKMN',
      'gubern://pair?v=1&u=https%3A%2F%2Fx&c=short',
      'gubern://pair?v=1&u=https%3A%2F%2Fx&c=ABCD-EFGH-JKMN&fp=zz',
      // A fingerprint over plain http would pin nothing.
      'gubern://pair?v=1&u=http%3A%2F%2Fx&c=ABCD-EFGH-JKMN&fp=$fp',
    ]) {
      expect(() => PairingLink.parse(bad), throwsFormatException, reason: bad);
    }
  });
}
