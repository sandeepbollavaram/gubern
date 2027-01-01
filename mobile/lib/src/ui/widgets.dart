import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/material.dart';
import 'package:flutter/physics.dart';
import 'package:flutter/semantics.dart';
import 'package:flutter/services.dart';
import 'package:lucide_icons_flutter/lucide_icons.dart';

import 'motion.dart';
import 'theme.dart';

export 'motion.dart';

bool reducedMotion(BuildContext context) => MediaQuery.maybeOf(context)?.disableAnimations ?? false;

// ---------------------------------------------------------------------------
// Risk and status: colour, icon and a word together (never colour alone)
// ---------------------------------------------------------------------------

IconData riskIcon(String risk) {
  final r = risk.toUpperCase();
  if (r.startsWith('CRITICAL')) return LucideIcons.octagonAlert;
  if (r.startsWith('HIGH')) return LucideIcons.triangleAlert;
  if (r.startsWith('MEDIUM')) return LucideIcons.circleAlert;
  return LucideIcons.shieldCheck;
}

String riskLabel(String risk) {
  final r = risk.toUpperCase();
  if (r.startsWith('CRITICAL')) return 'Critical';
  if (r.startsWith('HIGH')) return 'High risk';
  if (r.startsWith('MEDIUM')) return 'Medium risk';
  if (r.isEmpty) return 'Unrated';
  return 'Low risk';
}

/// A chip: tinted fill (14%), a 35% stroke, icon and word (Risk chip).
class Pill extends StatelessWidget {
  const Pill({super.key, required this.label, required this.color, this.icon, this.large = false, this.textColor, this.height});
  final String label;
  final Color color;
  final IconData? icon;
  final bool large;
  final Color? textColor;
  final double? height;

  @override
  Widget build(BuildContext context) => Container(
    height: height ?? (large ? 24 : 20),
    padding: const EdgeInsets.symmetric(horizontal: 10),
    decoration: BoxDecoration(
      color: color.withValues(alpha: .14),
      borderRadius: BorderRadius.circular(Radii.pill),
      border: Border.all(color: color.withValues(alpha: .35)),
    ),
    child: Row(
      mainAxisSize: MainAxisSize.min,
      children: [
        if (icon != null) ...[Icon(icon, size: 14, color: textColor ?? color), const SizedBox(width: 6)],
        Text(label, style: Type.captionStrong.copyWith(color: textColor ?? color)),
      ],
    ),
  );
}

class RiskBadge extends StatelessWidget {
  const RiskBadge(this.risk, {super.key, this.large = true});
  final String risk;
  final bool large;

  @override
  Widget build(BuildContext context) =>
      Pill(label: riskLabel(risk), color: context.g.risk(risk), textColor: context.g.riskText(risk), icon: riskIcon(risk), large: large);
}

/// Time left until [until], ticking every second. The digit that changes
/// rolls; in the last two minutes it turns amber and the clock breathes;
/// at zero it reads "Expired". With [ring], the clock sits in a ring, and
/// with [total] too the ring empties in real time (the one linear motion).
class Countdown extends StatefulWidget {
  const Countdown(this.until, {super.key, this.style, this.ring, this.total});
  final DateTime until;
  final TextStyle? style;

  /// Draws the clock in a ring of this colour (the review screen).
  final Color? ring;

  /// The whole window, so the ring can show how much is left.
  final Duration? total;

  @override
  State<Countdown> createState() => _CountdownState();
}

class _CountdownState extends State<Countdown> {
  Timer? _t;

  @override
  void initState() {
    super.initState();
    _t = Timer.periodic(const Duration(seconds: 1), (_) {
      if (mounted) setState(() {});
    });
  }

  @override
  void dispose() {
    _t?.cancel();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final left = widget.until.difference(DateTime.now());
    final g = context.g;
    final base = (widget.style ?? Type.codeSmall).copyWith(fontFamily: monoFamily, fontFeatures: const [FontFeature.tabularFigures()]);
    if (left.isNegative) return Text('Expired', style: Type.captionStrong.copyWith(color: g.critical));
    final m = left.inMinutes, s = left.inSeconds % 60;
    final urgent = left.inSeconds < 120;
    final total = widget.total;
    final frac = total == null || total.inMilliseconds <= 0 ? null : (left.inMilliseconds / total.inMilliseconds).clamp(0.0, 1.0);
    return Semantics(
      label: '$m minutes $s seconds left to decide',
      excludeSemantics: true,
      // The colour change to amber is a slow cross-fade.
      child: TweenAnimationBuilder<Color?>(
        tween: ColorTween(end: urgent ? g.warnText : g.secondary),
        duration: Motion.slow,
        builder: (context, color, _) {
          final c = color ?? g.secondary;
          final clock = Breathe(active: urgent, child: Icon(LucideIcons.clock, size: 14, color: c));
          return Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              if (widget.ring != null)
                SizedBox.square(dimension: 20, child: CustomPaint(painter: _RingPainter(widget.ring!, frac), child: Center(child: clock)))
              else
                clock,
              const SizedBox(width: 6),
              RollingText('$m:${s.toString().padLeft(2, '0')}', style: base.copyWith(color: c)),
            ],
          );
        },
      ),
    );
  }
}

