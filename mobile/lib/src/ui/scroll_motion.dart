import 'dart:math' as math;
import 'dart:ui' show ImageFilter, PathMetric;

import 'package:flutter/material.dart';

import 'brand_geom.dart';
import 'theme.dart';
import 'widgets.dart';

// The scroll motion of R15: a large title that collapses into a glass bar,
// and a pull-to-refresh drawn from the mark's hexagon.

/// The scroll distance over which the large title collapses.
const double kTitleCollapse = 52;

/// Puts a 44 pt glass bar with the 17 pt [title] over [child], a scrollable
/// whose first item is the large title. The bar fades in, its blur with it,
/// over the first [kTitleCollapse] points of scroll. Under Reduce Motion it
/// snaps in once the large title has gone.
class CollapsingTitle extends StatefulWidget {
  const CollapsingTitle({super.key, required this.title, required this.child});
  final String title;
  final Widget child;

  @override
  State<CollapsingTitle> createState() => _CollapsingTitleState();
}

class _CollapsingTitleState extends State<CollapsingTitle> {
  final _offset = ValueNotifier<double>(0);

  @override
  void dispose() {
    _offset.dispose();
    super.dispose();
  }

  bool _onScroll(ScrollNotification n) {
    // Only the screen's own list, not a carousel or a list inside it.
    if (n.depth == 0 && n.metrics.axis == Axis.vertical) _offset.value = n.metrics.pixels;
    return false;
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final reduced = reducedMotion(context);
    return Stack(
      children: [
        NotificationListener<ScrollNotification>(onNotification: _onScroll, child: widget.child),
        Positioned(
          top: 0,
          left: 0,
          right: 0,
          child: ValueListenableBuilder<double>(
            valueListenable: _offset,
            builder: (context, offset, _) {
              final t = reduced ? (offset >= kTitleCollapse ? 1.0 : 0.0) : (offset / kTitleCollapse).clamp(0.0, 1.0);
              if (t == 0) return const SizedBox.shrink();
              return IgnorePointer(
                ignoring: t < 1,
                child: Opacity(
                  key: const ValueKey('collapsed-title'),
                  opacity: t,
                  child: ClipRect(
                    child: BackdropFilter(
                      filter: ImageFilter.blur(sigmaX: 16 * t, sigmaY: 16 * t),
                      child: Container(
                        height: 44,
                        alignment: Alignment.center,
                        decoration: BoxDecoration(
                          color: g.canvas.withValues(alpha: .78),
                          border: Border(bottom: BorderSide(color: g.glassStroke)),
                        ),
                        // The large title is the screen's heading already.
                        child: ExcludeSemantics(child: Text(widget.title, style: Type.headline.copyWith(color: g.text))),
                      ),
                    ),
                  ),
                ),
              );
            },
          ),
        ),
      ],
    );
  }
}

/// Pull to refresh, drawn from the mark's hexagon: it draws as you pull,
/// turns while the request runs and settles when the request finishes. Only
/// the real request drives it; there is no fixed timer. Under Reduce Motion
/// it shows still.
class GubernRefresh extends StatefulWidget {
  const GubernRefresh({super.key, required this.onRefresh, required this.child});
  final Future<void> Function() onRefresh;
  final Widget child;

  @override
  State<GubernRefresh> createState() => _GubernRefreshState();
}

class _GubernRefreshState extends State<GubernRefresh> with SingleTickerProviderStateMixin {
  late final AnimationController _spin = AnimationController(vsync: this, duration: const Duration(milliseconds: 900));
  double _pulled = 0, _extent = 1;
  bool _armed = false, _dragging = false, _running = false;

  @override
  void dispose() {
    _spin.dispose();
    super.dispose();
  }

  /// How much of the hexagon is drawn: all of it once a release would
  /// refresh, and while the request runs.
  double get _drawn {
    if (_running || _armed) return 1;
    if (!_dragging) return 0;
    return (_pulled / (_extent * .25)).clamp(0.0, 1.0);
  }

  bool _onScroll(ScrollNotification n) {
    if (n.depth != 0 || n.metrics.axis != Axis.vertical) return false;
    _extent = math.max(1, n.metrics.viewportDimension);
    var pulled = _pulled;
    if (n is ScrollStartNotification) {
      pulled = 0;
    } else if (n is OverscrollNotification && n.overscroll < 0) {
      pulled -= n.overscroll; // clamping physics (Android)
    } else if (n is ScrollUpdateNotification) {
      final over = n.metrics.minScrollExtent - n.metrics.pixels;
      if (over > 0) {
        pulled = over; // bouncing physics (iOS)
      } else if (pulled > 0) {
        pulled = math.max(0, pulled - (n.scrollDelta ?? 0));
      }
    }
    if (pulled != _pulled) setState(() => _pulled = pulled);
    return false;
  }

  void _onStatus(RefreshIndicatorStatus? status) {
    if (!mounted) return;
    setState(() {
      _dragging = status == RefreshIndicatorStatus.drag || status == RefreshIndicatorStatus.armed;
      _armed = status == RefreshIndicatorStatus.armed || status == RefreshIndicatorStatus.snap;
      if (!_dragging && !_armed) _pulled = 0;
    });
  }

  Future<void> _refresh() async {
    setState(() => _running = true);
    if (!reducedMotion(context)) _spin.repeat();
    try {
      await widget.onRefresh();
    } finally {
      if (mounted) {
        if (_spin.isAnimating) {
          // Finish the turn it is in, then come to rest.
          await _spin.animateTo(1, duration: _spin.duration! * (1 - _spin.value), curve: Curves.easeOut).orCancel.catchError((_) {});
        }
        if (mounted) {
          _spin.value = 0;
          setState(() => _running = false);
        }
      }
    }
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final drawn = _drawn;
    return Stack(
      children: [
        NotificationListener<ScrollNotification>(
          onNotification: _onScroll,
          child: RefreshIndicator.noSpinner(onRefresh: _refresh, onStatusChange: _onStatus, semanticsLabel: 'Refresh', child: widget.child),
        ),
        if (drawn > 0)
          Positioned(
            top: 12,
            left: 0,
            right: 0,
            child: IgnorePointer(
              child: Center(
                child: Semantics(
                  label: _running ? 'Refreshing' : null,
                  liveRegion: _running,
                  child: RotationTransition(
                    turns: _spin,
                    child: CustomPaint(
                      key: const ValueKey('hex-refresh'),
                      size: const Size.square(28),
                      painter: HexagonPainter(g.brand, drawn),
                    ),
                  ),
                ),
              ),
            ),
          ),
      ],
    );
  }
}

/// The mark's outer hexagon, drawn up to [progress].
class HexagonPainter extends CustomPainter {
  HexagonPainter(this.color, this.progress);
  final Color color;
  final double progress;

  static final Path _hex = () {
    const points = [Offset(256, 50), Offset(77.6, 153), Offset(77.6, 359), Offset(256, 462), Offset(434.4, 359), Offset(434.4, 153)];
    return Path()..addPolygon(points, true);
  }();

  @override
  void paint(Canvas canvas, Size size) {
    canvas.scale(size.width / kMarkBox);
    final paint = Paint()
      ..color = color
      ..style = PaintingStyle.stroke
      ..strokeWidth = kGStroke
      ..strokeJoin = StrokeJoin.round
      ..strokeCap = StrokeCap.round;
    for (final PathMetric m in _hex.computeMetrics()) {
      canvas.drawPath(progress >= 1 ? _hex : m.extractPath(0, m.length * progress), paint);
    }
  }

  @override
  bool shouldRepaint(HexagonPainter old) => old.color != color || old.progress != progress;
}
