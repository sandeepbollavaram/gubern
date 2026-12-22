import 'package:flutter_test/flutter_test.dart';
import 'package:gubern_mobile/src/api.dart';

void main() {
  // D12, D42 (R3 G-17): the app reads the emergency stop as the server
  // reports it, and never invents a time for a stop that was never used.
  test('reads a stop in force', () {
    final e = EmergencyInfo.fromJson({'stopped': true, 'by': 'owner', 'reason': 'runaway', 'at': '2026-11-14T10:00:00Z'});
    expect(e.stopped, isTrue);
    expect(e.by, 'owner');
    expect(e.reason, 'runaway');
    expect(e.at, isNotNull);
  });

  test("Go's zero time reads as no time", () {
    final e = EmergencyInfo.fromJson({'stopped': false, 'at': '0001-01-01T00:00:00Z'});
    expect(e.stopped, isFalse);
    expect(e.at, isNull);
  });

  test('an empty answer reads as not stopped', () {
    final e = EmergencyInfo.fromJson(const {});
    expect(e.stopped, isFalse);
    expect(e.by, isEmpty);
    expect(e.at, isNull);
  });

  // R3 G-18: the approval says when only a person may decide it.
  test('reads human_required on an approval', () {
    final base = {'id': 'a1', 'tool': 'write_file', 'expires_at': '2026-11-14T10:00:00Z'};
    expect(ApprovalView.fromJson({...base, 'human_required': true}).humanRequired, isTrue);
    expect(ApprovalView.fromJson(base).humanRequired, isFalse);
  });
}