class _RingPainter extends CustomPainter {
  _RingPainter(this.color, this.fraction);
  final Color color;
  final double? fraction;

  @override
  void paint(Canvas canvas, Size size) {
    final r = Rect.fromCircle(center: size.center(Offset.zero), radius: size.width / 2 - .5);
    final track = Paint()
      ..style = PaintingStyle.stroke
      ..strokeWidth = 1
      ..color = color.withValues(alpha: fraction == null ? .35 : .18);
    canvas.drawArc(r, 0, 2 * math.pi, false, track);
    final f = fraction;
    if (f != null) {
      canvas.drawArc(
        r,
        -math.pi / 2,
        2 * math.pi * f,
        false,
        Paint()
          ..style = PaintingStyle.stroke
          ..strokeWidth = 1.5
          ..strokeCap = StrokeCap.round
          ..color = color.withValues(alpha: .7),
      );
    }
  }

  @override
  bool shouldRepaint(_RingPainter old) => old.color != color || old.fraction != fraction;
}

/// A status dot; a calm ring pulses out while live.
class LiveDot extends StatefulWidget {
  const LiveDot({super.key, required this.color, this.live = true, this.size = 8});
  final Color color;
  final bool live;
  final double size;

  @override
  State<LiveDot> createState() => _LiveDotState();
}

class _LiveDotState extends State<LiveDot> with SingleTickerProviderStateMixin {
  late final AnimationController _c = AnimationController(vsync: this, duration: const Duration(milliseconds: 1800));

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    _sync();
  }

  @override
  void didUpdateWidget(LiveDot old) {
    super.didUpdateWidget(old);
    _sync();
  }

  void _sync() {
    if (!widget.live || reducedMotion(context)) {
      _c.stop();
    } else if (!_c.isAnimating) {
      _c.repeat();
    }
  }

  @override
  void dispose() {
    _c.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final s = widget.size;
    return SizedBox.square(
      dimension: s * 2.4,
      child: AnimatedBuilder(
        animation: _c,
        builder: (_, _) => Stack(
          alignment: Alignment.center,
          children: [
            if (widget.live && _c.isAnimating)
              Container(
                width: s + s * 1.4 * _c.value,
                height: s + s * 1.4 * _c.value,
                decoration: BoxDecoration(shape: BoxShape.circle, color: widget.color.withValues(alpha: .4 * (1 - _c.value))),
              ),
            Container(width: s, height: s, decoration: BoxDecoration(shape: BoxShape.circle, color: widget.color)),
          ],
        ),
      ),
    );
  }
}

// ---------------------------------------------------------------------------
// Surfaces
// ---------------------------------------------------------------------------

/// A card: surface/1, a 6% hairline, radius 18.
class Panel extends StatelessWidget {
  const Panel({super.key, required this.child, this.padding = const EdgeInsets.all(16), this.onTap, this.borderColor, this.color, this.radius = Radii.lg});
  final Widget child;
  final EdgeInsets padding;
  final double radius;
  final VoidCallback? onTap;
  final Color? borderColor, color;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final shape = RoundedRectangleBorder(borderRadius: BorderRadius.circular(radius), side: BorderSide(color: borderColor ?? g.border));
    return Material(
      color: color ?? g.surface,
      shape: shape,
      clipBehavior: Clip.antiAlias,
      child: onTap == null ? Padding(padding: padding, child: child) : InkWell(onTap: onTap, child: Padding(padding: padding, child: child)),
    );
  }
}

/// A section heading: an overline and, optionally, a count.
class SectionLabel extends StatelessWidget {
  const SectionLabel(this.text, {super.key, this.trailing, this.count, this.gap = 10});
  final String text;
  final Widget? trailing;
  final int? count;
  final double gap;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Padding(
      padding: EdgeInsets.only(bottom: gap),
      child: SizedBox(
        height: 18,
        child: Row(
          children: [
            Expanded(child: Semantics(header: true, child: Text(text.toUpperCase(), style: Type.overline.copyWith(color: g.muted)))),
            if (count != null) CountChip(count!),
            ?trailing,
          ],
        ),
      ),
    );
  }
}

