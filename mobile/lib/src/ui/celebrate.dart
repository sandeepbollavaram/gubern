import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import 'theme.dart';
import 'widgets.dart';

/// The moment an approval goes through (owner's request, 2026-11-14: "more
/// animation on screen when approved"). Over the review screen, for about
/// 1.7 seconds: a soft green flash, two shockwave rings, a large ring that
/// draws itself and a check, a burst of confetti in the brand colours that
/// falls away, and "Approved" rising under it. Two haptic taps: one as the
/// decision lands, a lighter one as the check completes.
///
/// It never takes a tap (the Done button under it stays usable) and calls
/// [onDone] when it has faded, so the caller removes it. Under Reduce
/// Motion it is a 400 ms fade of the check alone: no flash, no particles.
class ApprovalBurst extends StatefulWidget {
  const ApprovalBurst({super.key, required this.color, required this.accents, this.label = 'Approved', this.origin, this.onDone});

  /// The success colour (ring, check, flash).
  final Color color;

  /// Confetti colours besides [color] (brand blue, AI violet).
  final List<Color> accents;
  final String label;

  /// Where the burst centres, as an alignment; the upper middle by default.
  final Alignment? origin;
  final VoidCallback? onDone;

  @override
  State<ApprovalBurst> createState() => _ApprovalBurstState();
}

class _ApprovalBurstState extends State<ApprovalBurst> with SingleTickerProviderStateMixin {
  static const _full = Duration(milliseconds: 1700);
  late final AnimationController _c = AnimationController(vsync: this, duration: _full);
  late final List<_Particle> _particles;
  bool _still = false;
  bool _started = false;
  Timer? _tap;

  @override
  void initState() {
    super.initState();
    // Fixed seed: the same burst every time (and in screenshot tests).
    final r = math.Random(7);
    _particles = [
      for (var i = 0; i < 34; i++)
        _Particle(
          angle: (i / 34) * 2 * math.pi + r.nextDouble() * .35,
          speed: 150 + r.nextDouble() * 190,
          size: 4 + r.nextDouble() * 5,
          spin: (r.nextDouble() - .5) * 12,
          kind: i % 3,
          colorIndex: r.nextInt(3),
          delay: r.nextDouble() * .06,
        ),
    ];
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (_started) return;
    _started = true;
    _still = reducedMotion(context);
    if (_still) _c.duration = const Duration(milliseconds: 700);
    HapticFeedback.mediumImpact();
    if (!_still) _tap = Timer(const Duration(milliseconds: 520), HapticFeedback.lightImpact);
    unawaited(_c.forward().whenComplete(() => widget.onDone?.call()));
  }

  @override
  void dispose() {
    _tap?.cancel();
    _c.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final colors = [widget.color, ...widget.accents];
    return IgnorePointer(
      child: Semantics(
        liveRegion: true,
        label: widget.label,
        child: ExcludeSemantics(
          child: AnimatedBuilder(
            animation: _c,
            builder: (context, _) => CustomPaint(
              size: Size.infinite,
              painter: _BurstPainter(
                t: _c.value,
                still: _still,
                color: widget.color,
                colors: colors,
                particles: _particles,
                origin: widget.origin ?? const Alignment(0, -.18),
                label: widget.label,
                labelStyle: Type.title2.copyWith(color: widget.color),
                textDirection: Directionality.of(context),
              ),
            ),
          ),
        ),
      ),
    );
  }
}

class _Particle {
  const _Particle({required this.angle, required this.speed, required this.size, required this.spin, required this.kind, required this.colorIndex, required this.delay});
  final double angle, speed, size, spin, delay;
  final int kind, colorIndex;
}

class _BurstPainter extends CustomPainter {
  _BurstPainter({
    required this.t,
    required this.still,
    required this.color,
    required this.colors,
    required this.particles,
    required this.origin,
    required this.label,
    required this.labelStyle,
    required this.textDirection,
  });
  final double t;
  final bool still;
  final Color color;
  final List<Color> colors;
  final List<_Particle> particles;
  final Alignment origin;
  final String label;
  final TextStyle labelStyle;
  final TextDirection textDirection;

  static double _seg(double t, double a, double b) => ((t - a) / (b - a)).clamp(0.0, 1.0);
  static double _out(double x) => 1 - math.pow(1 - x, 3).toDouble();
  static double _back(double x) {
    const s = 1.70158;
    final y = x - 1;
    return 1 + (s + 1) * y * y * y + s * y * y;
  }

