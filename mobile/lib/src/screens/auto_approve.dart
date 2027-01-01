import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:lucide_icons_flutter/lucide_icons.dart';

import '../hub.dart';
import '../ui/kit.dart';
import '../ui/theme.dart';

/// The warning shown on Home, the Inbox and Settings while the owner's
/// auto-approve switch is on (decision D-AUTO1): every action runs without
/// asking. The phone can't turn it on (that happens at the PC) but can
/// always turn it off, here, in one tap.
class AutoApproveBanner extends StatefulWidget {
  const AutoApproveBanner({super.key, required this.hub, this.compact = false});
  final Hub hub;

  /// The Settings row form: no outer margin.
  final bool compact;

  @override
  State<AutoApproveBanner> createState() => _AutoApproveBannerState();
}

class _AutoApproveBannerState extends State<AutoApproveBanner> {
  bool _busy = false;

  Future<void> _off() async {
    setState(() => _busy = true);
    try {
      await widget.hub.turnOffAutoApprove();
      HapticFeedback.mediumImpact();
      if (mounted) ScaffoldMessenger.of(context).showSnackBar(const SnackBar(content: Text('Auto-approve is off. Approvals ask you again.')));
    } catch (_) {
      HapticFeedback.heavyImpact();
      if (mounted) ScaffoldMessenger.of(context).showSnackBar(const SnackBar(content: Text("Couldn't turn it off. Check the connection and try again.")));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final a = widget.hub.autoApprove;
    if (a == null || !a.enabled) return const SizedBox.shrink();
    final count = a.decided == 0 ? '' : ' ${a.decided} approved automatically so far.';
    return Semantics(
      container: true,
      liveRegion: true,
      child: Container(
        margin: widget.compact ? EdgeInsets.zero : const EdgeInsets.only(bottom: 20),
        padding: const EdgeInsets.fromLTRB(14, 14, 14, 12),
        decoration: BoxDecoration(
          color: Color.alphaBlend(g.critical.withValues(alpha: .12), g.surface),
          borderRadius: BorderRadius.circular(Radii.lg),
          border: Border.all(color: g.critical.withValues(alpha: .45)),
          boxShadow: [BoxShadow(color: g.critical.withValues(alpha: g.ambient ? .18 : .08), blurRadius: 18, spreadRadius: -6)],
        ),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Row(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                IconTile(LucideIcons.zap, color: g.critical, size: 36, iconSize: 18, alpha: .18),
                const SizedBox(width: 12),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text('Auto-approve is on', style: Type.bodyStrong.copyWith(color: g.critical)),
                      const SizedBox(height: 2),
                      Text(
                        'Routine actions run without asking you, decided as you; shell commands still ask.$count',
                        style: Type.callout.copyWith(color: g.secondary),
                      ),
                    ],
                  ),
                ),
              ],
            ),
            const SizedBox(height: 12),
            SizedBox(
              height: 44,
              child: OutlinedButton.icon(
                onPressed: _busy ? null : () => unawaited(_off()),
                style: OutlinedButton.styleFrom(
                  foregroundColor: g.critical,
                  side: BorderSide(color: g.critical.withValues(alpha: .6)),
                  shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(Radii.md)),
                ),
                icon: _busy ? SizedBox(width: 16, height: 16, child: CircularProgressIndicator(strokeWidth: 2, color: g.critical)) : const Icon(LucideIcons.shieldCheck, size: 18),
                label: Text(_busy ? 'Turning off…' : 'Turn off auto-approve', style: Type.calloutStrong),
              ),
            ),
          ],
        ),
      ),
    );
  }
}
