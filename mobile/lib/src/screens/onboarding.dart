import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:lucide_icons_flutter/lucide_icons.dart';

import '../ui/brand.dart';
import '../ui/kit.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';

/// The launch screen (Figma "Launch / Finished intro"): the mark drawing
/// itself, the name, and what Gubern is in four words.
class LaunchScreen extends StatelessWidget {
  const LaunchScreen({super.key});

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Scaffold(
      body: Ambient(
        child: Center(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            children: [
              const AnimatedGubernMark(size: 96),
              const SizedBox(height: 24),
              FadeSlideIn(delay: const Duration(milliseconds: 500), child: Text('Gubern', style: Type.title1.copyWith(color: g.text))),
              const SizedBox(height: 8),
              FadeSlideIn(
                delay: const Duration(milliseconds: 650),
                child: Text.rich(
                  TextSpan(
                    style: Type.callout.copyWith(color: g.secondary),
                    children: [const TextSpan(text: 'AI agents that '), TextSpan(text: 'ask first.', style: TextStyle(color: g.brandText))],
                  ),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

/// The header shared by onboarding and pairing: the mark and the name, with
/// an optional action on the right.
class BrandHeader extends StatelessWidget {
  const BrandHeader({super.key, this.trailing});
  final Widget? trailing;

  @override
  Widget build(BuildContext context) => SizedBox(
    height: 52,
    child: Row(
      children: [
        const GubernMark(size: 28),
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
  const OnboardingScreen({super.key, required this.onDone});
  final VoidCallback onDone;

  @override
  State<OnboardingScreen> createState() => _OnboardingScreenState();
}

class _OnboardingScreenState extends State<OnboardingScreen> {
  final _pages = PageController();
  int _page = 0;

  @override
  void dispose() {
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
    return Scaffold(
      body: Ambient(
        child: SafeArea(
          bottom: false,
          child: Padding(
            padding: const EdgeInsets.symmetric(horizontal: 16),
            child: Column(
              children: [
                BrandHeader(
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
                Text('Approving asks for Face ID or your PIN.', style: Type.captionStrong.copyWith(color: g.muted)),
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
      body: 'High-risk actions need a slide and your Face ID. Try it here; nothing runs.',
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
                          Expanded(child: Text("That's it. For real requests, Face ID or your PIN confirms next.", style: Type.callout.copyWith(color: g.text))),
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
                        Text('High risk: slide, then confirm with Face ID or PIN.', style: Type.captionStrong.copyWith(color: g.muted)),
                      ],
                    ),
            ),
          ),
        ],
      ),
    );
  }
}