/// A small count in a raised square (section headings).
class CountChip extends StatelessWidget {
  const CountChip(this.count, {super.key});
  final int count;

  @override
  Widget build(BuildContext context) => Container(
    height: 20,
    constraints: const BoxConstraints(minWidth: 22),
    padding: const EdgeInsets.symmetric(horizontal: 6),
    alignment: Alignment.center,
    decoration: BoxDecoration(color: context.g.surface3, borderRadius: BorderRadius.circular(Radii.xs)),
    child: Text('$count', style: Type.codeSmall.copyWith(color: context.g.secondary)),
  );
}

/// A section: an overline heading (with an optional trailing note) above a
/// card.
class Section extends StatelessWidget {
  const Section({super.key, required this.title, required this.child, this.icon, this.trailing, this.padding = const EdgeInsets.all(16)});
  final String title;
  final Widget child;
  final IconData? icon;
  final Widget? trailing;
  final EdgeInsets padding;

  @override
  Widget build(BuildContext context) => Column(
    crossAxisAlignment: CrossAxisAlignment.stretch,
    children: [
      SectionLabel(title, trailing: trailing == null ? null : DefaultTextStyle.merge(style: Type.caption.copyWith(color: context.g.muted), child: trailing!)),
      Panel(padding: padding, child: child),
    ],
  );
}

/// Command or preview text in a mono block (surface/2, radius 12) with a
/// copy button whose icon becomes a check for a moment. Commands get light
/// highlighting: the program in semibold, flags in brand.
class CodeBlock extends StatefulWidget {
  const CodeBlock(this.text, {super.key, this.prompt = false, this.maxLines});
  final String text;
  final bool prompt;
  final int? maxLines;

  @override
  State<CodeBlock> createState() => _CodeBlockState();
}

class _CodeBlockState extends State<CodeBlock> {
  bool _copied = false;
  Timer? _t;

  @override
  void dispose() {
    _t?.cancel();
    super.dispose();
  }

  void _copy() {
    Clipboard.setData(ClipboardData(text: widget.text));
    HapticFeedback.lightImpact();
    SemanticsService.sendAnnouncement(View.of(context), 'Copied', Directionality.of(context));
    setState(() => _copied = true);
    _t?.cancel();
    _t = Timer(const Duration(milliseconds: 1400), () {
      if (mounted) setState(() => _copied = false);
    });
  }

  List<TextSpan> _spans(GubernColors g) {
    if (!widget.prompt) return [TextSpan(text: widget.text)];
    final out = <TextSpan>[TextSpan(text: r'$ ', style: TextStyle(color: g.muted))];
    var first = true;
    for (final m in RegExp(r'\s+|\S+').allMatches(widget.text)) {
      final p = m[0]!;
      if (p.trim().isEmpty) {
        out.add(TextSpan(text: p));
      } else if (first) {
        out.add(TextSpan(text: p, style: const TextStyle(fontWeight: FontWeight.w600)));
        first = false;
      } else if (p.startsWith('-')) {
        out.add(TextSpan(text: p, style: TextStyle(color: g.brandText)));
      } else {
        out.add(TextSpan(text: p));
      }
    }
    return out;
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final maxLines = widget.maxLines;
    return Container(
      width: double.infinity,
      decoration: BoxDecoration(color: g.surfaceHigh, borderRadius: BorderRadius.circular(Radii.code)),
      child: Stack(
        children: [
          Padding(
            padding: const EdgeInsets.fromLTRB(14, 14, 44, 14),
            child: ConstrainedBox(
              // Long output scrolls inside the block instead of reserving space.
              constraints: BoxConstraints(maxHeight: maxLines == null ? double.infinity : maxLines * 21),
              child: SingleChildScrollView(
                child: SelectableText.rich(TextSpan(style: Type.code.copyWith(color: g.text), children: _spans(g))),
              ),
            ),
          ),
          Positioned(
            right: 0,
            top: 0,
            child: SizedBox.square(
              dimension: 44,
              child: IconButton(
                tooltip: _copied ? 'Copied' : 'Copy',
                onPressed: _copy,
                icon: AnimatedSwitcher(
                  duration: Motion.snap.duration,
                  switchInCurve: Motion.snap,
                  transitionBuilder: (child, a) => ScaleTransition(scale: a, child: FadeTransition(opacity: a, child: child)),
                  child: Icon(_copied ? LucideIcons.check : LucideIcons.copy, key: ValueKey(_copied), size: 16, color: _copied ? g.ok : g.muted),
                ),
              ),
            ),
          ),
        ],
      ),
    );
  }
}