  @override
  void paint(Canvas canvas, Size size) {
    final c = origin.alongSize(size);
    // The whole moment fades out over its last 22%.
    final fade = 1 - _seg(t, .78, 1);
    const radius = 46.0;

    if (still) {
      final a = _seg(t, 0, .4) * (1 - _seg(t, .7, 1));
      _ring(canvas, c, radius, 1, a);
      _check(canvas, c, radius, 1, a);
      return;
    }

    // 1. A soft green flash from the centre.
    final flash = _seg(t, 0, .35);
    if (flash < 1) {
      canvas.drawRect(
        Offset.zero & size,
        Paint()
          ..shader = RadialGradient(colors: [color.withValues(alpha: .22 * (1 - flash)), color.withValues(alpha: 0)]).createShader(
            Rect.fromCircle(center: c, radius: size.longestSide * (.25 + .6 * _out(flash))),
          ),
      );
    }

    // 2. Two shockwave rings.
    for (final (start, width) in [(.04, 2.4), (.16, 1.4)]) {
      final w = _seg(t, start, start + .5);
      if (w > 0 && w < 1) {
        canvas.drawCircle(
          c,
          radius + 150 * _out(w),
          Paint()
            ..style = PaintingStyle.stroke
            ..strokeWidth = width * (1 - w) + .5
            ..color = color.withValues(alpha: .55 * (1 - w)),
        );
      }
    }

    // 3. Confetti: out on a fast ease, then gravity, spinning, fading.
    for (final p in particles) {
      final pt = _seg(t, .06 + p.delay, .95);
      if (pt <= 0 || pt >= 1) continue;
      final d = p.speed * _out(math.min(1, pt * 1.6));
      final fall = 220 * pt * pt;
      final pos = c + Offset(math.cos(p.angle) * d, math.sin(p.angle) * d + fall);
      final a = (1 - _seg(pt, .55, 1)) * fade;
      final paint = Paint()..color = colors[p.colorIndex % colors.length].withValues(alpha: a);
      canvas.save();
      canvas.translate(pos.dx, pos.dy);
      canvas.rotate(p.spin * pt);
      switch (p.kind) {
        case 0:
          canvas.drawCircle(Offset.zero, p.size / 2, paint);
        case 1:
          canvas.drawRRect(RRect.fromRectAndRadius(Rect.fromCenter(center: Offset.zero, width: p.size * 1.8, height: p.size * .7), const Radius.circular(2)), paint);
        default:
          final s = p.size * .55;
          canvas.drawPath(
            Path()
              ..moveTo(0, -s * 1.4)
              ..lineTo(s * .35, -s * .35)
              ..lineTo(s * 1.4, 0)
              ..lineTo(s * .35, s * .35)
              ..lineTo(0, s * 1.4)
              ..lineTo(-s * .35, s * .35)
              ..lineTo(-s * 1.4, 0)
              ..lineTo(-s * .35, -s * .35)
              ..close(),
            paint,
          );
      }
      canvas.restore();
    }

    // 4. The ring pops in on an overshoot, draws itself, then the check.
    final pop = _back(_seg(t, 0, .3));
    _ring(canvas, c, radius * pop, _seg(t, .05, .38), fade);
    _check(canvas, c, radius * pop, _seg(t, .3, .52), fade);

    // 5. "Approved" rises under it.
    final rise = _out(_seg(t, .28, .5));
    if (rise > 0) {
      final tp = TextPainter(
        text: TextSpan(text: label, style: labelStyle.copyWith(color: labelStyle.color?.withValues(alpha: rise * fade))),
        textDirection: textDirection,
      )..layout();
      tp.paint(canvas, c + Offset(-tp.width / 2, radius + 22 + 14 * (1 - rise)));
    }
  }

  void _ring(Canvas canvas, Offset c, double r, double drawn, double alpha) {
    if (alpha <= 0) return;
    canvas.drawCircle(
      c,
      r + 10,
      Paint()
        ..color = color.withValues(alpha: .20 * alpha)
        ..maskFilter = const MaskFilter.blur(BlurStyle.normal, 18),
    );
    canvas.drawCircle(c, r, Paint()..color = color.withValues(alpha: .16 * alpha));
    canvas.drawArc(
      Rect.fromCircle(center: c, radius: r),
      -math.pi / 2,
      2 * math.pi * drawn,
      false,
      Paint()
        ..color = color.withValues(alpha: alpha)
        ..style = PaintingStyle.stroke
        ..strokeWidth = 4
        ..strokeCap = StrokeCap.round,
    );
  }

  void _check(Canvas canvas, Offset c, double r, double drawn, double alpha) {
    if (drawn <= 0 || alpha <= 0) return;
    final a = c + Offset(-r * .38, r * .02);
    final b = c + Offset(-r * .1, r * .3);
    final e = c + Offset(r * .42, -r * .28);
    final first = (b - a).distance, second = (e - b).distance;
    final len = (first + second) * drawn;
    final path = Path()..moveTo(a.dx, a.dy);
    if (len <= first) {
      final p = Offset.lerp(a, b, len / first)!;
      path.lineTo(p.dx, p.dy);
    } else {
      path.lineTo(b.dx, b.dy);
      final p = Offset.lerp(b, e, (len - first) / second)!;
      path.lineTo(p.dx, p.dy);
    }
    canvas.drawPath(
      path,
      Paint()
        ..color = color.withValues(alpha: alpha)
        ..style = PaintingStyle.stroke
        ..strokeWidth = 5.5
        ..strokeCap = StrokeCap.round
        ..strokeJoin = StrokeJoin.round,
    );
  }

  @override
  bool shouldRepaint(_BurstPainter old) => old.t != t || old.still != still || old.color != color;
}
