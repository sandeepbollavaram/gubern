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
import 'package:gubern_mobile/src/hub.dart';
import 'package:gubern_mobile/src/screens/approval.dart';
import 'package:gubern_mobile/src/screens/onboarding.dart';
import 'package:gubern_mobile/src/screens/operate.dart';
import 'package:gubern_mobile/src/screens/pair.dart';
import 'package:gubern_mobile/src/screens/settings.dart';
import 'package:gubern_mobile/src/lock.dart';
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
Object? respond(Uri uri) {
  final path = uri.path;
  final sid = uri.queryParameters['session_id'];
  final now = DateTime.now().toUtc().toIso8601String();
  if (path.startsWith('/api/approvals/')) return approvalJson.firstWhere((a) => a['id'] == path.split('/').last);
  return switch (path) {
    '/api/approvals' => {'approvals': [for (final a in approvalJson) if (sid == null || a['session_id'] == sid) a]},
    '/api/attention' => {
      'items': [
        {'id': 'r1', 'kind': 'route', 'severity': 'warning', 'title': 'Route api: 1 of 4 backends slow', 'detail': '10.0.0.7:8080 · p95 2.1 s · error rate 1.4%', 'href': '/routes/api', 'at': now},
      ],
    },
    '/api/routes' => {
      'routes': [
        {
          'name': 'frontend',
          'protocol': 'https',
          'listen': ':8443',
          'active': 38,
          'traffic': {'window_seconds': 300, 'requests': 950, 'errors': 0, 'p50_ms': 21.0, 'p95_ms': 38.0},
          'backends': [{'addr': '10.0.0.4:3000', 'state': 'healthy'}],
        },
        {
          'name': 'api',
          'protocol': 'https',
          'listen': ':8444',
          'active': 142,
          'traffic': {'window_seconds': 300, 'requests': 1834, 'errors': 26, 'p50_ms': 61.0, 'p95_ms': 412.5},
          'backends': [
            {'addr': '10.0.0.5:8080', 'state': 'healthy', 'traffic': {'window_seconds': 300, 'requests': 470, 'errors': 0, 'p50_ms': 48.0, 'p95_ms': 120.0}},
            {'addr': '10.0.0.6:8080', 'state': 'healthy', 'traffic': {'window_seconds': 300, 'requests': 462, 'errors': 1, 'p50_ms': 52.0, 'p95_ms': 131.0}},
            {
              'addr': '10.0.0.7:8080',
              'state': 'degraded',
              'consecutive_failures': 3,
              'last_error': 'upstream timeout after 2s',
              'traffic': {'window_seconds': 300, 'requests': 431, 'errors': 25, 'p50_ms': 880.0, 'p95_ms': 2100.0},
            },
            {'addr': '10.0.0.8:8080', 'state': 'healthy', 'traffic': {'window_seconds': 300, 'requests': 471, 'errors': 0, 'p50_ms': 50.0, 'p95_ms': 118.0}},
          ],
        },
        {'name': 'staging', 'protocol': 'http', 'listen': ':8080', 'active': 21},
        {'name': 'postgres', 'protocol': 'tcp', 'listen': ':15432', 'active': 0},
      ],
    },
    '/api/ai/cost/history' => {
      'days': [
        for (final (i, usd) in [0.42, 0.88, 0.31, 1.64, 0.97, 1.35, 1.2].indexed)
          {'date': DateTime.now().subtract(Duration(days: 6 - i)).toIso8601String().substring(0, 10), 'requests': 40 + i * 9, 'tokens': 20000 + i * 3000, 'usd': usd},
      ],
    },
    '/api/workspaces' => {
      'workspaces': [
        {'name': 'gubern', 'path': '/home/sandy/gubern', 'default': true},
      ],
      'sandbox': {
        'label': 'Isolated (Linux)',
        'adapter': 'bubblewrap',
        'level': 'isolated',
        'platform': 'linux',
        'network': 'on',
        'enforced': ['only the workspace is writable', 'home folder and server state are hidden', 'system folders are read-only', 'separate process namespace', 'at most 256 processes'],
        'not_enforced': ['memory cap (needs cgroups)', 'system call filter (seccomp)'],
      },
    },
    '/api/mcp/connectors' => {
      'connectors': [
        {
          'id': 'github',
          'name': 'GitHub',
          'transport': 'http',
          'enabled': true,
          'status': {'state': 'connected', 'tools': ['mcp__github__list_issues', 'mcp__github__create_pr'], 'guard': {'breaker': 'open'}},
        },
        {'id': 'files', 'name': 'Local files', 'transport': 'stdio', 'enabled': false, 'status': {'state': 'disabled'}},
      ],
    },
    '/api/devices' => {
      'devices': [
        {'id': 'd1', 'label': "Sandy's iPhone", 'created_at': now},
        {'id': 'd2', 'label': 'Pixel 8', 'created_at': now, 'last_seen_at': _in(const Duration(days: -2))},
      ],
    },
    '/api/me' => {'principal_id': 'p1', 'kind': 'person', 'name': 'Sandy', 'scopes': <String>[]},
    '/api/healing/status' => {'healthy': true, 'checks': <Object>[]},
    '/api/ai/cost' => {
      'provider': 'Sonnet 5.5',
      'total_usd': 1.2,
      'daily_budget': 10,
      'remaining_budget': 8.8,
      'requests_today': 2481,
      'providers': [
        {'name': 'claude', 'host': 'api.anthropic.com', 'breaker': 'open', 'consecutive_failures': 5},
        {'name': 'openai', 'host': 'api.openai.com', 'breaker': 'closed'},
      ],
    },
    '/api/status' => {'version': 'v1.0.0', 'cluster_name': 'home', 'routes': 12},
    '/api/agents/history' => {
      'sessions': [
        for (final (i, t) in ['Route health report: week 45', 'api route: latency findings', 'gubern.cue: rate limit for /v1', 'Weekly route health review'].indexed)
          {'session_id': 's$i', 'summary': t, 'updated_at': _in(Duration(minutes: -6 - i * 90))},
      ],
    },
    '/api/agents/history/nightly-backups-1794169529' => {
      'messages': [
        {'role': 'user', 'content': 'set up backups'},
        {
          'role': 'assistant',
          'content': 'I checked the local sources below. Creating automations/nightly-backup.cue needs your approval. Network is off; no web sources were fetched.',
        },
      ],
    },
    '/api/runs' when sid != null => {'runs': <Object>[]},
    '/api/runs' => {
      'runs': [
        {'id': 'run1', 'session_id': 's3', 'status': 'running', 'title': 'Weekly route health review', 'started_at': _in(const Duration(minutes: -2, seconds: -14))},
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

Widget _frame(Widget home, {Brightness brightness = Brightness.dark, bool reduced = true}) => MaterialApp(
  debugShowCheckedModeBanner: false,
  theme: buildTheme(brightness),
  builder: (c, child) => MediaQuery(
    data: MediaQuery.of(c).copyWith(disableAnimations: reduced, padding: const EdgeInsets.only(top: 59, bottom: 34), viewPadding: const EdgeInsets.only(top: 59, bottom: 34)),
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
      r.response.write(jsonEncode(respond(r.uri)));
      r.response.close();
    });
  });

  tearDownAll(() async {
    if (on) await server.close(force: true);
  });

  Future<void> shot(WidgetTester tester, Widget w, String name, {Future<void> Function()? then, Brightness brightness = Brightness.dark, bool reduced = true}) async {
    await tester.binding.setSurfaceSize(const Size(393, 852));
    tester.view.devicePixelRatio = 2;
    await tester.pumpWidget(_frame(w, brightness: brightness, reduced: reduced));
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

  testWidgets('chats', (t) async {
    await shot(t, AppShell(api: fakeApi(), deviceKey: NoKey(), onUnpaired: () {}, themeMode: ValueNotifier(ThemeMode.dark)), 'chats', then: () async {
      await t.tap(find.text('Chats').last);
      for (var i = 0; i < 4; i++) {
        await t.pump(const Duration(milliseconds: 300));
      }
    });
  }, skip: !on);

  testWidgets('new chat', (t) async {
    await shot(t, AppShell(api: fakeApi(), deviceKey: NoKey(), onUnpaired: () {}, themeMode: ValueNotifier(ThemeMode.dark)), 'newchat', then: () async {
      await t.tap(find.text('Chats').last);
      await t.pump(const Duration(milliseconds: 300));
      await t.tap(find.bySemanticsLabel('New chat'));
      for (var i = 0; i < 5; i++) {
        await t.runAsync(() => Future<void>.delayed(const Duration(milliseconds: 30)));
        await t.pump(const Duration(milliseconds: 300));
      }
    });
  }, skip: !on);

  testWidgets('chat', (t) {
    final scope = AppScope(
      api: fakeApi(),
      deviceKey: NoKey(),
      hub: Hub(fakeApi(), onRevoked: () {}),
      themeMode: ValueNotifier(ThemeMode.dark),
      onUnpaired: () {},
    );
    return shot(t, scope.chatScreen(sessionId: 'nightly-backups-1794169529', title: 'set up backups'), 'chat');
  }, skip: !on);

  testWidgets('operate', (t) async {
    await shot(t, AppShell(api: fakeApi(), deviceKey: NoKey(), onUnpaired: () {}, themeMode: ValueNotifier(ThemeMode.dark)), 'operate', then: () async {
      await t.tap(find.text('Operate').last);
      for (var i = 0; i < 4; i++) {
        await t.runAsync(() => Future<void>.delayed(const Duration(milliseconds: 30)));
        await t.pump(const Duration(milliseconds: 300));
      }
    });
  }, skip: !on);

  testWidgets('route detail', (t) async {
    final r = (respond(Uri.parse('/api/routes'))! as Map)['routes'][1] as Map<String, dynamic>;
    await shot(t, RouteDetailScreen(route: RouteInfo.fromJson(r)), 'route');
  }, skip: !on);

  testWidgets('home light', (t) => shot(t, AppShell(api: fakeApi(), deviceKey: NoKey(), onUnpaired: () {}, themeMode: ValueNotifier(ThemeMode.light)), 'home-light', brightness: Brightness.light), skip: !on);

  testWidgets('review light', (t) => shot(t, ApprovalDetailScreen(api: fakeApi(), deviceKey: NoKey(), approval: firstApproval), 'review-light', brightness: Brightness.light), skip: !on);

  // The intro at four moments, and the tab pill in mid-flight: evidence of
  // the running motion, not only its end states.
  testWidgets('intro frames', (t) async {
    await t.binding.setSurfaceSize(const Size(393, 852));
    t.view.devicePixelRatio = 2;
    await t.pumpWidget(_frame(const LaunchScreen(), reduced: false));
    var at = 0;
    for (final ms in [500, 900, 1500, 2400]) {
      await t.pump(Duration(milliseconds: ms - at));
      at = ms;
      await expectLater(find.byType(MaterialApp), matchesGoldenFile('shots/intro-$ms.png'));
    }
    await t.pumpWidget(const SizedBox());
  }, skip: !on);

  testWidgets('tab pill in flight', (t) async {
    await shot(t, AppShell(api: fakeApi(), deviceKey: NoKey(), onUnpaired: () {}, themeMode: ValueNotifier(ThemeMode.dark)), 'pill-flight', then: () async {
      await t.tap(find.text('Operate').last);
      await t.pump();
      await t.pump(const Duration(milliseconds: 90));
    }, reduced: false);
  }, skip: !on);

  for (final page in [0, 1, 2]) {
    testWidgets('onboarding $page', (t) async {
      await shot(t, OnboardingScreen(onDone: () {}), 'onboarding$page', then: () async {
        for (var i = 0; i < page; i++) {
          await t.tap(find.text('Continue'));
          await t.pump(const Duration(milliseconds: 500));
          await t.pump(const Duration(milliseconds: 500));
        }
      });
    }, skip: !on);
  }

  testWidgets('pair', (t) => shot(t, PairScreen(store: CredentialStore(MemoryStore()), deviceKey: NoKey(), onPaired: (_) {}), 'pair'), skip: !on);

  testWidgets('pair link', (t) => shot(t, const LinkEntryScreen(), 'pairlink'), skip: !on);

  testWidgets('security', (t) => shot(t, const ApprovalSecurityScreen(), 'security'), skip: !on);

  testWidgets('settings', (t) async {
    final hub = Hub(fakeApi(), onRevoked: () {});
    await t.runAsync(hub.refresh);
    final scope = AppScope(api: fakeApi(), deviceKey: NoKey(), hub: hub, themeMode: ValueNotifier(ThemeMode.dark), onUnpaired: () {}, lock: LockController(CredentialStore(MemoryStore())));
    await shot(t, SettingsScreen(scope: scope), 'settings');
  }, skip: !on);

  testWidgets('spend detail', (t) async {
    final cost = CostInfo.fromJson((respond(Uri.parse('/api/ai/cost'))! as Map<String, dynamic>));
    await shot(t, SpendDetailScreen(cost: cost, api: fakeApi()), 'spend');
  }, skip: !on);

  testWidgets('review', (t) => shot(t, ApprovalDetailScreen(api: fakeApi(), deviceKey: NoKey(), approval: firstApproval), 'review'), skip: !on);
}