/// A labelled detail row.
class InfoRow extends StatelessWidget {
  const InfoRow(this.icon, this.label, this.value, {super.key, this.monoValue = false, this.valueColor});
  final IconData icon;
  final String label, value;
  final bool monoValue;
  final Color? valueColor;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Padding(
      padding: const EdgeInsets.symmetric(vertical: 7),
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Icon(icon, size: 17, color: g.muted),
          const SizedBox(width: 12),
          SizedBox(width: 96, child: Text(label, style: TextStyle(color: g.muted, fontSize: 14))),
          Expanded(
            child: Text(
              value,
              style: monoValue ? mono(context, size: 13, color: valueColor) : TextStyle(color: valueColor ?? g.text, fontSize: 14, height: 1.4),
            ),
          ),
        ],
      ),
    );
  }
}

/// A notice (error, warning, success): tinted, with an icon and words.
class Notice extends StatelessWidget {
  const Notice({super.key, required this.text, required this.color, required this.icon, this.action});
  final String text;
  final Color color;
  final IconData icon;
  final Widget? action;

  @override
  Widget build(BuildContext context) => Container(
    width: double.infinity,
    padding: const EdgeInsets.fromLTRB(12, 12, 12, 12),
    decoration: BoxDecoration(
      color: color.withValues(alpha: .08),
      borderRadius: BorderRadius.circular(8),
      border: Border.all(color: color.withValues(alpha: .35)),
    ),
    child: Row(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Icon(icon, color: color, size: 18),
        const SizedBox(width: 10),
        Expanded(child: Text(text, style: TextStyle(color: context.g.text, height: 1.45, fontSize: 14))),
        ?action,
      ],
    ),
  );
}

/// A centred empty state: an icon in a quiet square, a title and a line.
class EmptyState extends StatelessWidget {
  const EmptyState({super.key, required this.icon, required this.title, required this.body, this.action, this.color});
  final IconData icon;
  final String title, body;
  final Widget? action;
  final Color? color;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Padding(
      padding: const EdgeInsets.symmetric(horizontal: 32, vertical: 40),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          PopIn(
            child: Container(
              width: 56,
              height: 56,
              decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(14), border: Border.all(color: g.border)),
              child: Icon(icon, color: color ?? g.muted, size: 26),
            ),
          ),
          const SizedBox(height: 16),
          Text(title, style: Theme.of(context).textTheme.titleMedium, textAlign: TextAlign.center),
          const SizedBox(height: 6),
          Text(body, textAlign: TextAlign.center, style: TextStyle(color: g.muted, height: 1.5, fontSize: 14)),
          if (action != null) ...[const SizedBox(height: 18), action!],
        ],
      ),
    );
  }
}

/// A primary button with a busy state.
class PrimaryButton extends StatelessWidget {
  const PrimaryButton({super.key, required this.label, required this.onPressed, this.icon, this.busy = false, this.color});
  final String label;
  final VoidCallback? onPressed;
  final IconData? icon;
  final bool busy;
  final Color? color;

  @override
  Widget build(BuildContext context) {
    final style = color == null ? null : FilledButton.styleFrom(backgroundColor: color);
    final child = AnimatedSwitcher(
      duration: Motion.fast,
      child: busy
          ? const SizedBox(key: ValueKey('busy'), height: 20, child: Center(child: DotsPulse(color: Colors.white)))
          : Row(
              key: const ValueKey('label'),
              mainAxisSize: MainAxisSize.min,
              children: [
                if (icon != null) ...[Icon(icon, size: 19), const SizedBox(width: 8)],
                Text(label),
              ],
            ),
    );
    return Semantics(
      button: true,
      label: busy ? '$label, working' : null,
      child: FilledButton(style: style, onPressed: busy ? null : onPressed, child: child),
    );
  }
}

// ---------------------------------------------------------------------------
// Motion
// ---------------------------------------------------------------------------

/// Fades and rises a child into place after [delay] on the glide spring:
/// list and section entrances. Under Reduce Motion it only cross-fades.
class FadeSlideIn extends StatefulWidget {
  const FadeSlideIn({super.key, required this.child, this.delay = Duration.zero, this.offset = 8});
  final Widget child;
  final Duration delay;
  final double offset;

  /// The nth item of a list: 28 ms apart, and from the 8th on they arrive
  /// together, so a long list never takes long to build.
  factory FadeSlideIn.indexed(int i, {Key? key, required Widget child}) =>
      FadeSlideIn(key: key, delay: const Duration(milliseconds: 40) + Motion.stagger * math.min(i, Motion.maxStagger - 1), child: child);

