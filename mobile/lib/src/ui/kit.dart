import 'dart:ui' show ImageFilter;

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:lucide_icons_flutter/lucide_icons.dart';

import 'theme.dart';

/// Pieces of the Figma design system ("Gubern · Visual foundations") that
/// the screens are built from: the instrument-panel canvas, glass for
/// controls, the nav header, icon tiles, tags and context tables.

/// The canvas: surface/0 with two soft ambient lights (brand blue from the
/// top left, a faint green from the bottom right), as on every screen in the
/// design. Light mode is a flat canvas.
class Ambient extends StatelessWidget {
  const Ambient({super.key, required this.child});
  final Widget child;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    if (!g.ambient) return ColoredBox(color: g.canvas, child: child);
    return CustomPaint(painter: _AmbientPainter(g.canvas), child: child);
  }
}

class _AmbientPainter extends CustomPainter {
  _AmbientPainter(this.canvas);
  final Color canvas;

  @override
  void paint(Canvas c, Size size) {
    c.drawRect(Offset.zero & size, Paint()..color = canvas);
    // r 420 at the top-left corner, blue at 10%; blurred 80 in the design,
    // so the gradient runs a little wider than the circle.
    c.drawRect(
      Offset.zero & size,
      Paint()
        ..shader = RadialGradient(
          colors: const [Color(0x1A378ADD), Color(0x00378ADD)],
        ).createShader(Rect.fromCircle(center: Offset.zero, radius: 500)),
    );
    final br = Offset(size.width, size.height - 68);
    c.drawRect(
      Offset.zero & size,
      Paint()
        ..shader = RadialGradient(
          colors: const [Color(0x0A2BB673), Color(0x002BB673)],
        ).createShader(Rect.fromCircle(center: br, radius: 440)),
    );
  }

  @override
  bool shouldRepaint(_AmbientPainter old) => old.canvas != canvas;
}

/// Frosted glass with a lit top edge: the tab bar (62%, blur 32) and the
/// decision bar (78%, blur 36). [edge] tints the lit edge (the decision bar
/// takes the risk colour).
class Glass extends StatelessWidget {
  const Glass({super.key, required this.child, this.decision = false, this.edge, this.padding = const EdgeInsets.all(6), this.radius = Radii.xl});
  final Widget child;
  final bool decision;
  final Color? edge;
  final EdgeInsets padding;
  final double radius;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final lit = edge ?? (g.ambient ? const Color(0x24FFFFFF) : const Color(0x14000000));
    return ClipRRect(
      borderRadius: BorderRadius.circular(radius),
      child: BackdropFilter(
        filter: ImageFilter.blur(sigmaX: decision ? 18 : 16, sigmaY: decision ? 18 : 16),
        child: Container(
          decoration: BoxDecoration(
            color: decision ? g.glassDecision : g.glassBar,
            borderRadius: BorderRadius.circular(radius),
            border: Border.all(color: g.glassStroke),
          ),
          child: Stack(
            children: [
              Positioned(
                top: 0,
                left: 0,
                right: 0,
                child: FractionallySizedBox(
                  widthFactor: .6,
                  child: Container(
                    height: 1,
                    decoration: BoxDecoration(
                      gradient: LinearGradient(
                        colors: [lit.withValues(alpha: 0), lit, lit, lit.withValues(alpha: 0)],
                        stops: const [0, .3, .7, 1],
                      ),
                    ),
                  ),
                ),
              ),
              Padding(padding: padding, child: child),
            ],
          ),
        ),
      ),
    );
  }
}

/// One tab of the glass tab bar.
class GlassTab {
  const GlassTab(this.icon, this.label, {this.badge = 0});
  final IconData icon;
  final String label;
  final int badge;
}

/// The floating glass tab bar: 64 high, 12 in from the sides, radius 22;
/// the selected tab sits on a brand-tinted tile.
class GlassTabBar extends StatelessWidget {
  const GlassTabBar({super.key, required this.tabs, required this.index, required this.onTap});
  final List<GlassTab> tabs;
  final int index;
  final ValueChanged<int> onTap;

