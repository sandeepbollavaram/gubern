import 'dart:async';
import 'dart:math' as math;

import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:lucide_icons_flutter/lucide_icons.dart';

import '../api.dart';
import '../lock.dart';
import '../ui/brand.dart';
import '../ui/kit.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'auto_approve.dart';
import 'emergency_stop.dart';
import 'shell.dart';

/// This app's version (pubspec.yaml).
const appVersion = '0.1.0';

const _repo = 'github.com/sandeepbollavaram/gubern';

/// Settings, the profile screen. Built from phone-app patterns on 21st.dev
/// (owner's direction, 2026-11-14): a profile hero with the person, a
/// verified mark and a stats row; the computer this phone is connected to
/// under a glowing emblem; grouped rows with icon tiles and a subtitle;
/// sliding segmented controls; a checklist of what the phone may do; a red
/// sign-out row; and a brand footer. Everything shown comes from the server
/// or this phone; nothing is made up (a phone has no "role", so none is
/// shown: its scopes say what it may do).
class SettingsScreen extends StatefulWidget {
  const SettingsScreen({super.key, required this.scope});
  final AppScope scope;
  @override
  State<SettingsScreen> createState() => _SettingsScreenState();
}

class _SettingsScreenState extends State<SettingsScreen> {
  List<DeviceInfo>? _devices;
  StatusInfo? _status;

  @override
  void initState() {
    super.initState();
    unawaited(_loadDevices());
    unawaited(
      widget.scope.api.status().then((s) {
        if (mounted) setState(() => _status = s);
      }).catchError((_) {}),
    );
  }

  Future<void> _loadDevices() async {
    try {
      final d = await widget.scope.api.devices();
      if (mounted) setState(() => _devices = d.where((x) => !x.revoked).toList());
    } catch (_) {
      if (mounted) setState(() => _devices = const []);
    }
  }

  Future<void> _unpair() async {
    final g = context.g;
    final sure = await showDialog<bool>(
      context: context,
      builder: (d) => AlertDialog(
        title: Text('Sign out of this server?', style: Type.headline.copyWith(color: g.text)),
        content: Text("This phone's key is deleted and it stops receiving approvals. You'll need a new code from the dashboard to pair again.", style: Type.callout.copyWith(color: g.secondary)),
        actions: [
          TextButton(onPressed: () => Navigator.pop(d, false), child: const Text('Cancel')),
          TextButton(onPressed: () => Navigator.pop(d, true), child: Text('Sign out', style: TextStyle(color: g.critical))),
        ],
      ),
    );
    if (sure != true || !mounted) return;
    final s = widget.scope;
    await s.api.store.wipe();
    await s.deviceKey.delete();
    if (mounted) Navigator.of(context).popUntil((r) => r.isFirst);
    s.onUnpaired();
  }

