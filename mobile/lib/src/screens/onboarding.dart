import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:lucide_icons_flutter/lucide_icons.dart';

import '../lock.dart';
import '../ui/brand.dart';
import '../ui/kit.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';

/// How far above the screen's centre the intro's mark comes to rest: half
/// the height of what sits under it (the gap, the name and the promise).
const double kIntroMarkLift = 40;

/// The intro, first launch only (Figma "Launch"; brief 4.1): 2.4 seconds,
/// skippable by a tap. The light comes up, the mark draws itself and its
/// dot lands, the name arrives letter by letter, then the promise. Under
/// Reduce Motion the finished lockup simply fades in.
class LaunchScreen extends StatefulWidget {
  const LaunchScreen({super.key, this.onDone});

  /// Called when the intro ends or is skipped.
  final VoidCallback? onDone;

  @override
  State<LaunchScreen> createState() => _LaunchScreenState();
}

class _LaunchScreenState extends State<LaunchScreen> with SingleTickerProviderStateMixin {
  static const _total = 2400.0;
  late final AnimationController _c = AnimationController(vsync: this, duration: const Duration(milliseconds: 2400));
  bool _started = false, _landed = false, _reduced = false;

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (_started) return;
    _started = true;
    _reduced = reducedMotion(context);
    if (_reduced) _c.duration = const Duration(milliseconds: 400);
    _c.addListener(_onTick);
    _c.forward().whenComplete(() {
      if (mounted) widget.onDone?.call();
    });
  }

  void _onTick() {
    // A light tap exactly when the dot lands.
    if (!_landed && !_reduced && _c.value * _total >= 1100) {
      _landed = true;
      HapticFeedback.lightImpact();
    }
  }

  @override
  void dispose() {
    _c.dispose();
    super.dispose();
  }

  /// Progress of a beat running from [start] to [end] milliseconds.
  double _beat(double start, double end) => ((_c.value * _total - start) / (end - start)).clamp(0.0, 1.0);

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    const name = 'Gubern';
    return Scaffold(
      body: GestureDetector(
        behavior: HitTestBehavior.opaque,
        onTap: widget.onDone,
        child: AnimatedBuilder(
          animation: _c,
          builder: (context, _) {
            if (_reduced) {
              return Ambient(
                child: Opacity(
                  opacity: _c.value,
                  child: Center(child: _lockup(g, name, mark: 1, letters: 1, promise: 1, lift: 1, bloom: 0)),
                ),
              );
            }
            return Ambient(
              light: Motion.out.transform(_beat(0, 600)),
              child: Center(
                child: _lockup(
                  g,
                  name,
                  // Beat 2: the mark draws (350 to 1250 ms); its dot lands near 1100.
                  mark: Motion.inOut.transform(_beat(350, 1250)),
                  // Beat 3: the name, a letter every 40 ms.
                  letters: _beat(1150, 1750),
                  lift: Motion.settle.transform(_beat(1150, 1150 + Motion.settle.duration.inMilliseconds.toDouble())),
                  // Beat 4: the promise.
                  promise: Motion.out.transform(_beat(1750, 2110)),
                  bloom: _beat(1100, 1600),
                ),
              ),
            );
          },
        ),
      ),
    );
  }

  Widget _lockup(GubernColors g, String name, {required double mark, required double letters, required double promise, required double lift, required double bloom}) {
    return Semantics(
      label: 'Gubern. AI agents that ask first.',
      excludeSemantics: true,
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          // The mark starts a little low and moves up 24 as the name arrives.
          Transform.translate(
            offset: Offset(0, 24 * (1 - lift)),
            child: SizedBox.square(
              dimension: 96,
              child: Stack(
                clipBehavior: Clip.none,
                alignment: Alignment.center,
                children: [
                  if (bloom > 0 && bloom < 1)
                    // A soft brand bloom behind the mark as the dot lands.
                    OverflowBox(
                      maxWidth: 260,
                      maxHeight: 260,
                      child: Container(
                        width: 80 + 160 * Motion.out.transform(bloom),
                        height: 80 + 160 * Motion.out.transform(bloom),
                        decoration: BoxDecoration(
                          shape: BoxShape.circle,
                          gradient: RadialGradient(colors: [g.brand.withValues(alpha: .25 * (1 - bloom)), g.brand.withValues(alpha: 0)]),
                        ),
                      ),
                    ),
                  GubernMark(size: 96, progress: mark),
                ],
              ),
            ),
          ),
          const SizedBox(height: 24),
          Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              for (var i = 0; i < name.length; i++)
                Builder(
                  builder: (_) {
                    // Each letter takes 360 ms of the 600 ms beat, 40 ms apart.
                    final t = ((letters * 600 - i * 40) / 360).clamp(0.0, 1.0);
                    final v = Motion.glide.transform(t).clamp(0.0, 1.2);
                    return Opacity(
                      opacity: (t * 2).clamp(0, 1),
                      child: Transform.translate(offset: Offset(0, 10 * (1 - v)), child: Text(name[i], style: Type.title1.copyWith(color: g.text))),
                    );
                  },
                ),
            ],
          ),
          const SizedBox(height: 8),
          Opacity(
            opacity: promise,
            child: Text.rich(
              TextSpan(
                style: Type.callout.copyWith(color: g.secondary),
                children: [const TextSpan(text: 'AI agents that '), TextSpan(text: 'ask first.', style: TextStyle(color: g.brandText))],
              ),
            ),
          ),
        ],
      ),
    );
  }
}

