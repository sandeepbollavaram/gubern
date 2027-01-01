import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/material.dart';

import 'theme.dart';

/// Motion primitives built on the tokens in theme.dart (design brief, Part
/// 3). Every one of them stands still, or cross-fades, under Reduce Motion.

bool _reduced(BuildContext context) => MediaQuery.maybeOf(context)?.disableAnimations ?? false;

/// The "running" dot: scale 1 → 1.35 → 1 and opacity 1 → 0.5 → 1 over
/// 1.6 s. Never a spinner in rows. Static under Reduce Motion (the word
/// beside it says "Running").
class PulseDot extends StatefulWidget {
  const PulseDot({super.key, required this.color, this.size = 8, this.live = true});
  final Color color;
  final double size;
  final bool live;

  @override
  State<PulseDot> createState() => _PulseDotState();
}

class _PulseDotState extends State<PulseDot> with SingleTickerProviderStateMixin {
  late final AnimationController _c = AnimationController(vsync: this, duration: const Duration(milliseconds: 1600));

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    _sync();
  }

  @override
  void didUpdateWidget(PulseDot old) {
    super.didUpdateWidget(old);
    _sync();
  }

  void _sync() {
    if (!widget.live || _reduced(context)) {
      _c.stop();
      _c.value = 0;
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
      dimension: s * 1.35,
      child: Center(
        child: AnimatedBuilder(
          animation: _c,
          builder: (_, _) {
            // 0 → 1 → 0 across the loop, eased in and out.
            final t = Motion.inOut.transform(1 - (2 * _c.value - 1).abs());
            return Opacity(
              opacity: 1 - .5 * t,
              child: Container(width: s * (1 + .35 * t), height: s * (1 + .35 * t), decoration: BoxDecoration(color: widget.color, shape: BoxShape.circle)),
            );
          },
        ),
      ),
    );
  }
}

/// Text whose changed characters roll vertically (6 pt, 140 ms): the
/// countdown's digits. Needs a fixed-width font to hold still.
class RollingText extends StatelessWidget {
  const RollingText(this.text, {super.key, required this.style});
  final String text;
  final TextStyle style;

  @override
  Widget build(BuildContext context) {
    if (_reduced(context)) return Text(text, style: style);
    return Row(
      mainAxisSize: MainAxisSize.min,
      children: [
        for (var i = 0; i < text.length; i++)
          ClipRect(
            child: AnimatedSwitcher(
              duration: const Duration(milliseconds: 140),
              switchInCurve: Motion.out,
              switchOutCurve: Motion.leave,
              transitionBuilder: (child, a) {
                // The new digit comes up from below; the old one leaves upward.
                final incoming = child.key == ValueKey('$i${text[i]}');
                final offset = Tween<Offset>(begin: Offset(0, incoming ? .35 : -.35), end: Offset.zero).animate(a);
                return SlideTransition(position: offset, child: FadeTransition(opacity: a, child: child));
              },
              layoutBuilder: (current, previous) => Stack(alignment: Alignment.center, children: [...previous, ?current]),
              child: Text(text[i], key: ValueKey('$i${text[i]}'), style: style),
            ),
          ),
      ],
    );
  }
}

/// Plays a short horizontal shake (x: 0, -6, 6, -3, 3, 0 over 320 ms) each
/// time [trigger] changes: a failed or cancelled confirmation.
class Shake extends StatefulWidget {
  const Shake({super.key, required this.trigger, required this.child});
  final int trigger;
  final Widget child;

  @override
  State<Shake> createState() => _ShakeState();
}

class _ShakeState extends State<Shake> with SingleTickerProviderStateMixin {
  late final AnimationController _c = AnimationController(vsync: this, duration: const Duration(milliseconds: 320));
  static final _x = TweenSequence<double>([
    for (final (a, b) in const [(0.0, -6.0), (-6.0, 6.0), (6.0, -3.0), (-3.0, 3.0), (3.0, 0.0)]) TweenSequenceItem(tween: Tween(begin: a, end: b), weight: 1),
  ]);