  Future<void> _remove(DeviceInfo d) async {
    final g = context.g;
    final sure = await showDialog<bool>(
      context: context,
      builder: (c) => AlertDialog(
        title: Text('Remove ${d.label.isEmpty ? 'this device' : d.label}?', style: Type.headline.copyWith(color: g.text)),
        content: Text('It stops receiving approvals at once and has to be paired again.', style: Type.callout.copyWith(color: g.secondary)),
        actions: [
          TextButton(onPressed: () => Navigator.pop(c, false), child: const Text('Cancel')),
          TextButton(onPressed: () => Navigator.pop(c, true), child: Text('Remove', style: TextStyle(color: g.critical))),
        ],
      ),
    );
    if (sure != true) return;
    try {
      await widget.scope.api.revokeDevice(d.id);
      HapticFeedback.mediumImpact();
      await _loadDevices();
    } catch (e) {
      if (mounted) ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(e is ApiException && e.status == 403 ? "This phone isn't allowed to remove devices." : "Couldn't remove it.")));
    }
  }

  void _copyRepo() {
    Clipboard.setData(const ClipboardData(text: 'https://$_repo'));
    HapticFeedback.selectionClick();
    ScaffoldMessenger.of(context).showSnackBar(const SnackBar(content: Text('Link copied')));
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final s = widget.scope;
    final c = s.api.creds;
    final lock = s.lock;
    var i = 0;
    Widget stag(Widget w) => FadeSlideIn.indexed(i++, child: Padding(padding: const EdgeInsets.only(bottom: 26), child: w));
    return Scaffold(
      body: Ambient(
        child: SafeArea(
          bottom: false,
          child: Column(
            children: [
              const NavHeader(title: 'Settings', back: 'Home'),
              Expanded(
                child: ListenableBuilder(
                  listenable: s.hub,
                  builder: (context, _) {
                    final me = s.hub.me;
                    return ListView(
                      padding: EdgeInsets.fromLTRB(16, 8, 16, 60 + MediaQuery.paddingOf(context).bottom),
                      children: [
                        stag(
                          _ProfileHero(
                            me: me,
                            online: s.hub.online,
                            machine: _status?.machineName ?? '',
                            host: c?.server.host ?? '',
                            version: _status?.version ?? '',
                            pinned: c?.fingerprint != null,
                            fingerprint: c?.fingerprint,
                            devices: _devices?.length,
                            lockLabel: lock?.after.short,
                          ),
                        ),
                        if (s.hub.autoApprove?.enabled ?? false) stag(AutoApproveBanner(hub: s.hub, compact: true)),
                        stag(EmergencyStopBanner(hub: s.hub)),
                        stag(EmergencyStopButton(hub: s.hub)),
                        stag(
                          _Group(
                            label: 'Security',
                            children: [
                              _Row(
                                icon: defaultTargetPlatform == TargetPlatform.iOS ? LucideIcons.scanFace : LucideIcons.fingerprintPattern,
                                tint: g.ok,
                                title: 'Require $unlockName to approve',
                                subtitle: "Always on. The key that signs lives in this phone's secure hardware.",
                                trailing: Tooltip(
                                  message: 'Always on: the signing key asks for it',
                                  child: Semantics(label: 'Require $unlockName to approve, always on', child: const ExcludeSemantics(child: Switch(value: true, onChanged: null))),
                                ),
                              ),
                              if (s.hub.autoApprove?.available ?? false)
                                _Row(
                                  icon: s.hub.autoApprove!.enabled ? LucideIcons.zap : LucideIcons.shieldCheck,
                                  tint: s.hub.autoApprove!.enabled ? g.critical : g.ok,
                                  title: 'Auto-approve',
                                  subtitle: s.hub.autoApprove!.enabled
                                      ? 'On: actions run without asking. Turn it off above.'
                                      : 'Off: every action asks you. Only the owner can turn it on, at the computer.',
                                  trailing: _Pill(s.hub.autoApprove!.enabled ? 'On' : 'Off', color: s.hub.autoApprove!.enabled ? g.critical : g.ok),
                                ),
                              if (lock != null)
                                ListenableBuilder(
                                  listenable: lock,
                                  builder: (context, _) => _Row(
                                    icon: LucideIcons.lock,
                                    tint: g.brandText,
                                    title: 'Lock Gubern',
                                    subtitle: lock.after == LockAfter.off ? 'Opens without asking' : 'Asks for your $unlockOrPin ${lock.after.label.toLowerCase()}',
                                    below: _Segmented<LockAfter>(
                                      values: LockAfter.values,
                                      selected: lock.after,
                                      label: (v) => v.short,
                                      semantic: (v) => 'Lock ${v.label}',
                                      onChanged: (v) => unawaited(lock.set(v)),
                                    ),
                                  ),
                                ),
                            ],
                          ),
                        ),
                        stag(
                          _Group(
                            label: 'Paired devices',
                            count: _devices?.length,
                            children: [
                              if (_devices == null)
                                const Padding(padding: EdgeInsets.all(16), child: Column(children: [Skeleton(), SizedBox(height: 10), Skeleton(width: 160)]))
                              else if (_devices!.isEmpty)
                                _Row(icon: LucideIcons.smartphone, tint: g.muted, title: 'No devices to show', subtitle: "This phone can't list devices.")
                              else
                                for (final d in _devices!)
                                  _Row(
                                    icon: LucideIcons.smartphone,
                                    tint: d.id == c?.deviceId ? g.ok : g.secondary,
                                    title: d.label.isEmpty ? d.id : d.label,
                                    subtitle: d.lastSeenAt == null ? 'Paired ${ago(d.createdAt)}' : 'Last used ${ago(d.lastSeenAt!)}',
                                    trailing: d.id == c?.deviceId
                                        ? _Pill('This phone', color: g.ok)
                                        : TextButton(onPressed: () => _remove(d), child: Text('Remove', style: Type.calloutStrong.copyWith(color: g.critical))),
                                  ),
                            ],
                          ),
                        ),
                        if (me != null && me.scopes.isNotEmpty)
                          stag(
                            _Group(
                              label: 'What this phone may do',
                              children: [Padding(padding: const EdgeInsets.fromLTRB(16, 14, 16, 14), child: _Permissions(me.scopes))],
                            ),
                          ),
                        stag(
                          ValueListenableBuilder<ThemeMode>(
                            valueListenable: s.themeMode,
                            builder: (_, mode, _) {
                              void pick(ThemeMode v) {
                                if (v == mode) return;
                                HapticFeedback.selectionClick();
                                s.themeMode.value = v;
                                unawaited(s.api.store.setPref('theme', v.name));
                              }

                              final effectiveDark = mode == ThemeMode.dark || (mode == ThemeMode.system && MediaQuery.platformBrightnessOf(context) == Brightness.dark);
                              return _Group(
                                label: 'Appearance',
                                children: [
                                  _Row(
                                    icon: LucideIcons.sunMoon,
                                    tint: g.ai,
                                    title: 'Theme',
                                    subtitle: mode == ThemeMode.system ? 'Follows this phone' : (mode == ThemeMode.dark ? 'Always dark' : 'Always light'),
                                    below: Column(
                                      children: [
                                        _Segmented<ThemeMode>(
                                          values: const [ThemeMode.system, ThemeMode.dark, ThemeMode.light],
                                          selected: mode,
                                          label: (v) => switch (v) { ThemeMode.system => 'System', ThemeMode.dark => 'Dark', ThemeMode.light => 'Light' },
                                          icon: (v) => switch (v) { ThemeMode.system => LucideIcons.smartphone, ThemeMode.dark => LucideIcons.moon, ThemeMode.light => LucideIcons.sun },
                                          onChanged: pick,
                                        ),
                                        const SizedBox(height: 14),
                                        Row(
                                          children: [
                                            Expanded(child: _ThemePreview(dark: true, selected: effectiveDark, onTap: () => pick(ThemeMode.dark))),
                                            const SizedBox(width: 12),
                                            Expanded(child: _ThemePreview(dark: false, selected: !effectiveDark, onTap: () => pick(ThemeMode.light))),
                                          ],
                                        ),
                                      ],
                                    ),
                                  ),
                                ],
                              );
                            },
                          ),
                        ),
                        stag(
                          _Group(
                            label: 'About',
                            children: [
                              _Row(icon: LucideIcons.smartphone, tint: g.secondary, title: 'App version', value: appVersion),
                              _Row(icon: LucideIcons.server, tint: g.secondary, title: 'Server version', value: (_status?.version ?? '').isEmpty ? '–' : _status!.version),
                              _Row(icon: LucideIcons.code, tint: g.secondary, title: 'Gubern is open source', subtitle: _repo, mono: true, trailing: Icon(LucideIcons.copy, size: 16, color: g.muted), onTap: _copyRepo),
                              _Row(
                                icon: LucideIcons.scrollText,
                                tint: g.secondary,
                                title: 'Licenses',
                                trailing: Icon(LucideIcons.chevronRight, size: 18, color: g.muted),
                                onTap: () => showLicensePage(context: context, applicationName: 'Gubern', applicationVersion: appVersion, applicationIcon: const Padding(padding: EdgeInsets.all(12), child: GubernMark(size: 48))),
                              ),
                            ],
                          ),
                        ),
                        stag(
                          _Group(
                            tint: g.critical,
                            children: [
                              _Row(
                                icon: LucideIcons.logOut,
                                tint: g.critical,
                                title: 'Sign out of this server',
                                titleColor: g.critical,
                                subtitle: 'This phone stops receiving approvals until you pair it again.',
                                onTap: _unpair,
                              ),
                            ],
                          ),
                        ),
                        FadeSlideIn.indexed(i++, child: const _Footer()),
                      ],
                    );
                  },
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

extension on LockAfter {
  /// The label in the segmented control, short enough for four in a row.
  String get short => switch (this) {
    LockAfter.off => 'Off',
    LockAfter.immediately => 'Now',
    LockAfter.oneMinute => '1 min',
    LockAfter.fiveMinutes => '5 min',
  };
}

// ---------------------------------------------------------------------------
// Profile hero
// ---------------------------------------------------------------------------

/// The person and the computer: an avatar on a lit ring with a live dot,
/// the name with a verified mark, what this phone does for them; then the
/// computer it's connected to (a glowing emblem, its name, address and the
/// pinned-certificate mark) and a row of three real numbers.
class _ProfileHero extends StatelessWidget {
  const _ProfileHero({
    required this.me,
    required this.online,
    required this.machine,
    required this.host,
    required this.version,
    required this.pinned,
    required this.fingerprint,
    required this.devices,
    required this.lockLabel,
  });
  final Me? me;
  final bool online, pinned;
  final String machine, host, version;
  final String? fingerprint, lockLabel;
  final int? devices;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final m = me;
    final name = m == null || m.name.isEmpty ? 'Signed in' : m.name;
    final does = m == null
        ? 'Loading…'
        : m.can('approvals:decide')
        ? 'Approves from this phone'
        : 'Follows work from this phone';
    final status = online ? g.ok : g.warnText;
    return Container(
      decoration: BoxDecoration(
        borderRadius: BorderRadius.circular(Radii.xxl),
        border: Border.all(color: g.border),
        gradient: LinearGradient(
          begin: Alignment.topLeft,
          end: Alignment.bottomRight,
          colors: [Color.alphaBlend(g.brand.withValues(alpha: g.ambient ? .16 : .08), g.surface), g.surface, Color.alphaBlend(g.ok.withValues(alpha: g.ambient ? .06 : .04), g.surface)],
          stops: const [0, .55, 1],
        ),
      ),
      child: ClipRRect(
        borderRadius: BorderRadius.circular(Radii.xxl),
        child: Stack(
          children: [
            // A soft light behind the avatar (the 21st.dev profile card's
            // photo glow, in brand blue).
            Positioned(
              top: -80,
              left: -60,
              child: IgnorePointer(
                child: Container(
                  width: 240,
                  height: 240,
                  decoration: BoxDecoration(shape: BoxShape.circle, gradient: RadialGradient(colors: [g.brand.withValues(alpha: .22), g.brand.withValues(alpha: 0)])),
                ),
              ),
            ),
            Padding(
              padding: const EdgeInsets.fromLTRB(20, 22, 20, 18),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  Row(
                    children: [
                      _Avatar(initial: name.characters.first.toUpperCase(), status: status, live: online),
                      const SizedBox(width: 16),
                      Expanded(
                        child: Column(
                          crossAxisAlignment: CrossAxisAlignment.start,
                          children: [
                            Row(
                              children: [
                                Flexible(child: Text(name, overflow: TextOverflow.ellipsis, style: Type.title2.copyWith(color: g.text))),
                                const SizedBox(width: 6),
                                Semantics(label: 'Verified by this phone\'s key', child: Icon(LucideIcons.badgeCheck, size: 20, color: g.brandText)),
                              ],
                            ),
                            const SizedBox(height: 4),
                            Text(does, style: Type.callout.copyWith(color: g.secondary)),
                          ],
                        ),
                      ),
                    ],
                  ),
                  const SizedBox(height: 20),
                  _MachineTile(machine: machine, host: host, version: version, pinned: pinned, fingerprint: fingerprint, online: online),
                  const SizedBox(height: 16),
                  Row(
                    children: [
                      Expanded(child: _Stat(value: devices == null ? '–' : '$devices', label: devices == 1 ? 'Device' : 'Devices')),
                      _vline(g),
                      Expanded(child: _Stat(value: m == null ? '–' : '${m.scopes.length}', label: 'Permissions')),
                      _vline(g),
                      Expanded(child: _Stat(value: lockLabel ?? '–', label: 'App lock')),
                    ],
                  ),
                ],
              ),
            ),
          ],
        ),
      ),
    );
  }

  static Widget _vline(GubernColors g) => Container(width: 1, height: 28, color: g.divider);
}

class _Stat extends StatelessWidget {
  const _Stat({required this.value, required this.label});
  final String value, label;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Semantics(
      label: '$label: $value',
      child: ExcludeSemantics(
        child: Column(
          children: [
            AnimatedSwitcher(
              duration: Motion.base,
              child: Text(value, key: ValueKey(value), style: Type.headline.copyWith(color: g.text)),
            ),
            const SizedBox(height: 2),
            Text(label, style: Type.caption.copyWith(color: g.muted)),
          ],
        ),
      ),
    );
  }
}

/// The computer this phone is connected to, under a glowing emblem.
class _MachineTile extends StatelessWidget {
  const _MachineTile({required this.machine, required this.host, required this.version, required this.pinned, required this.fingerprint, required this.online});
  final String machine, host, version;
  final String? fingerprint;
  final bool pinned, online;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final trust = pinned ? g.ok : g.warnText;
    final fp = fingerprint;
    return Container(
      padding: const EdgeInsets.all(14),
      decoration: BoxDecoration(
        color: g.canvas.withValues(alpha: g.ambient ? .55 : .7),
        borderRadius: BorderRadius.circular(Radii.lg),
        border: Border.all(color: g.border),
      ),
      child: Row(
        children: [
          Container(
            width: 48,
            height: 48,
            alignment: Alignment.center,
            decoration: BoxDecoration(
              shape: BoxShape.circle,
              color: trust.withValues(alpha: .14),
              boxShadow: [BoxShadow(color: trust.withValues(alpha: g.ambient ? .35 : .18), blurRadius: 18, spreadRadius: -2)],
            ),
            child: Icon(LucideIcons.monitor, size: 22, color: trust),
          ),
          const SizedBox(width: 14),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Text(machine.isEmpty ? 'Your computer' : machine, overflow: TextOverflow.ellipsis, style: Type.bodyStrong.copyWith(color: g.text)),
                const SizedBox(height: 2),
                Text([host, if (version.isNotEmpty) 'v$version'].where((x) => x.isNotEmpty).join(' · '), overflow: TextOverflow.ellipsis, style: Type.codeSmall.copyWith(color: g.secondary)),
                const SizedBox(height: 8),
                Wrap(
                  spacing: 6,
                  runSpacing: 6,
                  children: [
                    _Pill(pinned ? 'Encrypted · pinned' : 'Not encrypted', color: trust, icon: pinned ? LucideIcons.shieldCheck : LucideIcons.lockOpen),
                    if (!online) _Pill('Reconnecting', color: g.warnText, icon: LucideIcons.wifiOff),
                    if (fp != null && fp.length >= 8) _Pill('${fp.substring(0, 4)}…${fp.substring(fp.length - 4)}', color: g.secondary, mono: true),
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

/// The initial on a lit ring (brand to green), with a live dot that pulses
/// while the server is reachable. Still under Reduce Motion.
class _Avatar extends StatefulWidget {
  const _Avatar({required this.initial, required this.status, required this.live});
  final String initial;
  final Color status;
  final bool live;

  @override
  State<_Avatar> createState() => _AvatarState();
}

class _AvatarState extends State<_Avatar> with SingleTickerProviderStateMixin {
  late final AnimationController _pulse = AnimationController(vsync: this, duration: const Duration(milliseconds: 1800));

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    _sync();
  }

  @override
  void didUpdateWidget(_Avatar old) {
    super.didUpdateWidget(old);
    _sync();
  }

  void _sync() {
    if (widget.live && !reducedMotion(context)) {
      if (!_pulse.isAnimating) unawaited(_pulse.repeat());
    } else {
      _pulse.stop();
      _pulse.value = 0;
    }
  }

  @override
  void dispose() {
    _pulse.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return SizedBox(
      width: 64,
      height: 64,
      child: Stack(
        clipBehavior: Clip.none,
        children: [
          Container(
            padding: const EdgeInsets.all(2.5),
            decoration: BoxDecoration(shape: BoxShape.circle, gradient: SweepGradient(colors: [g.brand, g.ok, g.ai, g.brand])),
            child: Container(
              padding: const EdgeInsets.all(2.5),
              decoration: BoxDecoration(shape: BoxShape.circle, color: g.surface),
              child: Container(
                alignment: Alignment.center,
                decoration: BoxDecoration(
                  shape: BoxShape.circle,
                  gradient: LinearGradient(begin: Alignment.topLeft, end: Alignment.bottomRight, colors: [g.brand.withValues(alpha: .9), Color.lerp(g.brand, g.ai, .6)!]),
                ),
                child: Text(widget.initial, style: Type.title2.copyWith(color: Colors.white)),
              ),
            ),
          ),
          Positioned(
            right: -1,
            bottom: -1,
            child: AnimatedBuilder(
              animation: _pulse,
              builder: (_, _) {
                final t = _pulse.value;
                return SizedBox(
                  width: 20,
                  height: 20,
                  child: Stack(
                    alignment: Alignment.center,
                    children: [
                      if (t > 0)
                        Transform.scale(
                          scale: 1 + t * 1.1,
                          child: Container(width: 14, height: 14, decoration: BoxDecoration(shape: BoxShape.circle, color: widget.status.withValues(alpha: .45 * (1 - t)))),
                        ),
                      Container(
                        width: 16,
                        height: 16,
                        decoration: BoxDecoration(shape: BoxShape.circle, color: widget.status, border: Border.all(color: g.surface, width: 3)),
                      ),
                    ],
                  ),
                );
              },
            ),
          ),
        ],
      ),
    );
  }
}

// ---------------------------------------------------------------------------
// Groups and rows
// ---------------------------------------------------------------------------

/// A titled group of rows on one rounded card, rows divided by an inset line
/// that starts after the icon tile (as in the 21st.dev settings lists).
class _Group extends StatelessWidget {
  const _Group({this.label, this.count, required this.children, this.tint});
  final String? label;
  final int? count;
  final List<Widget> children;
  final Color? tint;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final t = tint;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        if (label != null) Padding(padding: const EdgeInsets.only(left: 4), child: SectionLabel(label!, count: count)),
        Container(
          decoration: BoxDecoration(
            color: t == null ? g.surface : Color.alphaBlend(t.withValues(alpha: .07), g.surface),
            borderRadius: BorderRadius.circular(Radii.xl),
            border: Border.all(color: t == null ? g.border : t.withValues(alpha: .28)),
          ),
          child: ClipRRect(
            borderRadius: BorderRadius.circular(Radii.xl),
            child: Material(
              type: MaterialType.transparency,
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.stretch,
                children: [
                  for (final (j, w) in children.indexed) ...[
                    if (j > 0) Padding(padding: const EdgeInsets.only(left: 66), child: Divider(color: g.divider, height: 1)),
                    w,
                  ],
                ],
              ),
            ),
          ),
        ),
      ],
    );
  }
}

/// One row: icon tile, title and subtitle, a trailing value or control, and
/// optionally a control below (a segmented choice) aligned with the text.
class _Row extends StatelessWidget {
  const _Row({required this.icon, required this.tint, required this.title, this.subtitle, this.value, this.trailing, this.below, this.onTap, this.titleColor, this.mono = false});
  final IconData icon;
  final Color tint;
  final String title;
  final String? subtitle, value;
  final Widget? trailing, below;
  final VoidCallback? onTap;
  final Color? titleColor;
  final bool mono;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final sub = subtitle;
    final v = value;
    final content = Padding(
      padding: const EdgeInsets.fromLTRB(14, 12, 14, 12),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          ConstrainedBox(
            constraints: const BoxConstraints(minHeight: 40),
            child: Row(
              children: [
                IconTile(icon, color: tint, size: 38, iconSize: 19, alpha: .14),
                const SizedBox(width: 14),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      Text(title, style: Type.bodyStrong.copyWith(color: titleColor ?? g.text)),
                      if (sub != null) ...[
                        const SizedBox(height: 2),
                        Text(sub, style: (mono ? Type.codeSmall : Type.caption).copyWith(color: g.muted)),
                      ],
                    ],
                  ),
                ),
                if (v != null) ...[const SizedBox(width: 8), Text(v, style: Type.codeSmall.copyWith(color: g.secondary))],
                if (trailing != null) ...[const SizedBox(width: 8), trailing!],
              ],
            ),
          ),
          if (below != null) Padding(padding: const EdgeInsets.only(left: 52, top: 12), child: below),
        ],
      ),
    );
    if (onTap == null) return content;
    return InkWell(
      onTap: () {
        HapticFeedback.selectionClick();
        onTap!();
      },
      child: content,
    );
  }
}

