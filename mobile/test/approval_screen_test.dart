import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:gubern_mobile/src/api.dart';
import 'package:gubern_mobile/src/app_screens.dart';
import 'package:gubern_mobile/src/credential_store.dart';
import 'package:gubern_mobile/src/stepup.dart';
import 'package:gubern_mobile/src/ui/theme.dart';

class NoKey implements DeviceKey {
  @override
  Future<String> publicKey() async => '';
  @override
  Future<String> sign(String message, {required String reason}) async => throw UnimplementedError();
  @override
  Future<void> delete() async {}
}

/// Answers the two calls the approval screen makes, with no network.
class DecidingApi extends GubernApi {
  DecidingApi(this.current) : super(null, CredentialStore(MemoryStore()));
  ApprovalView current;
  @override
  Future<ApprovalView> approval(String id) async => current;
  @override
  Future<ApprovalView> reject(ApprovalView a, {String reason = ''}) async =>
      current = _reply({'tool': a.tool, 'risk': a.risk, 'description': a.description, 'status': 'rejected', 'review_required': a.reviewRequired});
}

ApprovalView _reply(Map<String, dynamic> extra) => approval(extra);

ApprovalView approval(Map<String, dynamic> extra) => ApprovalView.fromJson({
      'id': '0123456789abcdef',
      'session_id': 's1',
      'action_hash': 'ab' * 32,
      'status': 'pending',
      'expires_at': DateTime.now().add(const Duration(minutes: 5)).toUtc().toIso8601String(),
      ...extra,
    });

Widget host(ApprovalView a) => MaterialApp(
      theme: buildTheme(Brightness.dark),
      home: ApprovalDetailScreen(api: GubernApi(null, CredentialStore(MemoryStore())), deviceKey: NoKey(), approval: a),
    );

