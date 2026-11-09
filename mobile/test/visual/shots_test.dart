// Renders the main screens at the design's frame size (393 x 852) with the
// sample data from the Figma file, to compare against the design side by
// side. Off by default; run with:
//
//   GUBERN_SHOTS=1 flutter test test/visual --update-goldens
//
// The PNGs land in test/visual/shots/ (git-ignored).
import 'dart:convert';
import 'dart:io';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:gubern_mobile/src/api.dart';
import 'package:gubern_mobile/src/credential_store.dart';
import 'package:gubern_mobile/src/screens/approval.dart';
import 'package:gubern_mobile/src/screens/shell.dart';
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

String _in(Duration d) => DateTime.now().add(d).toUtc().toIso8601String();

final approvalJson = <Map<String, dynamic>>[
  {
    'id': 'a1',
    'session_id': 'deploy-fix-2241',
    'tool': 'run_terminal',
    'risk': 'HIGH RISK',
    'description': 'Restart the api deployment',
    'command': 'kubectl rollout restart deployment api -n prod',
    'workspace': '~/projects/app',
    'action_hash': 'a3f9c2e81b07d4e5' * 4,
    'status': 'pending',
    'created_at': _in(const Duration(minutes: -7)),
    'expires_at': _in(const Duration(minutes: 7, seconds: 58)),
  },
  {
    'id': 'a2',
    'session_id': 'nightly-backups-1794169529',
    'tool': 'write_file',
    'risk': 'MEDIUM RISK',
    'description': 'create/overwrite file `~/gubern/automations/nightly-backup.cue`',
    'workspace': '~/gubern',
    'action_hash': 'b' * 64,
    'status': 'pending',
    'expires_at': _in(const Duration(minutes: 14, seconds: 32)),
  },
  {
    'id': 'a3',
    'session_id': 'why-is-api-slow',
    'tool': 'read_file',
    'risk': 'LOW RISK',
    'description': 'read 4 files in `~/projects/app/src`',
    'action_hash': 'c' * 64,
    'status': 'pending',
    'expires_at': _in(const Duration(minutes: 9, seconds: 10)),
  },
];

/// A local stand-in for the server's read API, with the design's sample data.
Object? respond(String path) {
  final now = DateTime.now().toUtc().toIso8601String();
  if (path.startsWith('/api/approvals/')) return approvalJson.firstWhere((a) => a['id'] == path.split('/').last);
  return switch (path) {
    '/api/approvals' => {'approvals': approvalJson},
    '/api/attention' => {
      'items': [
        {'id': 'r1', 'kind': 'route', 'severity': 'warning', 'title': 'Route api: 1 of 4 backends slow', 'detail': '10.0.0.7:8080 · p95 2.1 s · error rate 1.4%', 'href': '/routes/api', 'at': now},
      ],
    },
    '/api/me' => {'principal_id': 'p1', 'kind': 'person', 'name': 'Sandy', 'scopes': <String>[]},
    '/api/healing/status' => {'healthy': true, 'checks': <Object>[]},
    '/api/ai/cost' => {'provider': 'Sonnet 5.5', 'total_usd': 1.2, 'daily_budget': 10, 'remaining_budget': 8.8, 'requests_today': 2481},
    '/api/status' => {'version': 'v1.0.0', 'cluster_name': 'home', 'routes': 12},
    '/api/agents/history' => {
      'sessions': [
        for (final (i, t) in ['Route health report: week 45', 'api route: latency findings', 'gubern.cue: rate limit for /v1', 'Weekly route health review'].indexed)
          {'session_id': 's$i', 'summary': t, 'updated_at': _in(Duration(minutes: -6 - i * 90))},
      ],
    },
    '/api/runs' => {
      'runs': [
        {'id': 'run1', 'session_id': 's3', 'status': 'running', 'started_at': _in(const Duration(minutes: -2, seconds: -14))},
      ],
    },
    '/api/activity' => {
      'events': [
        {'type': 'tool_start', 'tool': 'read_file', 'label': 'gubern.cue', 'session_id': 's3', 'at': now},
      ],
    },
    _ => <String, dynamic>{},
  };
}