  @override
  State<FadeSlideIn> createState() => _FadeSlideInState();
}

class _FadeSlideInState extends State<FadeSlideIn> with SingleTickerProviderStateMixin {
  late final AnimationController _c = AnimationController(vsync: this, duration: Motion.glide.duration);
  Timer? _t;
  bool _started = false;
  bool _reduced = false;

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (_started) return;
    _started = true;
    _reduced = reducedMotion(context);
    if (_reduced) _c.duration = Motion.reduced;
    if (widget.delay == Duration.zero) {
      _c.forward();
    } else {
      _t = Timer(widget.delay, () {
        if (mounted) _c.forward();
      });
    }
  }

  @override
  void dispose() {
    _t?.cancel();
    _c.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => AnimatedBuilder(
    animation: _c,
    builder: (_, child) {
      if (_reduced) return Opacity(opacity: _c.value, child: child);
      final v = Motion.glide.transform(_c.value);
      return Opacity(
        opacity: (_c.value * 2.5).clamp(0, 1),
        child: Transform.translate(offset: Offset(0, widget.offset * (1 - v)), child: child),
      );
    },
    child: widget.child,
  );
}

/// Scales a child in with a small overshoot.
class PopIn extends StatelessWidget {
  const PopIn({super.key, required this.child, this.duration = const Duration(milliseconds: 420)});
  final Widget child;
  final Duration duration;

  @override
  Widget build(BuildContext context) {
    if (reducedMotion(context)) return child;
    return TweenAnimationBuilder<double>(
      tween: Tween(begin: 0, end: 1),
      duration: duration,
      curve: Curves.easeOutBack,
      builder: (_, v, c) => Opacity(opacity: v.clamp(0, 1), child: Transform.scale(scale: .7 + .3 * v, child: c)),
      child: child,
    );
  }
}

/// A shimmering placeholder block while data loads.
class Skeleton extends StatefulWidget {
  const Skeleton({super.key, this.height = 14, this.width, this.radius = 6});
  final double height;
  final double? width;
  final double radius;

  @override
  State<Skeleton> createState() => _SkeletonState();
}

class _SkeletonState extends State<Skeleton> with SingleTickerProviderStateMixin {
  late final AnimationController _c = AnimationController(vsync: this, duration: const Duration(milliseconds: 1400));

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (reducedMotion(context)) {
      _c.stop();
    } else if (!_c.isAnimating) {
      _c.repeat();
    }
  }

  @override
  void dispose() {
    _c.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return AnimatedBuilder(
      animation: _c,
      builder: (_, _) {
        // A flat pulse between two neutrals: no gradient sweep.
        final t = .5 - .5 * math.cos(_c.value * 2 * math.pi);
        return Container(
          height: widget.height,
          width: widget.width,
          decoration: BoxDecoration(color: Color.lerp(g.surfaceHigh, g.border, t * .7), borderRadius: BorderRadius.circular(widget.radius)),
        );
      },
    );
  }
}

/// A list of skeleton rows shaped like cards.
class SkeletonList extends StatelessWidget {
  const SkeletonList({super.key, this.count = 4});
  final int count;

  @override
  Widget build(BuildContext context) => Column(
    children: [
      for (var i = 0; i < count; i++)
        Padding(
          padding: const EdgeInsets.only(bottom: 10),
          child: Panel(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                const Skeleton(width: 90, height: 12),
                const SizedBox(height: 12),
                Skeleton(width: 180.0 + 30 * (i % 3), height: 14),
                const SizedBox(height: 8),
                const Skeleton(width: 120, height: 12),
              ],
            ),
          ),
        ),
    ],
  );
}

/// Three dots that rise in turn: the agent is thinking.
class TypingDots extends StatefulWidget {
  const TypingDots({super.key, this.color});
  final Color? color;

  @override
  State<TypingDots> createState() => _TypingDotsState();
}

class _TypingDotsState extends State<TypingDots> with SingleTickerProviderStateMixin {
  late final AnimationController _c = AnimationController(vsync: this, duration: const Duration(milliseconds: 1100));

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (reducedMotion(context)) {
      _c.stop();
    } else if (!_c.isAnimating) {
      _c.repeat();
    }
  }

  @override
  void dispose() {
    _c.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final c = widget.color ?? context.g.aiText;
    return Semantics(
      label: 'Working',
      child: AnimatedBuilder(
        animation: _c,
        builder: (_, _) => Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            for (var i = 0; i < 3; i++)
              Builder(
                builder: (_) {
                  final t = ((_c.value - i * .15) % 1.0);
                  final lift = t < .4 ? math.sin(t / .4 * math.pi) : 0.0;
                  return Container(
                    margin: const EdgeInsets.symmetric(horizontal: 2.5),
                    width: 6,
                    height: 6,
                    transform: Matrix4.translationValues(0, -4 * lift, 0),
                    decoration: BoxDecoration(shape: BoxShape.circle, color: c.withValues(alpha: .45 + .55 * lift)),
                  );
                },
              ),
          ],
        ),
      ),
    );
  }
}

