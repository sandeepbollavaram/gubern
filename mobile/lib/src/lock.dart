import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:lucide_icons_flutter/lucide_icons.dart';

import 'credential_store.dart';
import 'stepup.dart';
import 'ui/brand.dart';
import 'ui/kit.dart';
import 'ui/theme.dart';

/// What this phone's own unlock is called, for the words on screen: an
/// iPhone has Face ID, an Android phone a fingerprint (owner's real-device
/// finding, OnePlus Nord CE4: "Face ID" read wrong there).
String get unlockName => defaultTargetPlatform == TargetPlatform.iOS ? 'Face ID' : 'fingerprint';

/// [unlockName] with its fallback: "Face ID or passcode" / "fingerprint or
/// screen lock".
String get unlockOrPin => defaultTargetPlatform == TargetPlatform.iOS ? 'Face ID or passcode' : 'fingerprint or screen lock';

/// When Gubern locks itself after leaving the foreground (Settings → Lock
/// Gubern). Unlocking asks for Face ID, a fingerprint or the device PIN
/// through the same hardware key that signs approvals, so no extra
/// biometric library is needed and nothing is sent anywhere.
enum LockAfter {
  off('Off', null),
  immediately('Immediately', Duration.zero),
  oneMinute('After 1 min', Duration(minutes: 1)),
  fiveMinutes('After 5 min', Duration(minutes: 5));

  const LockAfter(this.label, this.delay);
  final String label;
  final Duration? delay;

  static LockAfter parse(String? s) => LockAfter.values.where((l) => l.name == s).firstOrNull ?? LockAfter.off;
}

/// Holds the lock setting and whether the app is locked now.
class LockController extends ChangeNotifier with WidgetsBindingObserver {
  LockController(this.store);
  final CredentialStore store;

  LockAfter after = LockAfter.off;
  bool locked = false;
  DateTime? _left;

  Future<void> load() async {
    after = LockAfter.parse(await store.pref('lock').catchError((_) => null));
    // A cold start counts as coming back after a long time.
    locked = after != LockAfter.off;
    WidgetsBinding.instance.addObserver(this);
    notifyListeners();
  }

  Future<void> set(LockAfter v) async {
    after = v;
    notifyListeners();
    await store.setPref('lock', v.name);
  }

  void unlock() {
    locked = false;
    notifyListeners();
  }

  @override
  void didChangeAppLifecycleState(AppLifecycleState state) {
    if (state == AppLifecycleState.paused || state == AppLifecycleState.hidden) {
      _left ??= DateTime.now();
    } else if (state == AppLifecycleState.resumed) {
      final left = _left;
      _left = null;
      final d = after.delay;
      if (d != null && left != null && DateTime.now().difference(left) >= d && !locked) {
        locked = true;
        notifyListeners();
      }
    }
  }

  @override
  void dispose() {
    WidgetsBinding.instance.removeObserver(this);
    super.dispose();
  }
}

/// The lock screen (Figma "App lock"): the mark, "Unlock Gubern", and the
/// system's own Face ID / fingerprint / PIN prompt.
class LockScreen extends StatefulWidget {
  const LockScreen({super.key, required this.deviceKey, required this.onUnlocked, this.waiting = 0});
  final DeviceKey deviceKey;
  final VoidCallback onUnlocked;
  final int waiting;

  @override
  State<LockScreen> createState() => _LockScreenState();
}

class _LockScreenState extends State<LockScreen> {
  bool _asking = false;
  String? _error;

  @override
  void initState() {
    super.initState();
    WidgetsBinding.instance.addPostFrameCallback((_) => unawaited(_unlock()));
  }

  Future<void> _unlock() async {
    if (_asking) return;
    setState(() => (_asking = true, _error = null));
    try {
      // A local signature proves presence; the result is discarded.
      await widget.deviceKey.sign('gubern-unlock\n${DateTime.now().microsecondsSinceEpoch}', reason: 'Unlock Gubern');
      widget.onUnlocked();
    } catch (e) {
      if (mounted) setState(() => _error = e.toString().contains('cancel') ? null : "Couldn't confirm it's you. Try again.");
    } finally {
      if (mounted) setState(() => _asking = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Scaffold(
      body: Ambient(
        child: SafeArea(
          child: Center(
            child: Padding(
              padding: const EdgeInsets.symmetric(horizontal: 32),
              child: Column(
                mainAxisSize: MainAxisSize.min,
                children: [
                  Opacity(opacity: .75, child: GubernMark(size: 56, color: g.secondary)),
                  const SizedBox(height: 16),
                  Text('Unlock Gubern', style: Type.title2.copyWith(color: g.secondary)),
                  if (widget.waiting > 0) ...[
                    const SizedBox(height: 8),
                    Text('${widget.waiting} waiting for you', style: Type.callout.copyWith(color: g.muted)),
                  ],
                  if (_error != null) ...[
                    const SizedBox(height: 16),
                    Text(_error!, textAlign: TextAlign.center, style: Type.callout.copyWith(color: g.warnText)),
                  ],
                  const SizedBox(height: 32),
                  if (!_asking)
                    OutlinedButton.icon(
                      style: OutlinedButton.styleFrom(minimumSize: const Size(200, 48)),
                      onPressed: _unlock,
                      icon: const Icon(LucideIcons.scanFace, size: 20),
                      label: const Text('Unlock'),
                    ),
                ],
              ),
            ),
          ),
        ),
      ),
    );
  }
}