  /// Room content must leave at the bottom so nothing hides behind the bar.
  static double reserve(BuildContext context) => 64 + 8 + 24 + MediaQuery.paddingOf(context).bottom;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final bottom = MediaQuery.paddingOf(context).bottom;
    return Padding(
      padding: EdgeInsets.fromLTRB(12, 0, 12, bottom > 0 ? bottom + 8 : 12),
      child: Glass(
        child: SizedBox(
          height: 52,
          child: Row(
            mainAxisAlignment: MainAxisAlignment.spaceBetween,
            children: [
              for (final (i, t) in tabs.indexed)
                Expanded(
                  child: Semantics(
                    selected: i == index,
                    button: true,
                    label: t.badge > 0 ? '${t.label}, ${t.badge} waiting' : t.label,
                    excludeSemantics: true,
                    child: GestureDetector(
                      behavior: HitTestBehavior.opaque,
                      onTap: () => onTap(i),
                      child: Stack(
                        clipBehavior: Clip.none,
                        alignment: Alignment.center,
                        children: [
                          AnimatedContainer(
                            duration: Motion.base,
                            curve: Motion.curve,
                            width: 64,
                            height: 52,
                            decoration: BoxDecoration(color: i == index ? g.selected : Colors.transparent, borderRadius: BorderRadius.circular(Radii.tile)),
                          ),
                          Column(
                            mainAxisSize: MainAxisSize.min,
                            children: [
                              Icon(t.icon, size: 22, color: i == index ? g.brandText : g.muted),
                              const SizedBox(height: 4),
                              Text(t.label, style: Type.captionStrong.copyWith(color: i == index ? g.brandText : g.muted)),
                            ],
                          ),
                          if (t.badge > 0)
                            Positioned(
                              top: -1,
                              left: null,
                              child: Transform.translate(
                                offset: const Offset(14, 0),
                                child: Container(
                                  height: 18,
                                  constraints: const BoxConstraints(minWidth: 18),
                                  padding: const EdgeInsets.symmetric(horizontal: 4),
                                  alignment: Alignment.center,
                                  decoration: BoxDecoration(color: g.critical, borderRadius: BorderRadius.circular(Radii.pill)),
                                  child: Text('${t.badge}', style: Type.captionStrong.copyWith(color: Colors.white)),
                                ),
                              ),
                            ),
                        ],
                      ),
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

/// A screen's large title row (Display, 72 high, bottom-aligned), with an
/// optional trailing control.
class LargeTitle extends StatelessWidget {
  const LargeTitle(this.title, {super.key, this.trailing});
  final String title;
  final Widget? trailing;

  @override
  Widget build(BuildContext context) => SizedBox(
    height: 72,
    child: Row(
      crossAxisAlignment: CrossAxisAlignment.end,
      children: [
        Expanded(child: Semantics(header: true, child: Text(title, style: Type.display.copyWith(color: context.g.text)))),
        ?trailing,
      ],
    ),
  );
}

/// The pushed-screen header: "‹ Back" in brand on the left, the title in the
/// middle, an optional action on the right (each side 84 wide, 44 high).
class NavHeader extends StatelessWidget {
  const NavHeader({super.key, required this.title, this.back, this.trailing, this.subtitle});
  final String title;
  final String? back;
  final Widget? trailing;
  final Widget? subtitle;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final canPop = Navigator.canPop(context);
    return SizedBox(
      height: subtitle == null ? 44 : 52,
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 16),
        child: Row(
          children: [
            SizedBox(
              width: 84,
              child: canPop
                  ? Semantics(
                      button: true,
                      label: 'Back to ${back ?? 'previous screen'}',
                      excludeSemantics: true,
                      child: GestureDetector(
                        behavior: HitTestBehavior.opaque,
                        onTap: () => Navigator.maybePop(context),
                        child: SizedBox(
                          height: 44,
                          child: Row(
                            children: [
                              Icon(LucideIcons.chevronLeft, size: 24, color: g.brandText),
                              const SizedBox(width: 2),
                              if (back != null) Flexible(child: Text(back!, overflow: TextOverflow.ellipsis, style: Type.body.copyWith(color: g.brandText))),
                            ],
                          ),
                        ),
                      ),
                    )
                  : null,
            ),
            Expanded(
              child: Column(
                mainAxisAlignment: MainAxisAlignment.center,
                children: [
                  Text(title, maxLines: 1, overflow: TextOverflow.ellipsis, textAlign: TextAlign.center, style: Type.bodyStrong.copyWith(color: g.text)),
                  ?subtitle,
                ],
              ),
            ),
            SizedBox(width: 84, child: Align(alignment: Alignment.centerRight, child: trailing)),
          ],
        ),
      ),
    );
  }
}

/// A 36 (or 32) square tile with a tinted fill and an icon: the leading mark
/// of rows in Needs you, Recent and lists.
class IconTile extends StatelessWidget {
  const IconTile(this.icon, {super.key, required this.color, this.size = 36, this.iconSize = 20, this.alpha = .12});
  final IconData icon;
  final Color color;
  final double size, iconSize, alpha;

  @override
  Widget build(BuildContext context) => Container(
    width: size,
    height: size,
    alignment: Alignment.center,
    decoration: BoxDecoration(color: color.withValues(alpha: alpha), borderRadius: BorderRadius.circular(Radii.sm)),
    child: Icon(icon, size: iconSize, color: color),
  );
}

/// A small mono tag on surface/2 ("~/gubern", "Sonnet 5.5").
class Tag extends StatelessWidget {
  const Tag(this.text, {super.key, this.icon, this.mono = true, this.color});
  final String text;
  final IconData? icon;
  final bool mono;
  final Color? color;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 4),
      decoration: BoxDecoration(color: g.surfaceHigh, borderRadius: BorderRadius.circular(Radii.xs)),
      child: Row(
        mainAxisSize: MainAxisSize.min,
        children: [
          if (icon != null) ...[Icon(icon, size: 14, color: color ?? g.secondary), const SizedBox(width: 6)],
          Flexible(
            child: Text(
              text,
              overflow: TextOverflow.ellipsis,
              style: (mono ? Type.codeSmall : Type.captionStrong).copyWith(color: color ?? g.secondary),
            ),
          ),
        ],
      ),
    );
  }
}

/// One row of a [ContextTable].
class ContextRow {
  const ContextRow(this.label, this.value, {this.mono = false, this.icon, this.color, this.onTap, this.trailing});
  final String label, value;
  final bool mono;
  final IconData? icon;
  final Color? color;
  final VoidCallback? onTap;
  final Widget? trailing;
}

/// Label / value rows in a card, divided by hairlines (the review screen's
/// "Where", settings detail rows).
class ContextTable extends StatelessWidget {
  const ContextTable(this.rows, {super.key, this.labelWidth = 88});
  final List<ContextRow> rows;
  final double labelWidth;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Container(
      padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 6),
      decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.lg), border: Border.all(color: g.border)),
      child: Column(
        children: [
          for (final (i, r) in rows.indexed)
            GestureDetector(
              behavior: HitTestBehavior.opaque,
              onTap: r.onTap,
              child: Container(
                constraints: const BoxConstraints(minHeight: 44),
                padding: const EdgeInsets.symmetric(vertical: 10),
                decoration: BoxDecoration(border: i == 0 ? null : Border(top: BorderSide(color: g.border))),
                child: Row(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    SizedBox(width: labelWidth, child: Text(r.label, style: Type.callout.copyWith(color: g.muted))),
                    const SizedBox(width: 12),
                    if (r.icon != null) ...[
                      Padding(padding: const EdgeInsets.only(top: 2), child: Icon(r.icon, size: 14, color: r.color ?? g.text)),
                      const SizedBox(width: 6),
                    ],
                    Expanded(
                      child: Padding(
                        padding: EdgeInsets.only(top: r.mono ? 1 : 0),
                        child: Text(
                          r.value,
                          style: (r.mono ? Type.codeSmall : Type.callout).copyWith(color: r.color ?? (r.onTap != null ? g.brandText : g.text)),
                        ),
                      ),
                    ),
                    ?r.trailing,
                  ],
                ),
              ),
            ),
        ],
      ),
    );
  }
}