/// A check mark that draws itself inside a circle: "done".
class AnimatedCheck extends StatelessWidget {
  const AnimatedCheck({super.key, required this.color, this.size = 44, this.ok = true});
  final Color color;
  final double size;
  final bool ok;

  @override
  Widget build(BuildContext context) {
    final still = reducedMotion(context);
    return TweenAnimationBuilder<double>(
      tween: Tween(begin: still ? 1 : 0, end: 1),
      duration: const Duration(milliseconds: 650),
      curve: Curves.easeOutCubic,
      builder: (_, t, _) => CustomPaint(size: Size.square(size), painter: _CheckPainter(color, t, ok)),
    );
  }
}

class _CheckPainter extends CustomPainter {
  _CheckPainter(this.color, this.t, this.ok);
  final Color color;
  final double t;
  final bool ok;

  @override
  void paint(Canvas canvas, Size size) {
    final r = size.width / 2;
    final c = size.center(Offset.zero);
    final ring = (t / .55).clamp(0.0, 1.0);
    final mark = ((t - .45) / .55).clamp(0.0, 1.0);
    canvas.drawCircle(c, r * (.85 + .15 * ring), Paint()..color = color.withValues(alpha: .14 * ring));
    canvas.drawArc(
      Rect.fromCircle(center: c, radius: r - 1.5),
      -math.pi / 2,
      2 * math.pi * ring,
      false,
      Paint()
        ..color = color
        ..style = PaintingStyle.stroke
        ..strokeWidth = 2.2
        ..strokeCap = StrokeCap.round,
    );
    final p = Paint()
      ..color = color
      ..style = PaintingStyle.stroke
      ..strokeWidth = size.width * .075
      ..strokeCap = StrokeCap.round
      ..strokeJoin = StrokeJoin.round;
    final path = ok
        ? (Path()
            ..moveTo(c.dx - r * .36, c.dy + r * .02)
            ..lineTo(c.dx - r * .1, c.dy + r * .28)
            ..lineTo(c.dx + r * .38, c.dy - r * .24))
        : (Path()
            ..moveTo(c.dx - r * .28, c.dy - r * .28)
            ..lineTo(c.dx + r * .28, c.dy + r * .28)
            ..moveTo(c.dx + r * .28, c.dy - r * .28)
            ..lineTo(c.dx - r * .28, c.dy + r * .28));
    if (mark <= 0) return;
    for (final m in path.computeMetrics()) {
      canvas.drawPath(m.extractPath(0, m.length * mark), p);
    }
  }

  @override
  bool shouldRepaint(_CheckPainter o) => o.t != t || o.color != color || o.ok != ok;
}

/// A count that rolls to its new value; hidden at zero.
class CountBadge extends StatelessWidget {
  const CountBadge(this.count, {super.key, this.color});
  final int count;
  final Color? color;

  @override
  Widget build(BuildContext context) {
    final c = color ?? context.g.brand;
    return AnimatedSwitcher(
      duration: Motion.base,
      transitionBuilder: (child, a) => ScaleTransition(scale: CurvedAnimation(parent: a, curve: Curves.easeOutBack), child: FadeTransition(opacity: a, child: child)),
      child: count == 0
          ? const SizedBox.shrink(key: ValueKey(0))
          : Container(
              key: ValueKey(count),
              constraints: const BoxConstraints(minWidth: 20),
              padding: const EdgeInsets.symmetric(horizontal: 6, vertical: 1),
              decoration: BoxDecoration(color: c, borderRadius: BorderRadius.circular(10)),
              child: Text(
                '$count',
                textAlign: TextAlign.center,
                style: const TextStyle(color: Colors.white, fontSize: 12, fontWeight: FontWeight.w600, fontFeatures: [FontFeature.tabularFigures()]),
              ),
            ),
    );
  }
}

/// A number that counts up to [value] when it first appears or changes.
class CountUp extends StatelessWidget {
  const CountUp(this.value, {super.key, this.style, this.format});
  final double value;
  final TextStyle? style;
  final String Function(double)? format;