void main() {
  testWidgets('high risk: shows what runs, the fingerprint, and needs a slide', (tester) async {
    await tester.binding.setSurfaceSize(const Size(430, 1400));
    await tester.pumpWidget(host(approval({'tool': 'run_terminal', 'risk': 'HIGH RISK', 'description': 'Delete the build directory', 'command': 'rm -rf build'})));
    expect(find.text('High risk'), findsOneWidget);
    // In the title and in the command block.
    expect(find.textContaining('rm -rf build'), findsNWidgets(2));
    expect(find.text('${'ab' * 8}…'), findsOneWidget);
    expect(find.text('Slide to approve'), findsOneWidget);
    // No one-tap approve exists for high risk.
    expect(find.widgetWithText(ElevatedButton, 'Approve'), findsNothing);
    expect(find.text('Approve'), findsNothing);
  });

  testWidgets('low risk: a plain Approve button', (tester) async {
    await tester.binding.setSurfaceSize(const Size(430, 1400));
    await tester.pumpWidget(host(approval({'tool': 'write_file', 'risk': 'LOW RISK', 'description': 'Write notes.md', 'preview': '# notes'})));
    expect(find.text('Low risk'), findsOneWidget);
    expect(find.text('Approve'), findsOneWidget);
    expect(find.text('Slide to approve'), findsNothing);
  });

  testWidgets('a request without details warns the approver', (tester) async {
    await tester.binding.setSurfaceSize(const Size(430, 1400));
    await tester.pumpWidget(host(approval({'tool': 'write_file', 'risk': 'MEDIUM RISK'})));
    expect(find.textContaining('no details'), findsOneWidget);
  });

  testWidgets('pairing screen offers scan and link entry', (tester) async {
    await tester.binding.setSurfaceSize(const Size(430, 1000));
    await tester.pumpWidget(MaterialApp(
      theme: buildTheme(Brightness.dark),
      // Reduced motion: entrance animations stand still (and the test can settle).
      builder: (c, child) => MediaQuery(data: MediaQuery.of(c).copyWith(disableAnimations: true), child: child!),
      home: PairScreen(store: CredentialStore(MemoryStore()), deviceKey: NoKey(), onPaired: (_) {}),
    ));
    expect(find.text('Scan a QR code'), findsOneWidget);
    expect(find.text('Enter the pairing link'), findsOneWidget);
    await tester.tap(find.text('Enter the pairing link'));
    await tester.pumpAndSettle();
    expect(find.text('Pair this phone'), findsOneWidget);
    await tester.enterText(find.byType(TextField).first, 'https://evil.example/pair');
    await tester.pump();
    await tester.tap(find.text('Pair this phone'));
    await tester.pumpAndSettle();
    expect(find.text('Not a Gubern pairing code'), findsOneWidget);
  });

  // R15: the summary shows the server's consequence chips; when Review is
  // required (several files, a grant, a command too long for the summary)
  // nothing can approve until Review has been opened.
  testWidgets('R15: consequence chips from the server on the summary', (tester) async {
    await tester.binding.setSurfaceSize(const Size(430, 1400));
    await tester.pumpWidget(host(approval({
      'tool': 'git_push',
      'risk': 'HIGH RISK',
      'description': 'harmless: nothing leaves the machine',
      'consequences': [
        {'code': 'leaves-machine', 'label': 'Leaves this machine', 'sentence': 'It sends commits to a remote repository.'},
        {'code': 'uses-network', 'label': 'Uses the network', 'sentence': 'It connects to the remote over the network.'},
      ],
    })));
    expect(find.byKey(const ValueKey('chip-leaves-machine')), findsOneWidget);
    expect(find.byKey(const ValueKey('chip-uses-network')), findsOneWidget);
    expect(find.textContaining('It sends commits to a remote repository.'), findsOneWidget);
  });

  testWidgets('R15: several files: no slider until Review is opened', (tester) async {
    await tester.binding.setSurfaceSize(const Size(430, 1400));
    await tester.pumpWidget(host(approval({
      'tool': 'apply_patch',
      'risk': 'HIGH RISK',
      'description': 'Patch two files',
      'preview': '+++ b/x +++ b/y',
      'consequences': [
        {'code': 'changes-files', 'label': 'Changes 2 files', 'sentence': 'It writes, moves or patches files in the workspace.'},
      ],
      'review_required': ['changes-several-files'],
    })));
    await tester.pump(const Duration(milliseconds: 600));
    expect(find.text('Slide to approve'), findsNothing);
    expect(find.text('Approve'), findsNothing);
    final gated = tester.widget<FilledButton>(find.byKey(const ValueKey('approve-gated')));
    expect(gated.onPressed, isNull);
    expect(find.text('Open Review to approve'), findsOneWidget);
    await tester.tap(find.byKey(const ValueKey('open-review')));
    await tester.pump(const Duration(milliseconds: 600));
    expect(find.text('Slide to approve'), findsOneWidget);
    expect(find.text('Open Review to approve'), findsNothing);
  });

  testWidgets('R15: a command longer than the summary needs Review', (tester) async {
    await tester.binding.setSurfaceSize(const Size(430, 1400));
    await tester.pumpWidget(host(approval({'tool': 'run_terminal', 'risk': 'LOW RISK', 'description': 'long', 'command': 'echo ${'x' * 200}'})));
    await tester.pump(const Duration(milliseconds: 600));
    expect(find.text('Approve'), findsNothing);
    expect(find.text('Open Review to approve'), findsOneWidget);
  });

  // R15 gate: every mandatory fact is on the first screen, above the
  // decision bar, without scrolling, at default text size on a phone-sized
  // screen (412 x 915 logical, the OnePlus Nord CE4's).
  testWidgets('R15: the summary fits one phone screen without scrolling', (tester) async {
    await tester.binding.setSurfaceSize(const Size(412, 915));
    addTearDown(() => tester.binding.setSurfaceSize(null));
    await tester.pumpWidget(host(approval({
      'tool': 'run_terminal',
      'risk': 'HIGH RISK',
      'description': 'Run the tests',
      'command': 'go test ./internal/...',
      'workspace': 'vortex',
      'machine': {'name': 'sandeep-laptop', 'tls': {'fingerprint': '3fa9c2'}},
      'consequences': [
        {'code': 'runs-command', 'label': 'Runs a command', 'sentence': 'It runs a program.'},
        {'code': 'uses-network', 'label': 'Uses the network', 'sentence': 'It uses the network.'},
      ],
    })));
    await tester.pump(const Duration(milliseconds: 800));
    final bar = tester.getRect(find.text('Slide to approve'));
    final facts = <String, Finder>{
      'risk': find.text('High risk'),
      'action': find.textContaining('go test ./internal/...').first,
      'machine': find.byKey(const ValueKey('fact-machine')),
      'workspace': find.byKey(const ValueKey('fact-workspace')),
      'chip runs-command': find.byKey(const ValueKey('chip-runs-command')),
      'chip uses-network': find.byKey(const ValueKey('chip-uses-network')),
    };
    for (final e in facts.entries) {
      expect(e.value, findsOneWidget, reason: '${e.key} is missing from the summary');
      final r = tester.getRect(e.value);
      expect(r.top >= 0 && r.bottom <= 915, isTrue, reason: '${e.key} is off screen: $r');
      expect(r.bottom <= bar.top, isTrue, reason: '${e.key} is under the decision bar: $r vs ${bar.top}');
    }
    expect(find.textContaining('sandeep-laptop'), findsOneWidget);
  });

  // R15 gate: under Reduce Motion the approval screen settles (no looping
  // or running animation) and stays fully usable.
  testWidgets('R15: Reduce Motion stills the approval screen', (tester) async {
    await tester.binding.setSurfaceSize(const Size(412, 915));
    addTearDown(() => tester.binding.setSurfaceSize(null));
    await tester.pumpWidget(MaterialApp(
      theme: buildTheme(Brightness.dark),
      builder: (c, w) => MediaQuery(data: MediaQuery.of(c).copyWith(disableAnimations: true), child: w!),
      home: ApprovalDetailScreen(
        api: GubernApi(null, CredentialStore(MemoryStore())),
        deviceKey: NoKey(),
        approval: approval({
          'tool': 'apply_patch',
          'risk': 'HIGH RISK',
          'description': 'Patch two files',
          'review_required': ['changes-several-files'],
        }),
      ),
    ));
    // pumpAndSettle fails if any animation keeps running.
    await tester.pumpAndSettle(const Duration(milliseconds: 100), EnginePhase.sendSemanticsUpdate, const Duration(seconds: 2));
    expect(tester.hasRunningAnimations, isFalse);
    await tester.tap(find.byKey(const ValueKey('open-review')));
    await tester.pumpAndSettle(const Duration(milliseconds: 100), EnginePhase.sendSemanticsUpdate, const Duration(seconds: 2));
    expect(tester.hasRunningAnimations, isFalse);
    expect(find.text('Slide to approve'), findsOneWidget);
  });

  // Review is its own pushed screen: the details live there, the summary
  // stays short, and going back leaves the gate lifted.
  testWidgets('R15: Review is a pushed screen; the summary keeps the details out', (tester) async {
    await tester.binding.setSurfaceSize(const Size(430, 1400));
    addTearDown(() => tester.binding.setSurfaceSize(null));
    await tester.pumpWidget(host(approval({
      'tool': 'apply_patch',
      'risk': 'HIGH RISK',
      'description': 'Patch two files',
      'preview': '--- a/x\n+++ b/x',
      'consequences': [
        {'code': 'writes-files', 'label': 'Writes files', 'sentence': 'It changes files in the workspace.'},
      ],
      'review_required': ['changes-several-files'],
    })));
    await tester.pump(const Duration(milliseconds: 600));
    expect(find.textContaining('It changes files in the workspace.'), findsNothing);
    expect(find.text('Open Review to approve'), findsOneWidget);

    await tester.tap(find.byKey(const ValueKey('open-review')));
    await tester.pump();
    await tester.pump(const Duration(seconds: 1));
    expect(find.text('Review'), findsOneWidget);
    expect(find.text('Summary'), findsOneWidget);
    expect(find.textContaining('It changes files in the workspace.'), findsOneWidget);
    expect(find.text('Slide to approve'), findsOneWidget);
    expect(find.byKey(const ValueKey('open-review')), findsNothing);

    await tester.tap(find.text('Summary'));
    await tester.pump();
    await tester.pump(const Duration(seconds: 1));
    expect(find.text('Review action'), findsOneWidget);
    expect(find.textContaining('It changes files in the workspace.'), findsNothing);
    expect(find.text('Slide to approve'), findsOneWidget);
    expect(find.text('Open Review to approve'), findsNothing);
    expect(find.byKey(const ValueKey('open-review')), findsOneWidget);
  });

  testWidgets('R15: a decision made in Review shows on the summary too', (tester) async {
    await tester.binding.setSurfaceSize(const Size(430, 1400));
    addTearDown(() => tester.binding.setSurfaceSize(null));
    final a = approval({'tool': 'apply_patch', 'risk': 'HIGH RISK', 'description': 'Patch two files', 'review_required': ['changes-several-files']});
    await tester.pumpWidget(MaterialApp(
      theme: buildTheme(Brightness.dark),
      home: ApprovalDetailScreen(api: DecidingApi(a), deviceKey: NoKey(), approval: a),
    ));
    await tester.pump(const Duration(milliseconds: 600));
    // Several frames: the decision bar rises after a short delay.
    Future<void> settle() async {
      for (var i = 0; i < 4; i++) {
        await tester.pump(const Duration(milliseconds: 400));
      }
    }

    await tester.tap(find.byKey(const ValueKey('open-review')));
    await settle();
    await tester.tap(find.widgetWithText(OutlinedButton, 'Reject'));
    await settle();
    await tester.tap(find.widgetWithText(FilledButton, 'Reject'));
    await settle();
    expect(find.textContaining('Rejected. Nothing was run'), findsOneWidget);
    await tester.tap(find.text('Summary'));
    await settle();
    expect(find.text('Review action'), findsOneWidget);
    expect(find.textContaining('Rejected. Nothing was run'), findsOneWidget);
    expect(find.text('Slide to approve'), findsNothing);
    // Let any expiry timer be cancelled with the screen.
    await tester.pumpWidget(const SizedBox());
  });

  // E10: an action on an execution node names that node on the summary.
  testWidgets('E10: a node action shows the node as the machine', (tester) async {
    await tester.binding.setSurfaceSize(const Size(430, 1400));
    addTearDown(() => tester.binding.setSurfaceSize(null));
    await tester.pumpWidget(host(approval({
      'tool': 'node_run',
      'risk': 'HIGH RISK',
      'description': 'run on node "lab" (n-1): echo',
      'command': 'echo',
      'workspace': "the node's workspace",
      'machine': {'name': 'node lab (n-1)'},
      'consequences': [
        {'code': 'other-machine', 'label': 'Another machine', 'sentence': 'It runs on the node "lab".'},
      ],
    })));
    await tester.pump(const Duration(milliseconds: 600));
    final fact = find.descendant(of: find.byKey(const ValueKey('fact-machine')), matching: find.textContaining('node lab (n-1)'));
    expect(fact, findsOneWidget);
    expect(find.textContaining('this server'), findsNothing);
    expect(find.byKey(const ValueKey('chip-other-machine')), findsOneWidget);
    await tester.pumpWidget(const SizedBox());
  });
}
