import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:lucide_icons_flutter/lucide_icons.dart';

import '../hub.dart';
import '../ui/kit.dart';
import '../ui/theme.dart';

/// The emergency stop on the phone (decisions D12 and D42). The phone can
/// stop all agent work in one confirmed tap; it can never release the stop,
/// since only a person at the computer can (the server refuses a paired
/// device). While the stop is on, Home and the Inbox say so.
class EmergencyStopBanner extends StatelessWidget {
  const EmergencyStopBanner({super.key, required this.hub});
  final Hub hub;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final e = hub.emergency;
    if (e == null || !e.stopped) return const SizedBox.shrink();
    final who = e.by.isEmpty ? '' : ' Stopped by ${e.by}.';
    final why = e.reason.isEmpty ? '' : ' “${e.reason}”';
    return Semantics(
      container: true,
      liveRegion: true,
      child: Container(
        margin: const EdgeInsets.only(bottom: 20),
        padding: const EdgeInsets.all(14),
        decoration: BoxDecoration(
          color: Color.alphaBlend(g.critical.withValues(alpha: .14), g.surface),
          borderRadius: BorderRadius.circular(Radii.lg),
          border: Border.all(color: g.critical.withValues(alpha: .5)),
        ),
        child: Row(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            IconTile(LucideIcons.octagonX, color: g.critical, size: 36, iconSize: 18, alpha: .18),
            const SizedBox(width: 12),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text('Emergency stop is on', style: Type.bodyStrong.copyWith(color: g.critical)),
                  const SizedBox(height: 2),
                  Text(
                    'No agent work runs until a person releases it at the computer.$who$why',
                    style: Type.callout.copyWith(color: g.secondary),
                  ),
                ],
              ),
            ),
          ],
        ),
      ),
    );
  }
}

/// The "Stop all agents" control, in Settings. Shown only when the server
/// has the stop and this phone may decide approvals.
class EmergencyStopButton extends StatefulWidget {
  const EmergencyStopButton({super.key, required this.hub});
  final Hub hub;

  @override
  State<EmergencyStopButton> createState() => _EmergencyStopButtonState();
}

class _EmergencyStopButtonState extends State<EmergencyStopButton> {
  bool _busy = false;

  Future<void> _stop() async {
    final ok = await showDialog<bool>(
      context: context,
      builder: (context) => AlertDialog(
        title: const Text('Stop all agent work?'),
        content: const Text(
          'Every running agent is cancelled and every approval waiting on a person is rejected. '
          'Nothing new runs until a person releases the stop at the computer.',
        ),
        actions: [
          TextButton(onPressed: () => Navigator.pop(context, false), child: const Text('Cancel')),
          TextButton(
            onPressed: () => Navigator.pop(context, true),
            style: TextButton.styleFrom(foregroundColor: context.g.critical),
            child: const Text('Stop everything'),
          ),
        ],
      ),
    );
    if (ok != true || !mounted) return;
    setState(() => _busy = true);
    try {
      await widget.hub.stopAllAgents(reason: 'from the phone');
      HapticFeedback.heavyImpact();
      if (mounted) ScaffoldMessenger.of(context).showSnackBar(const SnackBar(content: Text('All agent work is stopped.')));
    } catch (_) {
      HapticFeedback.heavyImpact();
      if (mounted) ScaffoldMessenger.of(context).showSnackBar(const SnackBar(content: Text("Couldn't stop the agents. Check the connection and try again.")));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final hub = widget.hub;
    final e = hub.emergency;
    if (e == null || e.stopped || !(hub.me?.can('approvals:decide') ?? false)) return const SizedBox.shrink();
    return Padding(
      padding: const EdgeInsets.only(bottom: 20),
      child: SizedBox(
        height: 48,
        child: OutlinedButton.icon(
          onPressed: _busy ? null : () => unawaited(_stop()),
          style: OutlinedButton.styleFrom(
            foregroundColor: g.critical,
            side: BorderSide(color: g.critical.withValues(alpha: .6)),
            shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(Radii.md)),
          ),
          icon: _busy ? SizedBox(width: 16, height: 16, child: CircularProgressIndicator(strokeWidth: 2, color: g.critical)) : const Icon(LucideIcons.octagonX, size: 18),
          label: Text(_busy ? 'Stopping…' : 'Stop all agents', style: Type.calloutStrong),
        ),
      ),
    );
  }
}