  @override
  Widget build(BuildContext context) {
    final f = format ?? (v) => v.round().toString();
    if (reducedMotion(context)) return Text(f(value), style: style);
    return TweenAnimationBuilder<double>(
      tween: Tween(begin: 0, end: value),
      duration: const Duration(milliseconds: 700),
      curve: Curves.easeOutCubic,
      builder: (_, v, _) => Text(f(v), style: style),
    );
  }
}

/// A thin flat meter that fills to [value] (0..1).
class Meter extends StatelessWidget {
  const Meter({super.key, required this.value, required this.color, this.height = 6});
  final double value;
  final Color color;
  final double height;

  @override
  Widget build(BuildContext context) => ClipRRect(
    borderRadius: BorderRadius.circular(height),
    child: Container(
      height: height,
      color: context.g.surfaceHigh,
      alignment: Alignment.centerLeft,
      child: TweenAnimationBuilder<double>(
        tween: Tween(begin: reducedMotion(context) ? value : 0, end: value),
        duration: const Duration(milliseconds: 800),
        curve: Curves.easeOutCubic,
        builder: (_, v, _) => FractionallySizedBox(widthFactor: v.clamp(0, 1), child: Container(color: color)),
      ),
    ),
  );
}

/// Press feedback: the child dips slightly while held.
class Pressable extends StatefulWidget {
  const Pressable({super.key, required this.child, required this.onTap});
  final Widget child;
  final VoidCallback? onTap;

  @override
  State<Pressable> createState() => _PressableState();
}

class _PressableState extends State<Pressable> {
  bool _down = false;

  @override
  Widget build(BuildContext context) => GestureDetector(
    onTapDown: widget.onTap == null ? null : (_) => setState(() => _down = true),
    onTapCancel: () => setState(() => _down = false),
    onTapUp: (_) => setState(() => _down = false),
    onTap: widget.onTap,
    // Engages at once, releases on the snap spring.
    child: AnimatedScale(scale: _down ? .97 : 1, duration: _down ? Motion.instant : Motion.snap.duration, curve: _down ? Motion.out : Motion.snap, child: widget.child),
  );
}

// ---------------------------------------------------------------------------
// Slide to confirm
// ---------------------------------------------------------------------------

/// Slide to confirm: a deliberate gesture for high-risk approvals, so a
/// stray tap can never approve. Track 56 tall, thumb 48. The label fades and
/// drifts right as the thumb moves, with a light tick at half way and a
/// firmer one at 92%, where a release confirms; released earlier, the thumb
/// returns. While [locked] (the biometric prompt is up) the thumb stays at
/// the end. When [failures] goes up, it slides back and the track shakes.
/// Screen readers operate it as a button.
class SlideToConfirm extends StatefulWidget {
  const SlideToConfirm({super.key, required this.label, required this.onConfirmed, this.color, this.enabled = true, this.locked = false, this.failures = 0});
  final String label;
  final VoidCallback onConfirmed;
  final Color? color;
  final bool enabled;
  final bool locked;
  final int failures;

  @override
  State<SlideToConfirm> createState() => _SlideToConfirmState();
}

class _SlideToConfirmState extends State<SlideToConfirm> with SingleTickerProviderStateMixin {
  late final AnimationController _c = AnimationController.unbounded(vsync: this);
  double _max = 1;
  bool _dragging = false;
  bool _confirmed = false;
  bool _ticked50 = false, _ticked92 = false;
  static const _thumb = 48.0;

  @override
  void didUpdateWidget(SlideToConfirm old) {
    super.didUpdateWidget(old);
    if (widget.failures != old.failures) {
      HapticFeedback.heavyImpact();
      _release();
    } else if (old.locked && !widget.locked && _confirmed) {
      _release();
    }
  }

  @override
  void dispose() {
    _c.dispose();
    super.dispose();
  }

  void _release() {
    _confirmed = false;
    _springTo(0, 0, Motion.sheetSpring);
  }

  void _springTo(double target, double velocity, SpringDescription spring) {
    if (reducedMotion(context)) {
      _c.value = target;
      return;
    }
    _c.animateWith(SpringSimulation(spring, _c.value, target, velocity));
  }

  void _update(DragUpdateDetails d) {
    _c.value = (_c.value + d.delta.dx).clamp(0, _max);
    final p = _c.value / _max;
    if (p >= .5 && !_ticked50) {
      _ticked50 = true;
      HapticFeedback.selectionClick();
    } else if (p < .5) {
      _ticked50 = false;
    }
    if (p >= .92 && !_ticked92) {
      _ticked92 = true;
      HapticFeedback.mediumImpact();
    } else if (p < .92) {
      _ticked92 = false;
    }
  }

