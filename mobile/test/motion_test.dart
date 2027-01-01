import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:gubern_mobile/src/app_screens.dart';
import 'package:gubern_mobile/src/screens/onboarding.dart';
import 'package:gubern_mobile/src/ui/brand.dart';
import 'package:gubern_mobile/src/ui/celebrate.dart';
import 'package:gubern_mobile/src/ui/kit.dart';
import 'package:gubern_mobile/src/ui/scroll_motion.dart';
import 'package:gubern_mobile/src/ui/theme.dart';
import 'package:gubern_mobile/src/ui/widgets.dart';
import 'package:lucide_icons_flutter/lucide_icons.dart';

// Motion: what triggers it, where it ends, that Reduce Motion stills it,
// and that nothing keeps running (the test binding fails a test that
// leaves a timer or ticker behind).

Widget host(Widget child, {bool reduced = false}) => MaterialApp(
  theme: buildTheme(Brightness.dark),
  builder: (c, w) => MediaQuery(data: MediaQuery.of(c).copyWith(disableAnimations: reduced), child: w!),
  home: Scaffold(body: Center(child: SizedBox(width: 360, child: child))),
);

void main() {
  Widget tall(Widget child, {bool reduced = false}) => host(SizedBox(height: 500, child: child), reduced: reduced);
  Widget list() => ListView(
    physics: const AlwaysScrollableScrollPhysics(),
    children: [const LargeTitle('Inbox'), for (var i = 0; i < 30; i++) SizedBox(height: 48, child: Text('row $i'))],
  );

  group('R15 collapsing title', () {
    double? opacity(WidgetTester t) {
      final f = find.byKey(const ValueKey('collapsed-title'));
      return f.evaluate().isEmpty ? null : t.widget<Opacity>(f).opacity;
    }

    testWidgets('fades in over the first 52 points of scroll', (tester) async {
      await tester.pumpWidget(tall(CollapsingTitle(title: 'Inbox', child: list())));
      expect(opacity(tester), isNull);
      final position = tester.state<ScrollableState>(find.byType(Scrollable)).position;
      position.jumpTo(26);
      await tester.pump();
      expect(opacity(tester), closeTo(.5, .01));
      position.jumpTo(200);
      await tester.pump();
      expect(opacity(tester), 1);
      position.jumpTo(0);
      await tester.pump();
      expect(opacity(tester), isNull);
    });

    testWidgets('snaps under Reduce Motion', (tester) async {
      await tester.pumpWidget(tall(CollapsingTitle(title: 'Inbox', child: list()), reduced: true));
      final position = tester.state<ScrollableState>(find.byType(Scrollable)).position;
      position.jumpTo(51);
      await tester.pump();
      expect(opacity(tester), isNull);
      position.jumpTo(52);
      await tester.pump();
      expect(opacity(tester), 1);
    });
  });

  group('R15 hexagon pull-to-refresh', () {
    final hex = find.byKey(const ValueKey('hex-refresh'));
    double drawn(WidgetTester t) => (t.widget<CustomPaint>(hex).painter! as HexagonPainter).progress;

    for (final reduced in [false, true]) {
      testWidgets('draws with the pull and lasts exactly as long as the request${reduced ? ' (Reduce Motion)' : ''}', (tester) async {
        final done = Completer<void>();
        var calls = 0;
        await tester.pumpWidget(tall(GubernRefresh(onRefresh: () {
          calls++;
          return done.future;
        }, child: list()), reduced: reduced));
        expect(hex, findsNothing);
        final drag = await tester.startGesture(tester.getCenter(find.text('row 2')));
        for (var i = 0; i < 4; i++) {
          await drag.moveBy(const Offset(0, 15));
          await tester.pump();
        }
        expect(drawn(tester), inExclusiveRange(0, 1));
        expect(calls, 0);
        for (var i = 0; i < 10; i++) {
          await drag.moveBy(const Offset(0, 40));
          await tester.pump();
        }
        expect(drawn(tester), 1);
        await drag.up();
        for (var i = 0; i < 5; i++) {
          await tester.pump(const Duration(milliseconds: 200));
        }
        expect(calls, 1);
        // Seconds later it is still there: only the request ends it.
        await tester.pump(const Duration(seconds: 5));
        expect(hex, findsOneWidget);
        expect(tester.hasRunningAnimations, !reduced);
        done.complete();
        for (var i = 0; i < 6; i++) {
          await tester.pump(const Duration(milliseconds: 300));
        }
        expect(hex, findsNothing);
        expect(tester.hasRunningAnimations, isFalse);
      });
    }
  });

  group('R15 intro handoff', () {
    Widget screen(Widget home, {bool reduced = false}) => MaterialApp(
      theme: buildTheme(Brightness.dark),
      builder: (c, w) => MediaQuery(data: MediaQuery.of(c).copyWith(disableAnimations: reduced), child: w!),
      home: home,
    );
    final flying = find.byKey(const ValueKey('flying-mark'));

    testWidgets('starts where the intro left the mark and lands in the header', (tester) async {
      await tester.pumpWidget(screen(const LaunchScreen()));
      for (var i = 0; i < 8; i++) {
        await tester.pump(const Duration(milliseconds: 400));
      }
      final intro = tester.getCenter(find.byType(GubernMark));
      await tester.pumpWidget(const SizedBox());

      await tester.pumpWidget(screen(OnboardingScreen(onDone: () {}, fromIntro: true)));
      await tester.pump();
      expect(flying, findsOneWidget);
      expect((tester.getCenter(flying) - intro).distance, lessThan(12), reason: 'the handoff jumps');
      for (var i = 0; i < 8; i++) {
        await tester.pump(const Duration(milliseconds: 300));
      }
      expect(flying, findsNothing);
      await tester.pumpWidget(const SizedBox());
    });

    testWidgets('no flight under Reduce Motion or on a later visit', (tester) async {
      await tester.pumpWidget(screen(OnboardingScreen(onDone: () {}, fromIntro: true), reduced: true));
      await tester.pump();
      expect(flying, findsNothing);
      await tester.pumpWidget(const SizedBox());
      await tester.pumpWidget(screen(OnboardingScreen(onDone: () {})));
      await tester.pump();
      expect(flying, findsNothing);
      await tester.pumpWidget(const SizedBox());
    });
  });

  test('spring curves start at 0, end at 1 and settle within a second', () {
    for (final s in [Motion.snap, Motion.glide, Motion.sheet, Motion.settle, Motion.gentle]) {
      expect(s.transform(0), 0);
      expect(s.transform(1), 1);
      expect(s.transform(.999), closeTo(1, .02));
      expect(s.duration.inMilliseconds, inInclusiveRange(150, 1000));
      // Nothing wobbles far: at most a small overshoot.
      for (var t = 0.0; t <= 1; t += .01) {
        expect(s.transform(t), lessThan(1.08));
      }
    }
  });

  // At rest the chevrons shimmer for ever, so these settle by time rather
  // than with pumpAndSettle.
  group('slide to approve', () {
    testWidgets('released early, it returns and nothing is confirmed', (tester) async {
      var confirmed = 0;
      await tester.pumpWidget(host(SlideToConfirm(label: 'Slide to approve', onConfirmed: () => confirmed++)));
      await tester.drag(find.byKey(const ValueKey('slide-thumb')), const Offset(150, 0));
      await tester.pump(const Duration(milliseconds: 100));
      await tester.pump(const Duration(seconds: 1));
      expect(confirmed, 0);
      expect(tester.getTopLeft(find.byKey(const ValueKey('slide-thumb'))).dx, closeTo(tester.getTopLeft(find.byType(SlideToConfirm)).dx + 5, 1.5));
    });

    testWidgets('slid to the end, it confirms once and holds while locked', (tester) async {
      var confirmed = 0;
      var locked = false;
      late StateSetter set;
      await tester.pumpWidget(host(StatefulBuilder(
        builder: (context, s) {
          set = s;
          return SlideToConfirm(label: 'Slide to approve', locked: locked, onConfirmed: () {
            confirmed++;
            s(() => locked = true);
          });
        },
      )));
      await tester.drag(find.byKey(const ValueKey('slide-thumb')), const Offset(400, 0));
      await tester.pump(const Duration(seconds: 1));
      expect(confirmed, 1);
      // Held at the end with a check while the prompt is up.
      expect(find.byIcon(LucideIcons.check), findsOneWidget);
      final right = tester.getTopRight(find.byType(SlideToConfirm)).dx;
      expect(tester.getTopRight(find.byKey(const ValueKey('slide-thumb'))).dx, closeTo(right - 5, 1.5));
      // It can't be dragged again while locked.
      await tester.drag(find.byKey(const ValueKey('slide-thumb')), const Offset(-200, 0));
      await tester.pump();
      expect(confirmed, 1);
      set(() => locked = false);
      await tester.pump(const Duration(milliseconds: 100));
      await tester.pump(const Duration(seconds: 1));
      expect(find.byIcon(LucideIcons.fingerprint), findsOneWidget);
    });

    testWidgets('a failed confirmation sends the thumb back', (tester) async {
      var fails = 0;
      var locked = false;
      late StateSetter set;
      await tester.pumpWidget(host(StatefulBuilder(
        builder: (context, s) {
          set = s;
          return SlideToConfirm(label: 'Slide to approve', locked: locked, failures: fails, onConfirmed: () => s(() => locked = true));
        },
      )));
      await tester.drag(find.byKey(const ValueKey('slide-thumb')), const Offset(400, 0));
      await tester.pump(const Duration(milliseconds: 300));
      set(() {
        locked = false;
        fails++;
      });
      await tester.pump(const Duration(milliseconds: 100));
      await tester.pump(const Duration(seconds: 1));
      expect(tester.getTopLeft(find.byKey(const ValueKey('slide-thumb'))).dx, closeTo(tester.getTopLeft(find.byType(SlideToConfirm)).dx + 5, 1.5));
    });

    testWidgets('works under Reduce Motion, and for screen readers as a button', (tester) async {
      var confirmed = 0;
      final handle = tester.ensureSemantics();
      await tester.pumpWidget(host(SlideToConfirm(label: 'Slide to approve', onConfirmed: () => confirmed++), reduced: true));
      await tester.drag(find.byKey(const ValueKey('slide-thumb')), const Offset(400, 0));
      await tester.pump(const Duration(seconds: 1));
      expect(confirmed, 1);
      await tester.pumpAndSettle();
      tester.semantics.tap(find.semantics.byLabel('Slide to approve'));
      await tester.pump(const Duration(seconds: 1));
      expect(confirmed, 2);
      await tester.pumpAndSettle();
      handle.dispose();
    });
  });

  testWidgets('countdown shows the time left, then "Expired"', (tester) async {
    await tester.pumpWidget(host(Countdown(DateTime.now().add(const Duration(minutes: 3, seconds: 5)))));
    await tester.pump(const Duration(milliseconds: 400));
    // Digits are separate so the one that changes can roll.
    expect(find.text('3'), findsOneWidget);
    expect(find.text(':'), findsOneWidget);
    await tester.pumpWidget(host(Countdown(DateTime.now().subtract(const Duration(seconds: 1)))));
    expect(find.text('Expired'), findsOneWidget);
  });

  testWidgets('tab bar: a tap selects, and the pill comes to rest under the tab', (tester) async {
    var index = 0;
    await tester.pumpWidget(MaterialApp(
      theme: buildTheme(Brightness.dark),
      home: StatefulBuilder(
        builder: (context, set) => Scaffold(
          bottomNavigationBar: GlassTabBar(
            index: index,
            onTap: (i) => set(() => index = i),
            tabs: const [GlassTab(LucideIcons.house, 'Home'), GlassTab(LucideIcons.messageSquare, 'Chats'), GlassTab(LucideIcons.inbox, 'Inbox', badge: 2), GlassTab(LucideIcons.activity, 'Operate')],
          ),
        ),
      ),
    ));
    // Icons only (owner's call, 2026-11-14): tap the Operate icon.
    final operate = find.byIcon(LucideIcons.activity);
    expect(find.text('Operate'), findsNothing);
    await tester.tap(operate);
    await tester.pumpAndSettle();
    expect(index, 3);
    final pill = find.byWidgetPredicate((w) => w is Container && w.constraints?.maxWidth == 64 && w.constraints?.maxHeight == 52);
    expect(tester.getCenter(pill).dx, closeTo(tester.getCenter(operate).dx, 1));
    expect(find.text('2'), findsOneWidget);
    // Icons only: each icon is centred in the bar, not at its top (owner's
    // finding on the OnePlus, 2026-11-14), and so is the pill under it.
    for (final icon in [LucideIcons.house, LucideIcons.messageSquare, LucideIcons.inbox, LucideIcons.activity]) {
      expect(tester.getCenter(find.byIcon(icon)).dy, closeTo(tester.getCenter(pill).dy, 1), reason: '$icon');
    }
  });

  testWidgets('segments report the tapped segment', (tester) async {
    int? got;
    await tester.pumpWidget(host(Segments(labels: const ['Approvals 3', 'Alerts', 'Activity'], index: 0, onChanged: (i) => got = i)));
    await tester.tap(find.text('Activity'));
    expect(got, 2);
  });

  group('intro', () {
    testWidgets('runs 2.4 seconds, then hands over', (tester) async {
      var done = 0;
      await tester.pumpWidget(MaterialApp(theme: buildTheme(Brightness.dark), home: LaunchScreen(onDone: () => done++)));
      await tester.pump(const Duration(milliseconds: 2300));
      expect(done, 0);
      await tester.pump(const Duration(milliseconds: 200));
      expect(done, 1);
    });

    testWidgets('a tap skips it', (tester) async {
      var done = 0;
      await tester.pumpWidget(MaterialApp(theme: buildTheme(Brightness.dark), home: LaunchScreen(onDone: () => done++)));
      await tester.pump(const Duration(milliseconds: 300));
      await tester.tapAt(const Offset(200, 300));
      expect(done, 1);
      await tester.pumpWidget(const SizedBox());
    });

    testWidgets('under Reduce Motion it is a 400 ms fade', (tester) async {
      var done = 0;
      await tester.pumpWidget(MaterialApp(
        theme: buildTheme(Brightness.dark),
        builder: (c, w) => MediaQuery(data: MediaQuery.of(c).copyWith(disableAnimations: true), child: w!),
        home: LaunchScreen(onDone: () => done++),
      ));
      await tester.pump(const Duration(milliseconds: 450));
      expect(done, 1);
    });
  });

  testWidgets('Reduce Motion stills the looping motion (everything settles)', (tester) async {
    await tester.pumpWidget(host(
      Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          const PulseDot(color: Colors.blue),
          const DotsPulse(color: Colors.blue),
          const ChevronShimmer(icon: LucideIcons.chevronRight, color: Colors.white),
          const Breathe(child: Icon(LucideIcons.clock)),
          FadeSlideIn.indexed(3, child: const Text('row')),
          const RiseIn(child: Text('bar')),
        ],
      ),
      reduced: true,
    ));
    // With any loop still running this would never settle.
    await tester.pumpAndSettle(const Duration(milliseconds: 50), EnginePhase.sendSemanticsUpdate, const Duration(seconds: 2));
    expect(find.text('row'), findsOneWidget);
    expect(find.text('bar'), findsOneWidget);
  });

  testWidgets('entrances end fully shown and in place', (tester) async {
    await tester.pumpWidget(host(Column(mainAxisSize: MainAxisSize.min, children: [for (var i = 0; i < 12; i++) FadeSlideIn.indexed(i, child: Text('row $i'))])));
    // The whole stagger is over well within half a second plus the spring.
    await tester.pump(const Duration(milliseconds: 300));
    await tester.pump(Motion.glide.duration);
    await tester.pump(const Duration(milliseconds: 50));
    for (final o in tester.widgetList<Opacity>(find.byType(Opacity))) {
      expect(o.opacity, 1);
    }
    expect(tester.hasRunningAnimations, isFalse);
  });

  // The approval burst: plays once, lets taps through, and removes itself.
  testWidgets('approval burst: plays, never blocks a tap, then reports done', (tester) async {
    var done = 0, taps = 0;
    await tester.pumpWidget(host(Stack(children: [
      Center(child: TextButton(onPressed: () => taps++, child: const Text('Done'))),
      Positioned.fill(child: ApprovalBurst(color: Colors.green, accents: const [Colors.blue], onDone: () => done++)),
    ])));
    await tester.pump(const Duration(milliseconds: 600));
    await tester.tap(find.text('Done'));
    expect(taps, 1, reason: 'the burst must not take taps');
    expect(done, 0);
    await tester.pumpAndSettle();
    expect(done, 1);
  });

  testWidgets('approval burst: under Reduce Motion it is short', (tester) async {
    var done = 0;
    await tester.pumpWidget(host(ApprovalBurst(color: Colors.green, accents: const [], onDone: () => done++), reduced: true));
    await tester.pump(const Duration(milliseconds: 750));
    expect(done, 1);
  });
}