/// A small rounded mark: "This phone", "Encrypted · pinned".
class _Pill extends StatelessWidget {
  const _Pill(this.text, {required this.color, this.icon, this.mono = false});
  final String text;
  final Color color;
  final IconData? icon;
  final bool mono;

  @override
  Widget build(BuildContext context) => Container(
    padding: const EdgeInsets.symmetric(horizontal: 9, vertical: 4),
    decoration: BoxDecoration(color: color.withValues(alpha: .12), borderRadius: BorderRadius.circular(Radii.pill), border: Border.all(color: color.withValues(alpha: .22))),
    child: Row(
      mainAxisSize: MainAxisSize.min,
      children: [
        if (icon != null) ...[Icon(icon, size: 12, color: color), const SizedBox(width: 5)],
        Text(text, style: (mono ? Type.codeSmall : Type.captionStrong).copyWith(color: color, height: 1.2)),
      ],
    ),
  );
}

/// A segmented control whose thumb slides between options on the glide
/// spring (as the tab bar's pill does).
class _Segmented<T> extends StatelessWidget {
  const _Segmented({required this.values, required this.selected, required this.label, required this.onChanged, this.icon, this.semantic});
  final List<T> values;
  final T selected;
  final String Function(T) label;
  final IconData Function(T)? icon;
  final String Function(T)? semantic;
  final ValueChanged<T> onChanged;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final index = math.max(0, values.indexOf(selected));
    final reduced = reducedMotion(context);
    return Container(
      height: 44,
      padding: const EdgeInsets.all(3),
      decoration: BoxDecoration(color: g.surfaceHigh, borderRadius: BorderRadius.circular(Radii.md)),
      child: LayoutBuilder(
        builder: (context, box) {
          final w = box.maxWidth / values.length;
          return Stack(
            children: [
              AnimatedPositioned(
                duration: reduced ? Duration.zero : Motion.glide.duration,
                curve: Motion.glide,
                left: w * index,
                top: 0,
                bottom: 0,
                width: w,
                child: Container(
                  decoration: BoxDecoration(
                    color: g.selected,
                    borderRadius: BorderRadius.circular(Radii.sm),
                    border: Border.all(color: g.brand.withValues(alpha: .35)),
                    boxShadow: [BoxShadow(color: g.brand.withValues(alpha: g.ambient ? .25 : .12), blurRadius: 12, spreadRadius: -4)],
                  ),
                ),
              ),
              Row(
                children: [
                  for (final v in values)
                    Expanded(
                      child: Semantics(
                        selected: v == selected,
                        button: true,
                        label: semantic?.call(v) ?? label(v),
                        child: ExcludeSemantics(
                          child: GestureDetector(
                            behavior: HitTestBehavior.opaque,
                            onTap: () {
                              if (v == selected) return;
                              HapticFeedback.selectionClick();
                              onChanged(v);
                            },
                            child: Center(
                              child: Row(
                                mainAxisSize: MainAxisSize.min,
                                children: [
                                  if (icon != null) ...[Icon(icon!(v), size: 15, color: v == selected ? g.brandText : g.muted), const SizedBox(width: 6)],
                                  AnimatedDefaultTextStyle(
                                    duration: Motion.fast,
                                    style: (v == selected ? Type.calloutStrong : Type.callout).copyWith(color: v == selected ? g.brandText : g.secondary),
                                    child: Text(label(v)),
                                  ),
                                ],
                              ),
                            ),
                          ),
                        ),
                      ),
                    ),
                ],
              ),
            ],
          );
        },
      ),
    );
  }
}

