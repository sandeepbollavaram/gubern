import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:gubern_mobile/src/api.dart';
import 'package:gubern_mobile/src/credential_store.dart';
import 'package:gubern_mobile/src/hub.dart';
import 'package:gubern_mobile/src/screens/shell.dart';
import 'package:gubern_mobile/src/ui/theme.dart';

import 'approval_screen_test.dart' show NoKey, approval;

// R15 gate: swiping an Inbox row opens Review, Reject (with confirmation)
// and Copy hash; no gesture approves, and the row is never dismissed.
void main() {
  testWidgets('R15: an Inbox swipe offers actions, never Approve', (tester) async {
    final api = GubernApi(null, CredentialStore(MemoryStore()));
    final scope = AppScope(api: api, deviceKey: NoKey(), hub: Hub(api, onRevoked: () {}), themeMode: ValueNotifier(ThemeMode.dark), onUnpaired: () {});
    final a = approval({'tool': 'run_terminal', 'risk': 'HIGH RISK', 'description': 'Run tests', 'command': 'go test ./...'});
    await tester.pumpWidget(MaterialApp(
      theme: buildTheme(Brightness.dark),
      home: Scaffold(body: InboxSwipe(a: a, scope: scope, child: const SizedBox(height: 120, width: 400, child: Text('row')))),
    ));
    await tester.drag(find.text('row'), const Offset(-500, 0));
    await tester.pumpAndSettle();
    expect(find.text('Review'), findsOneWidget);
    expect(find.text('Reject…'), findsOneWidget);
    expect(find.text('Copy hash'), findsOneWidget);
    expect(find.textContaining('Approve'), findsNothing, reason: 'no gesture approves');
    // Closing the sheet: the row is still there (never dismissed).
    await tester.tapAt(const Offset(10, 10));
    await tester.pumpAndSettle();
    expect(find.text('row'), findsOneWidget);

    // Reject needs a confirmation first.
    await tester.drag(find.text('row'), const Offset(500, 0));
    await tester.pumpAndSettle();
    await tester.tap(find.text('Reject…'));
    await tester.pumpAndSettle();
    expect(find.text('Reject this request?'), findsOneWidget);
    await tester.tap(find.text('Cancel'));
    await tester.pumpAndSettle();
    expect(find.text('row'), findsOneWidget);

    // Long-press opens the same menu, still with no way to approve.
    await tester.longPress(find.text('row'));
    await tester.pumpAndSettle();
    expect(find.text('Review'), findsOneWidget);
    expect(find.text('Reject…'), findsOneWidget);
    expect(find.text('Copy hash'), findsOneWidget);
    expect(find.textContaining('Approve'), findsNothing, reason: 'no gesture approves');
  });
}