  @override
  void didUpdateWidget(Shake old) {
    super.didUpdateWidget(old);
    if (old.trigger != widget.trigger && !_reduced(context)) _c.forward(from: 0);
  }

  @override
  void dispose() {
    _c.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => AnimatedBuilder(
    animation: _c,
    builder: (_, child) => Transform.translate(offset: Offset(_c.isAnimating ? _x.evaluate(_c) : 0, 0), child: child),
    child: widget.child,
  );
}

/// Rises into place from [distance] below with a spring, after [delay]:
/// the decision bar arriving. A fade under Reduce Motion.
class RiseIn extends StatefulWidget {
  const RiseIn({super.key, required this.child, this.delay = Duration.zero, this.distance = 160, this.spring});
  final Widget child;
  final Duration delay;
  final double distance;
  final SpringCurve? spring;

  @override
  State<RiseIn> createState() => _RiseInState();
}

class _RiseInState extends State<RiseIn> with SingleTickerProviderStateMixin {
  late final SpringCurve _spring = widget.spring ?? Motion.sheet;
  late final AnimationController _c = AnimationController(vsync: this, duration: _spring.duration);
  Timer? _t;
  bool _started = false;

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (_started) return;
    _started = true;
    if (_reduced(context)) _c.duration = Motion.reduced;
    _t = Timer(widget.delay, () {
      if (mounted) _c.forward();
    });
  }

  @override
  void dispose() {
    _t?.cancel();
    _c.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final reduced = _reduced(context);
    return AnimatedBuilder(
      animation: _c,
      builder: (_, child) {
        if (reduced) return Opacity(opacity: _c.value, child: child);
        final v = _spring.transform(_c.value);
        return Opacity(
          opacity: (_c.value * 4).clamp(0, 1),
          child: Transform.translate(offset: Offset(0, widget.distance * (1 - v)), child: child),
        );
      },
      child: widget.child,
    );
  }
}

/// Two chevrons with a gentle left-to-right opacity wave (2.4 s loop) while
/// [active]: the slide-to-approve hint at rest. Still under Reduce Motion.
class ChevronShimmer extends StatefulWidget {
  const ChevronShimmer({super.key, required this.icon, required this.color, this.active = true, this.size = 18});
  final IconData icon;
  final Color color;
  final bool active;
  final double size;

  @override
  State<ChevronShimmer> createState() => _ChevronShimmerState();
}

class _ChevronShimmerState extends State<ChevronShimmer> with SingleTickerProviderStateMixin {
  late final AnimationController _c = AnimationController(vsync: this, duration: const Duration(milliseconds: 2400));

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    _sync();
  }

  @override
  void didUpdateWidget(ChevronShimmer old) {
    super.didUpdateWidget(old);
    _sync();
  }

  void _sync() {
    if (!widget.active || _reduced(context)) {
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
  Widget build(BuildContext context) => AnimatedBuilder(
    animation: _c,
    builder: (_, _) {
      double o(double phase) => _c.isAnimating ? .45 + .5 * math.max(0, math.sin((_c.value - phase) * 2 * math.pi)) : .7;
      return Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          Icon(widget.icon, size: widget.size, color: widget.color.withValues(alpha: o(0))),
          Transform.translate(offset: const Offset(-8, 0), child: Icon(widget.icon, size: widget.size, color: widget.color.withValues(alpha: o(.15)))),
        ],
      );
    },
  );
}

/// Three dots pulsing in turn (opacity 0.3 → 1, 120 ms apart, 900 ms loop):
/// a button that is working. Fixed size, so the button never jumps.
class DotsPulse extends StatefulWidget {
  const DotsPulse({super.key, required this.color});
  final Color color;

  @override
  State<DotsPulse> createState() => _DotsPulseState();
}