/// What this phone may do, as a checklist in words (from its scopes).
class _Permissions extends StatelessWidget {
  const _Permissions(this.scopes);
  final List<String> scopes;

  static String _words(String s) => switch (s) {
    'system:read' => 'See server health',
    'agents:read' => 'See agents',
    'agents:run' => 'Start agent runs',
    'sessions:read' => 'Read chats',
    'approvals:read' => 'See approvals',
    'approvals:decide' => 'Approve or reject actions',
    'runs:read' => 'See run history',
    'devices:read' => 'See paired devices',
    'devices:manage' => 'Remove devices',
    'files:read' => 'Read files on the computer',
    'files:write' => 'Change files on the computer',
    _ => s,
  };

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        for (final (j, s) in scopes.indexed) ...[
          if (j > 0) const SizedBox(height: 10),
          Row(
            children: [
              Container(
                width: 22,
                height: 22,
                alignment: Alignment.center,
                decoration: BoxDecoration(shape: BoxShape.circle, color: g.ok.withValues(alpha: .14)),
                child: Icon(LucideIcons.check, size: 13, color: g.ok),
              ),
              const SizedBox(width: 12),
              Expanded(child: Text(_words(s), style: Type.callout.copyWith(color: g.text))),
              Text(s, style: Type.codeSmall.copyWith(color: g.muted)),
            ],
          ),
        ],
      ],
    );
  }
}

