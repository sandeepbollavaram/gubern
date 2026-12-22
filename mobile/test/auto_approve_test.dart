import 'package:flutter_test/flutter_test.dart';
import 'package:gubern_mobile/src/api.dart';

void main() {
  // D-AUTO1: the approvals list carries the owner's auto-approve switch; the
  // app warns while it is on.
  test('reads the auto-approve switch', () {
    final a = AutoApproveInfo.fromJson({
      'available': true,
      'enabled': true,
      'since': '2026-11-14T06:30:00Z',
      'changed_via': 'dashboard',
      'decided': 3,
    });
    expect(a.enabled, isTrue);
    expect(a.available, isTrue);
    expect(a.decided, 3);
    expect(a.changedVia, 'dashboard');
    expect(a.since, isNotNull);
  });

  test('an older server without the switch reads as off and unavailable', () {
    final a = AutoApproveInfo.fromJson(const {});
    expect(a.enabled, isFalse);
    expect(a.available, isFalse);
    expect(a.decided, 0);
    expect(a.since, isNull);
  });
}