/// The header shared by onboarding and pairing: the mark and the name, with
/// an optional action on the right.
class BrandHeader extends StatelessWidget {
  const BrandHeader({super.key, this.trailing, this.markKey, this.showMark = true});
  final Widget? trailing;

  /// Where the mark sits, and whether it is drawn yet (the intro handoff).
  final Key? markKey;
  final bool showMark;

  @override
  Widget build(BuildContext context) => SizedBox(
    height: 52,
    child: Row(
      children: [
        Opacity(key: markKey, opacity: showMark ? 1 : 0, child: const GubernMark(size: 28)),
        const SizedBox(width: 8),
        Text('Gubern', style: Type.title2.copyWith(color: context.g.text)),
        const Spacer(),
        ?trailing,
      ],
    ),
  );
}

/// Three onboarding pages (Figma "Onboarding 1–3"): what Gubern does, what
/// a request shows, and a practice approval where nothing runs.
class OnboardingScreen extends StatefulWidget {
  const OnboardingScreen({super.key, required this.onDone, this.fromIntro = false});
  final VoidCallback onDone;

  /// The intro just ended: its mark flies into the header (R15).
  final bool fromIntro;

  @override
  State<OnboardingScreen> createState() => _OnboardingScreenState();
}

class _OnboardingScreenState extends State<OnboardingScreen> with SingleTickerProviderStateMixin {
  final _pages = PageController();
  int _page = 0;

  final _root = GlobalKey(), _headerMark = GlobalKey();
  late final AnimationController _flight;
  bool _started = false, _flying = false;
  Rect? _from, _to;

  @override
  void initState() {
    super.initState();
    // Here, not lazily: dispose() must never be the first to create it.
    _flight = AnimationController(vsync: this, duration: Motion.glide.duration);
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (_started) return;
    _started = true;
    if (!widget.fromIntro || reducedMotion(context)) return;
    _flying = true;
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (!mounted) return;
      final root = _root.currentContext?.findRenderObject() as RenderBox?;
      final mark = _headerMark.currentContext?.findRenderObject() as RenderBox?;
      if (root == null || mark == null) return setState(() => _flying = false);
      setState(() {
        _from = Rect.fromCenter(center: root.size.center(Offset.zero) - const Offset(0, kIntroMarkLift), width: 96, height: 96);
        _to = mark.localToGlobal(Offset.zero, ancestor: root) & mark.size;
      });
      _flight.forward().whenComplete(() {
        if (mounted) setState(() => _flying = false);
      });
    });
  }

  @override
  void dispose() {
    _flight.dispose();
    _pages.dispose();
    super.dispose();
  }

  void _next() {
    HapticFeedback.selectionClick();
    if (_page == 2) return widget.onDone();
    _pages.nextPage(duration: Motion.slow, curve: Motion.curve);
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final bottom = MediaQuery.paddingOf(context).bottom;
    final screen = Scaffold(
      body: Ambient(
        child: SafeArea(
          bottom: false,
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 16),
            child: Column(
              children: [
                BrandHeader(
                  markKey: _headerMark,
                  showMark: !_flying,
                  trailing: TextButton(
                    onPressed: widget.onDone,
                    style: TextButton.styleFrom(padding: EdgeInsets.zero, minimumSize: const Size(44, 44)),
                    child: Text('Skip', style: Type.body.copyWith(color: g.brandText)),
                  ),
                ),
                Expanded(
                  child: PageView(
                    controller: _pages,
                    onPageChanged: (p) => setState(() => _page = p),
                    children: const [_YouDecide(), _ExactRequests(), _PracticeApproval()],
                  ),
                ),
                Semantics(
                  label: 'Page ${_page + 1} of 3',
                  child: Row(
                    mainAxisAlignment: MainAxisAlignment.center,
                    children: [
                      for (var i = 0; i < 3; i++)
                        AnimatedContainer(
                          duration: Motion.base,
                          margin: const EdgeInsets.symmetric(horizontal: 3),
                          width: i == _page ? 20 : 6,
                          height: 6,
                          decoration: BoxDecoration(color: i == _page ? g.brand : g.surface3, borderRadius: BorderRadius.circular(Radii.pill)),
                        ),
                    ],
                  ),
                ),
                const SizedBox(height: 32),
                FilledButton(onPressed: _next, child: Text(_page == 2 ? 'Pair with your server' : 'Continue')),
                SizedBox(height: bottom > 0 ? bottom + 8 : 24),
              ],
            ),
          ),
        ),
      ),
    );
    return Stack(
      key: _root,
      textDirection: TextDirection.ltr,
      children: [
        screen,
        if (_flying && _from != null)
          AnimatedBuilder(
            animation: _flight,
            builder: (context, _) {
              final r = Rect.lerp(_from, _to, Motion.glide.transform(_flight.value).clamp(0.0, 1.0))!;
              return Positioned.fromRect(
                key: const ValueKey('flying-mark'),
                rect: r,
                child: IgnorePointer(child: ExcludeSemantics(child: GubernMark(size: r.width))),
              );
            },
          ),
      ],
    );
  }
}