/// A tappable preview of a theme: a mini Operate screen in its colours,
/// outlined in brand blue when it's the one showing.
class _ThemePreview extends StatelessWidget {
  const _ThemePreview({required this.dark, required this.selected, required this.onTap});
  final bool dark, selected;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final t = dark ? GubernColors.dark : GubernColors.light;
    final g = context.g;
    return Semantics(
      button: true,
      selected: selected,
      label: dark ? 'Dark theme' : 'Light theme',
      child: GestureDetector(
        onTap: onTap,
        child: AnimatedContainer(
          duration: Motion.base,
          curve: Motion.out,
          padding: const EdgeInsets.all(3),
          decoration: BoxDecoration(
            borderRadius: BorderRadius.circular(Radii.md + 3),
            border: Border.all(color: selected ? g.brand : g.border, width: selected ? 2 : 1),
          ),
          child: ExcludeSemantics(
            child: Container(
              height: 120,
              padding: const EdgeInsets.all(10),
              decoration: BoxDecoration(color: t.canvas, borderRadius: BorderRadius.circular(Radii.md)),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Row(
                    children: [
                      Expanded(child: Text(dark ? 'Dark' : 'Light', style: Type.calloutStrong.copyWith(color: t.text))),
                      AnimatedOpacity(
                        duration: Motion.base,
                        opacity: selected ? 1 : 0,
                        child: Container(
                          width: 18,
                          height: 18,
                          alignment: Alignment.center,
                          decoration: BoxDecoration(shape: BoxShape.circle, color: t.brand),
                          child: const Icon(LucideIcons.check, size: 12, color: Colors.white),
                        ),
                      ),
                    ],
                  ),
                  const Spacer(),
                  Container(
                    width: double.infinity,
                    padding: const EdgeInsets.all(8),
                    decoration: BoxDecoration(color: t.surface, borderRadius: BorderRadius.circular(Radii.xs)),
                    child: Row(
                      children: [
                        Container(width: 8, height: 8, decoration: BoxDecoration(shape: BoxShape.circle, color: t.ok)),
                        const SizedBox(width: 6),
                        Expanded(child: Text('api', style: Type.codeSmall.copyWith(color: t.text))),
                        Text(':8444', style: Type.codeSmall.copyWith(color: t.secondary)),
                      ],
                    ),
                  ),
                  const SizedBox(height: 8),
                  ClipRRect(
                    borderRadius: BorderRadius.circular(Radii.pill),
                    child: Container(
                      height: 4,
                      color: t.surface3,
                      alignment: Alignment.centerLeft,
                      child: FractionallySizedBox(widthFactor: .35, child: Container(color: t.brand)),
                    ),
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

/// The brand at the end of the list: the mark, the name and version.
class _Footer extends StatelessWidget {
  const _Footer();

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Padding(
      padding: const EdgeInsets.only(top: 6, bottom: 8),
      child: Column(
        children: [
          GubernMark(size: 28, color: g.muted),
          const SizedBox(height: 8),
          Text('Gubern $appVersion', style: Type.captionStrong.copyWith(color: g.muted)),
          const SizedBox(height: 2),
          Text('AI agents that act only with your approval.', style: Type.caption.copyWith(color: g.disabled)),
        ],
      ),
    );
  }
}