class _DotsPulseState extends State<DotsPulse> with SingleTickerProviderStateMixin {
  late final AnimationController _c = AnimationController(vsync: this, duration: const Duration(milliseconds: 900));

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (_reduced(context)) {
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
  Widget build(BuildContext context) => AnimatedBuilder(
    animation: _c,
    builder: (_, _) => Row(
      mainAxisSize: MainAxisSize.min,
      children: [
        for (var i = 0; i < 3; i++)
          Container(
            margin: const EdgeInsets.symmetric(horizontal: 3),
            width: 6,
            height: 6,
            decoration: BoxDecoration(
              shape: BoxShape.circle,
              color: widget.color.withValues(alpha: _c.isAnimating ? .3 + .7 * math.max(0, math.sin((_c.value - i * 120 / 900) * 2 * math.pi)) : .8),
            ),
          ),
      ],
    ),
  );
}

/// Breathes its child between scale 1 and [max] (1.6 s loop) while
/// [active]: the countdown's clock in the last two minutes.
class Breathe extends StatefulWidget {
  const Breathe({super.key, required this.child, this.active = true, this.max = 1.08});
  final Widget child;
  final bool active;
  final double max;

  @override
  State<Breathe> createState() => _BreatheState();
}

class _BreatheState extends State<Breathe> with SingleTickerProviderStateMixin {
  late final AnimationController _c = AnimationController(vsync: this, duration: const Duration(milliseconds: 1600));

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    _sync();
  }

  @override
  void didUpdateWidget(Breathe old) {
    super.didUpdateWidget(old);
    _sync();
  }

  void _sync() {
    if (!widget.active || _reduced(context)) {
      _c.stop();
      _c.value = 0;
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
  Widget build(BuildContext context) => AnimatedBuilder(
    animation: _c,
    builder: (_, child) => Transform.scale(scale: 1 + (widget.max - 1) * Motion.inOut.transform(1 - (2 * _c.value - 1).abs()), child: child),
    child: widget.child,
  );
}

/// Tips its child by [degrees] and back on the snap spring each time
/// [trigger] changes (a chip's icon acknowledging a toggle). Not on first
/// build, and not under Reduce Motion.
class Nudge extends StatefulWidget {
  const Nudge({super.key, required this.trigger, required this.child, this.degrees = 20});
  final Object trigger;
  final Widget child;
  final double degrees;

  @override
  State<Nudge> createState() => _NudgeState();
}

class _NudgeState extends State<Nudge> with SingleTickerProviderStateMixin {
  late final AnimationController _c = AnimationController(vsync: this, duration: const Duration(milliseconds: 320));

  @override
  void didUpdateWidget(Nudge old) {
    super.didUpdateWidget(old);
    if (old.trigger != widget.trigger && !_reduced(context)) _c.forward(from: 0);
  }

  @override
  void dispose() {
    _c.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => AnimatedBuilder(
    animation: _c,
    builder: (_, child) => Transform.rotate(angle: _c.isAnimating ? widget.degrees * math.pi / 180 * math.sin(_c.value * math.pi) : 0, child: child),
    child: widget.child,
  );
}

/// A label that rolls vertically when its text changes: the old one slides
/// up and out, the new one comes up from 8 pt below (180 ms).
class RollLabel extends StatelessWidget {
  const RollLabel(this.text, {super.key, required this.style});
  final String text;
  final TextStyle style;

  @override
  Widget build(BuildContext context) {
    if (_reduced(context)) return Text(text, style: style);
    return ClipRect(
      child: AnimatedSize(
        duration: const Duration(milliseconds: 180),
        curve: Motion.out,
        alignment: Alignment.centerLeft,
        child: AnimatedSwitcher(
          duration: const Duration(milliseconds: 180),
          switchInCurve: Motion.out,
          switchOutCurve: Motion.leave,
          transitionBuilder: (child, a) {
            final incoming = child.key == ValueKey(text);
            final dy = 8 / ((style.fontSize ?? 12) * (style.height ?? 1.3));
            return SlideTransition(
              position: Tween<Offset>(begin: Offset(0, incoming ? dy : -dy), end: Offset.zero).animate(a),
              child: FadeTransition(opacity: a, child: child),
            );
          },
          layoutBuilder: (current, previous) => Stack(alignment: Alignment.centerLeft, children: [...previous, ?current]),
          child: Text(text, key: ValueKey(text), style: style),
        ),
      ),
    );
  }
}