class _PageBody extends StatelessWidget {
  const _PageBody({required this.demo, required this.title, required this.body});
  final Widget demo;
  final String title, body;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return SingleChildScrollView(
      padding: const EdgeInsets.only(top: 16),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          FadeSlideIn(child: demo),
          const SizedBox(height: 40),
          FadeSlideIn(delay: const Duration(milliseconds: 80), child: Text(title, style: Type.title1.copyWith(color: g.text))),
          const SizedBox(height: 16),
          FadeSlideIn(delay: const Duration(milliseconds: 140), child: Text(body, style: Type.body.copyWith(color: g.secondary))),
        ],
      ),
    );
  }
}

class _Card extends StatelessWidget {
  const _Card({required this.child, this.border, this.color});
  final Widget child;
  final Color? border, color;

  @override
  Widget build(BuildContext context) => Container(
    width: double.infinity,
    padding: const EdgeInsets.all(16),
    decoration: BoxDecoration(
      color: color ?? context.g.surface,
      borderRadius: BorderRadius.circular(Radii.lg),
      border: Border.all(color: border ?? context.g.border),
    ),
    child: child,
  );
}

class _YouDecide extends StatelessWidget {
  const _YouDecide();

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return _PageBody(
      title: 'Your agents work. You decide.',
      body: 'Gubern runs AI agents on your own server. They can read, write and run things, but anything risky waits for you.',
      demo: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text('Example chat · planned work', style: Type.caption.copyWith(color: g.muted)),
          const SizedBox(height: 8),
          _Card(
            child: Column(
              children: [
                Row(
                  children: [
                    Icon(LucideIcons.fileText, size: 16, color: g.secondary),
                    const SizedBox(width: 6),
                    Expanded(child: Text('Used tools for 3 steps', style: Type.calloutStrong.copyWith(color: g.text))),
                    Icon(LucideIcons.chevronDown, size: 16, color: g.muted),
                  ],
                ),
                for (final s in const ['Read gubern.cue', 'Checked git status (clean)', 'Planned the change'])
                  SizedBox(
                    height: 44,
                    child: Row(
                      children: [
                        Icon(LucideIcons.check, size: 16, color: g.muted),
                        const SizedBox(width: 8),
                        Text(s, style: Type.callout.copyWith(color: g.secondary)),
                      ],
                    ),
                  ),
              ],
            ),
          ),
          const SizedBox(height: 12),
          _Card(
            border: g.warn.withValues(alpha: .35),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(children: [const RiskBadge('MEDIUM RISK'), const Spacer(), Text('Awaiting your decision', style: Type.caption.copyWith(color: g.warnText))]),
                const SizedBox(height: 16),
                MixedText('Edit `gubern.cue`', style: Type.body.copyWith(color: g.text), codeDelta: 0),
                const SizedBox(height: 8),
                Row(
                  children: [
                    Expanded(child: Text('edit_file', style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: g.muted))),
                    Container(
                      height: 34,
                      padding: const EdgeInsets.symmetric(horizontal: 12),
                      alignment: Alignment.center,
                      decoration: BoxDecoration(color: g.brand, borderRadius: BorderRadius.circular(Radii.md)),
                      child: Text('Review', style: Type.calloutStrong.copyWith(color: Colors.white)),
                    ),
                  ],
                ),
              ],
            ),
          ),
        ],
      ),
    );
  }
}

class _ExactRequests extends StatefulWidget {
  const _ExactRequests();
  @override
  State<_ExactRequests> createState() => _ExactRequestsState();
}

class _ExactRequestsState extends State<_ExactRequests> {
  String _risk = 'MEDIUM RISK';