late HttpServer server;

GubernApi fakeApi() => GubernApi(
  Credentials(server: Uri.parse('http://127.0.0.1:${server.port}'), deviceId: 'd1', secret: 'x'),
  CredentialStore(MemoryStore()),
  client: HttpClient(),
);

ApprovalView get firstApproval => ApprovalView.fromJson(approvalJson.first);

Future<void> _fonts() async {
  Future<void> load(String family, List<String> files) async {
    final l = FontLoader(family);
    for (final f in files) {
      l.addFont(Future.value(ByteData.sublistView(File(f).readAsBytesSync())));
    }
    await l.load();
  }

  await load('FiraSans', ['assets/fonts/FiraSans-Regular.ttf', 'assets/fonts/FiraSans-Medium.ttf', 'assets/fonts/FiraSans-SemiBold.ttf', 'assets/fonts/FiraSans-Bold.ttf']);
  await load('FiraCode', ['assets/fonts/FiraCode-Regular.ttf', 'assets/fonts/FiraCode-Medium.ttf']);
  final lucide = (await rootBundle.load('packages/lucide_icons_flutter/assets/lucide.ttf'));
  await (FontLoader('packages/lucide_icons_flutter/Lucide')..addFont(Future.value(lucide))).load();
}

Widget _frame(Widget home) => MaterialApp(
  debugShowCheckedModeBanner: false,
  theme: buildTheme(Brightness.dark),
  builder: (c, child) => MediaQuery(
    data: MediaQuery.of(c).copyWith(disableAnimations: true, padding: const EdgeInsets.only(top: 59, bottom: 34), viewPadding: const EdgeInsets.only(top: 59, bottom: 34)),
    child: child!,
  ),
  home: home,
);

void main() {
  final on = Platform.environment['GUBERN_SHOTS'] == '1';

  setUpAll(() async {
    if (!on) return;
    HttpOverrides.global = null;
    await _fonts();
    server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    server.listen((r) {
      r.response.headers.contentType = ContentType.json;
      r.response.write(jsonEncode(respond(r.uri.path)));
      r.response.close();
    });
  });

  tearDownAll(() async {
    if (on) await server.close(force: true);
  });

  Future<void> shot(WidgetTester tester, Widget w, String name, {Future<void> Function()? then}) async {
    await tester.binding.setSurfaceSize(const Size(393, 852));
    tester.view.devicePixelRatio = 2;
    await tester.pumpWidget(_frame(w));
    for (var i = 0; i < 6; i++) {
      await tester.runAsync(() => Future<void>.delayed(const Duration(milliseconds: 30)));
      await tester.pump(const Duration(milliseconds: 300));
    }
    if (then != null) await then();
    await expectLater(find.byType(MaterialApp), matchesGoldenFile('shots/$name.png'));
    await tester.pumpWidget(const SizedBox());
    await tester.pump(const Duration(hours: 1));
  }

  testWidgets('home', (t) => shot(t, AppShell(api: fakeApi(), deviceKey: NoKey(), onUnpaired: () {}, themeMode: ValueNotifier(ThemeMode.dark)), 'home'), skip: !on);

  testWidgets('inbox', (t) async {
    await shot(t, AppShell(api: fakeApi(), deviceKey: NoKey(), onUnpaired: () {}, themeMode: ValueNotifier(ThemeMode.dark)), 'inbox', then: () async {
      await t.tap(find.text('Inbox').last);
      for (var i = 0; i < 4; i++) {
        await t.pump(const Duration(milliseconds: 300));
      }
    });
  }, skip: !on);

  testWidgets('review', (t) => shot(t, ApprovalDetailScreen(api: fakeApi(), deviceKey: NoKey(), approval: firstApproval), 'review'), skip: !on);
}
