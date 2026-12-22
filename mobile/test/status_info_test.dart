import 'package:flutter_test/flutter_test.dart';
import 'package:gubern_mobile/src/api.dart';

void main() {
  // R2: /api/status names the machine and its TLS fingerprint; Settings shows
  // the name so the person knows which computer this phone is connected to.
  test('reads the machine name and fingerprint', () {
    final s = StatusInfo.fromJson({
      'version': '1.0.0',
      'machine': {
        'name': 'laptop',
        'tls': {'listen': '0.0.0.0:9443', 'fingerprint': 'ab' * 32},
      },
    });
    expect(s.machineName, 'laptop');
    expect(s.tlsFingerprint, 'ab' * 32);
  });

  test('a server older than R2 has no machine: nothing is made up', () {
    final s = StatusInfo.fromJson({'version': '0.3.0'});
    expect(s.machineName, '');
    expect(s.tlsFingerprint, isNull);
  });
}