  void _end(DragEndDetails d) {
    setState(() => _dragging = false);
    if (_c.value >= _max * .92) {
      _confirm();
    } else {
      _springTo(0, d.velocity.pixelsPerSecond.dx, Motion.sheetSpring);
    }
  }

  void _confirm() {
    setState(() => _confirmed = true);
    _springTo(_max, 0, Motion.snapSpring);
    widget.onConfirmed();
    // If nothing takes over (no prompt, no result), let go again.
    Future.delayed(const Duration(milliseconds: 700), () {
      if (mounted && _confirmed && !widget.locked) _release();
    });
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final color = widget.color ?? g.brand;
    final active = widget.enabled && !widget.locked && !_confirmed;
    return Semantics(
      button: true,
      enabled: active,
      label: widget.label,
      onTap: active ? _confirm : null,
      child: Shake(
        trigger: widget.failures,
        child: LayoutBuilder(
          builder: (context, c) {
            // Inside the 1 px border, with 4 either side of the thumb.
            _max = math.max(1, c.maxWidth - 2 - _thumb - 8);
            return AnimatedBuilder(
              animation: _c,
              builder: (context, _) {
                final x = _c.value.clamp(0.0, _max);
                final p = x / _max;
                final fade = ((p - .1) / .35).clamp(0.0, 1.0);
                return Container(
                  height: 56,
                  decoration: BoxDecoration(
                    color: color.withValues(alpha: .12),
                    borderRadius: BorderRadius.circular(Radii.tile),
                    border: Border.all(color: color.withValues(alpha: .40)),
                  ),
                  child: Stack(
                    alignment: Alignment.centerLeft,
                    children: [
                      // The fill follows the thumb and deepens (to 32%).
                      Positioned(
                        left: 0,
                        top: 0,
                        bottom: 0,
                        width: x + _thumb + 4,
                        child: Container(decoration: BoxDecoration(color: color.withValues(alpha: .20 * p), borderRadius: BorderRadius.circular(Radii.md))),
                      ),
                      Positioned(
                        left: 4 + _thumb + 14 + 12 * fade,
                        child: Opacity(
                          opacity: 1 - fade,
                          child: ExcludeSemantics(
                            child: Row(
                              mainAxisSize: MainAxisSize.min,
                              children: [
                                Text(widget.label, style: Type.bodyStrong.copyWith(color: g.text)),
                                const SizedBox(width: 14),
                                ChevronShimmer(icon: LucideIcons.chevronRight, color: g.text, active: active && !_dragging && p == 0),
                              ],
                            ),
                          ),
                        ),
                      ),
                      Positioned(
                        left: 4 + x,
                        child: GestureDetector(
                          onHorizontalDragStart: active
                              ? (_) {
                                  _c.stop();
                                  setState(() => _dragging = true);
                                }
                              : null,
                          onHorizontalDragUpdate: active ? _update : null,
                          onHorizontalDragEnd: active ? _end : null,
                          child: Container(
                            key: const ValueKey('slide-thumb'),
                            width: _thumb,
                            height: _thumb,
                            decoration: BoxDecoration(color: color, borderRadius: BorderRadius.circular(Radii.md)),
                            child: Icon(_confirmed || p > .92 ? LucideIcons.check : LucideIcons.fingerprint, color: Colors.white, size: 22),
                          ),
                        ),
                      ),
                    ],
                  ),
                );
              },
            );
          },
        ),
      ),
    );
  }
}

/// "3m ago", "just now".
String timeAgo(DateTime t) {
  final d = DateTime.now().difference(t);
  if (d.inSeconds < 45) return 'just now';
  if (d.inMinutes < 60) return '${d.inMinutes}m ago';
  if (d.inHours < 24) return '${d.inHours}h ago';
  if (d.inDays < 7) return '${d.inDays}d ago';
  return '${t.year}-${t.month.toString().padLeft(2, '0')}-${t.day.toString().padLeft(2, '0')}';
}

IconData toolIcon(String tool) => switch (tool) {
  'run_terminal' || 'run_command' || 'shell' => LucideIcons.squareTerminal,
  'write_file' || 'edit_file' || 'create_file' => LucideIcons.filePen,
  'read_file' || 'list_files' || 'list_dir' => LucideIcons.fileText,
  'git_commit' || 'git_add' || 'git_push' => LucideIcons.gitCommitHorizontal,
  'web_search' || 'web_fetch' || 'research' => LucideIcons.globe,
  'devops' => LucideIcons.server,
  'skill_install' => LucideIcons.bookOpen,
  _ => LucideIcons.puzzle,
};
