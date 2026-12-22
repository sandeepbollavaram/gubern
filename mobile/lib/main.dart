import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import 'src/api.dart';
import 'src/app_screens.dart';
import 'src/credential_store.dart';
import 'src/lock.dart';
import 'src/stepup.dart';
import 'src/ui/kit.dart';
import 'src/ui/theme.dart';

// Gubern mobile (docs/design/mobile-app.md): pair with a Gubern server, chat
// with agents, watch runs live, follow the system, and approve risky actions
// with the phone's hardware key. Not for release until pairing, storage and
// revocation are verified on real devices.
void main() {
  WidgetsFlutterBinding.ensureInitialized();
  runApp(GubernApp(store: CredentialStore(PlatformSecureStore()), deviceKey: const HardwareDeviceKey()));
}

class GubernApp extends StatefulWidget {
  const GubernApp({super.key, required this.store, required this.deviceKey});
  final CredentialStore store;
  final DeviceKey deviceKey;

  @override
  State<GubernApp> createState() => _GubernAppState();
}

class _GubernAppState extends State<GubernApp> {
  GubernApi? _api;
  bool _loading = true;
  bool _onboarded = true;

  /// The intro plays once, on the very first launch.
  bool _intro = false;

  /// The intro ended a moment ago: its mark flies into onboarding.
  bool _fromIntro = false;
  final _themeMode = ValueNotifier(ThemeMode.dark);
  late final LockController _lock = LockController(widget.store);

  @override
  void initState() {
    super.initState();
    unawaited(_load());
  }

  Future<void> _load() async {
    final c = await widget.store.load();
    final pref = await widget.store.pref('theme').catchError((_) => null);
    _themeMode.value = ThemeMode.values.where((m) => m.name == pref).firstOrNull ?? ThemeMode.dark;
    _onboarded = c != null || (await widget.store.pref('onboarded').catchError((_) => null)) == '1';
    await _lock.load();
    if (!mounted) return;
    setState(() {
      _api = c == null ? null : GubernApi(c, widget.store);
      _intro = !_onboarded;
      _loading = false;
    });
  }

  void _paired(GubernApi api) => setState(() {
    _api = api;
    _lock.unlock();
  });

  void _finishOnboarding() {
    unawaited(widget.store.setPref('onboarded', '1'));
    setState(() => _onboarded = true);
  }

  void _unpaired() {
    if (mounted) setState(() => _api = null);
  }

  @override
  void dispose() {
    _themeMode.dispose();
    _lock.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    return ValueListenableBuilder<ThemeMode>(
      valueListenable: _themeMode,
      builder: (context, mode, _) => MaterialApp(
        title: 'Gubern',
        debugShowCheckedModeBanner: false,
        theme: buildTheme(Brightness.light),
        darkTheme: buildTheme(Brightness.dark),
        themeMode: mode,
        themeAnimationDuration: Motion.slow,
        builder: (context, child) {
          final dark = Theme.of(context).brightness == Brightness.dark;
          return AnnotatedRegion<SystemUiOverlayStyle>(
            value: (dark ? SystemUiOverlayStyle.light : SystemUiOverlayStyle.dark).copyWith(
              statusBarColor: Colors.transparent,
              systemNavigationBarColor: context.g.rail,
            ),
            // The app lock sits above every screen, so nothing behind it
            // shows and nothing open is lost.
            child: ListenableBuilder(
              listenable: _lock,
              builder: (context, _) => Stack(
                children: [
                  child!,
                  if (_lock.locked && _api != null && !_loading)
                    Positioned.fill(child: LockScreen(deviceKey: widget.deviceKey, onUnlocked: _lock.unlock)),
                ],
              ),
            ),
          );
        },
        home: AnimatedSwitcher(
          // Later launches open with a short fade; the intro hands over more slowly.
          duration: _intro || (!_onboarded && _api == null) ? Motion.slow : const Duration(milliseconds: 200),
          switchInCurve: Motion.curve,
          transitionBuilder: (child, a) => FadeTransition(
            opacity: a,
            child: ScaleTransition(scale: Tween(begin: .98, end: 1.0).animate(a), child: child),
          ),
          child: _loading
              ? const Scaffold(key: ValueKey('blank'), body: Ambient(child: SizedBox.expand()))
              : _intro
              ? LaunchScreen(key: const ValueKey('intro'), onDone: () => setState(() {
                  _intro = false;
                  _fromIntro = true;
                }))
              : _api == null && !_onboarded
              ? OnboardingScreen(key: const ValueKey('onboarding'), onDone: _finishOnboarding, fromIntro: _fromIntro)
              : _api == null
              ? PairScreen(key: const ValueKey('pair'), store: widget.store, deviceKey: widget.deviceKey, onPaired: _paired)
              : AppShell(key: ValueKey(_api), api: _api!, deviceKey: widget.deviceKey, onUnpaired: _unpaired, themeMode: _themeMode, lock: _lock),
        ),
      ),
    );
  }
}