/// A segmented control: surface/2 track, the selected segment raised on
/// surface/3 (Inbox: Approvals · Alerts · Activity).
class Segments extends StatelessWidget {
  const Segments({super.key, required this.labels, required this.index, required this.onChanged});
  final List<String> labels;
  final int index;
  final ValueChanged<int> onChanged;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Container(
      height: 36,
      padding: const EdgeInsets.all(3),
      decoration: BoxDecoration(color: g.surfaceHigh, borderRadius: BorderRadius.circular(Radii.code), border: Border.all(color: g.border)),
      child: Row(
        children: [
          for (final (i, l) in labels.indexed)
            Expanded(
              child: Semantics(
                selected: i == index,
                button: true,
                child: GestureDetector(
                  behavior: HitTestBehavior.opaque,
                  onTap: () {
                    if (i == index) return;
                    HapticFeedback.selectionClick();
                    onChanged(i);
                  },
                  child: AnimatedContainer(
                    duration: Motion.fast,
                    alignment: Alignment.center,
                    decoration: BoxDecoration(color: i == index ? g.surface3 : Colors.transparent, borderRadius: BorderRadius.circular(Radii.sm)),
                    child: Text(l, style: (i == index ? Type.calloutStrong : Type.callout).copyWith(color: i == index ? g.text : g.muted)),
                  ),
                ),
              ),
            ),
        ],
      ),
    );
  }
}

/// Text that mixes sans and inline code: segments wrapped in `backticks`
/// render in Fira Code a size smaller, as the design does for paths,
/// commands and numbers inside sentences.
class MixedText extends StatelessWidget {
  const MixedText(this.text, {super.key, required this.style, this.maxLines, this.codeDelta = 2});
  final String text;
  final TextStyle style;
  final int? maxLines;
  final double codeDelta;

  @override
  Widget build(BuildContext context) {
    final parts = text.split('`');
    final size = style.fontSize ?? 16;
    return Text.rich(
      TextSpan(
        style: style,
        children: [
          for (final (i, p) in parts.indexed)
            if (p.isNotEmpty)
              TextSpan(text: p, style: i.isOdd ? TextStyle(fontFamily: monoFamily, fontSize: size - codeDelta, fontWeight: FontWeight.w400) : null),
        ],
      ),
      maxLines: maxLines,
      overflow: maxLines == null ? null : TextOverflow.ellipsis,
    );
  }
}