  void _practice(String what) {
    HapticFeedback.selectionClick();
    ScaffoldMessenger.of(context)
      ..hideCurrentSnackBar()
      ..showSnackBar(SnackBar(content: Text('$what. Practice only: nothing ran.'), duration: const Duration(seconds: 2)));
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final rc = g.risk(_risk);
    return _PageBody(
      title: 'See exactly what will run.',
      body: 'Every request shows the exact command or file, where it runs and how risky it is. Nothing vague.',
      demo: Column(
        children: [
          _Card(
            border: rc.withValues(alpha: .35),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(children: [RiskBadge(_risk), const Spacer(), Text('Practice · nothing runs', style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted))]),
                const SizedBox(height: 12),
                Text('WHAT WILL RUN', style: Type.overline.copyWith(color: g.muted)),
                const SizedBox(height: 10),
                const CodeBlock('make deploy --env staging', prompt: true),
                const SizedBox(height: 12),
                Row(
                  children: [
                    Text('Where', style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted)),
                    const Spacer(),
                    Text('~/projects/app · staging', style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: g.secondary)),
                  ],
                ),
              ],
            ),
          ),
          const SizedBox(height: 12),
          Row(
            mainAxisAlignment: MainAxisAlignment.center,
            children: [
              for (final r in const ['LOW RISK', 'MEDIUM RISK', 'HIGH RISK'])
                GestureDetector(
                  onTap: () => setState(() => _risk = r),
                  child: AnimatedContainer(
                    duration: Motion.fast,
                    margin: const EdgeInsets.symmetric(horizontal: 4),
                    padding: const EdgeInsets.all(4),
                    decoration: BoxDecoration(
                      borderRadius: BorderRadius.circular(Radii.code),
                      border: Border.all(color: r == _risk ? g.glassStroke : Colors.transparent),
                      color: r == _risk ? g.surface : Colors.transparent,
                    ),
                    child: RiskBadge(r, large: false),
                  ),
                ),
            ],
          ),
          const SizedBox(height: 12),
          Glass(
            decision: true,
            padding: const EdgeInsets.all(12),
            child: Column(
              children: [
                Row(
                  children: [
                    Expanded(child: OutlinedButton(onPressed: () => _practice('Rejected'), child: const Text('Reject'))),
                    const SizedBox(width: 8),
                    Expanded(
                      child: FilledButton(
                        style: FilledButton.styleFrom(minimumSize: const Size.fromHeight(48), shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(Radii.md))),
                        onPressed: () => _practice('Approved'),
                        child: const Text('Approve'),
                      ),
                    ),
                  ],
                ),
                const SizedBox(height: 8),
                Text('Approving asks for your $unlockOrPin.', style: Type.captionStrong.copyWith(color: g.muted)),
              ],
            ),
          ),
        ],
      ),
    );
  }
}

class _PracticeApproval extends StatefulWidget {
  const _PracticeApproval();
  @override
  State<_PracticeApproval> createState() => _PracticeApprovalState();
}

class _PracticeApprovalState extends State<_PracticeApproval> {
  bool _done = false;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return _PageBody(
      title: 'Try it: slide to approve.',
      body: 'High-risk actions need a slide and your $unlockName. Try it here; nothing runs.',
      demo: Column(
        children: [
          _Card(
            color: g.critical.withValues(alpha: .10),
            border: g.critical.withValues(alpha: .35),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(children: [const RiskBadge('HIGH RISK'), const Spacer(), Text('Practice · nothing runs', style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted))]),
                const SizedBox(height: 12),
                const CodeBlock('make deploy --env staging', prompt: true),
              ],
            ),
          ),
          const SizedBox(height: 12),
          Glass(
            decision: true,
            edge: g.critical.withValues(alpha: .35),
            padding: const EdgeInsets.all(12),
            child: AnimatedSwitcher(
              duration: Motion.base,
              child: _done
                  ? Container(
                      key: const ValueKey('done'),
                      padding: const EdgeInsets.all(12),
                      decoration: BoxDecoration(color: g.ok.withValues(alpha: .14), borderRadius: BorderRadius.circular(Radii.md)),
                      child: Row(
                        children: [
                          AnimatedCheck(color: g.ok, size: 28),
                          const SizedBox(width: 12),
                          Expanded(child: Text("That's it. For real requests, your $unlockOrPin confirms next.", style: Type.callout.copyWith(color: g.text))),
                        ],
                      ),
                    )
                  : Column(
                      key: const ValueKey('try'),
                      children: [
                        SlideToConfirm(label: 'Slide to approve', color: g.critical, onConfirmed: () => setState(() => _done = true)),
                        const SizedBox(height: 8),
                        OutlinedButton(onPressed: () {}, child: const Text('Reject')),
                        const SizedBox(height: 8),
                        Text('High risk: slide, then confirm with your $unlockName.', style: Type.captionStrong.copyWith(color: g.muted)),
                      ],
                    ),
            ),
          ),
        ],
      ),
    );
  }
}
