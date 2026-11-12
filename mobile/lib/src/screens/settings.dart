import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:lucide_icons_flutter/lucide_icons.dart';

import '../api.dart';
import '../lock.dart';
import '../ui/brand.dart';
import '../ui/kit.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'pair.dart';
import 'shell.dart';

/// This app's version (pubspec.yaml).
const appVersion = '0.1.0';

/// Settings (Figma "Settings"): account and server, security (approvals,
/// app lock, paired devices), appearance, and about.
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

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final s = widget.scope;
    final c = s.api.creds;
    final me = s.hub.me;
    final host = c?.server.host ?? '';
    final version = _status?.version ?? '';
    final role = me == null ? '' : (me.scopes.any((x) => x.endsWith(':manage') || x == '*') ? 'Admin' : 'Member');
    var i = 0;
    Widget stag(Widget w) => FadeSlideIn.indexed(i++, child: Padding(padding: const EdgeInsets.only(bottom: 28), child: w));
    Widget divider() => Divider(color: g.divider, height: 1);
    Widget row(String label, {String? value, bool monoValue = false, Color? color, VoidCallback? onTap, Widget? trailing}) => GestureDetector(
      behavior: HitTestBehavior.opaque,
      onTap: onTap,
      child: ConstrainedBox(
        constraints: const BoxConstraints(minHeight: 52),
        child: Row(
          children: [
            Expanded(child: Text(label, style: Type.body.copyWith(color: color ?? g.text))),
            if (value != null) Text(value, style: (monoValue ? Type.codeSmall : Type.callout).copyWith(color: g.secondary)),
            ?trailing,
          ],
        ),
      ),
    );
    Widget card(List<Widget> children, {double gap = 0}) => Container(
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.lg), border: Border.all(color: g.border)),
      child: Column(crossAxisAlignment: CrossAxisAlignment.stretch, children: [for (final (j, w) in children.indexed) ...[if (j > 0 && gap > 0) SizedBox(height: gap), w]]),
    );
    final lock = s.lock;
    return Scaffold(
      body: Ambient(
        child: SafeArea(
          bottom: false,
          child: Column(
            children: [
              const NavHeader(title: 'Settings', back: 'Home'),
              Expanded(
                child: ListView(
                  padding: EdgeInsets.fromLTRB(16, 12, 16, 60 + MediaQuery.paddingOf(context).bottom),
                  children: [
                    Text('Settings', style: Type.display.copyWith(color: g.text)),
                    const SizedBox(height: 28),
                    stag(
                      Column(
                        crossAxisAlignment: CrossAxisAlignment.stretch,
                        children: [
                          const SectionLabel('Account'),
                          card([
                            if (me != null)
                              ConstrainedBox(
                                constraints: const BoxConstraints(minHeight: 52),
                                child: Row(
                                  children: [
                                    Container(
                                      width: 40,
                                      height: 40,
                                      alignment: Alignment.center,
                                      decoration: BoxDecoration(color: g.surface3, shape: BoxShape.circle),
                                      child: Text(me.name.isEmpty ? '·' : me.name.characters.first.toUpperCase(), style: Type.bodyStrong.copyWith(color: g.text)),
                                    ),
                                    const SizedBox(width: 12),
                                    Expanded(
                                      child: Column(
                                        crossAxisAlignment: CrossAxisAlignment.start,
                                        children: [
                                          Text(me.name, style: Type.bodyStrong.copyWith(color: g.text)),
                                          const SizedBox(height: 2),
                                          Text([role, host].where((x) => x.isNotEmpty).join(' · '), style: Type.codeSmall.copyWith(color: g.secondary)),
                                        ],
                                      ),
                                    ),
                                  ],
                                ),
                              ),
                            if (me != null) divider(),
                            Padding(
                              padding: const EdgeInsets.symmetric(vertical: 8),
                              child: Column(
                                crossAxisAlignment: CrossAxisAlignment.start,
                                children: [
                                  Text('Signed-in server', style: Type.body.copyWith(color: g.text)),
                                  const SizedBox(height: 4),
                                  Text([host, version].where((x) => x.isNotEmpty).join(' · '), style: Type.codeSmall.copyWith(color: g.secondary)),
                                  if (c != null) ...[
                                    const SizedBox(height: 4),
                                    Row(
                                      children: [
                                        Icon(c.fingerprint != null ? LucideIcons.lock : LucideIcons.lockOpen, size: 14, color: c.fingerprint != null ? g.ok : g.warnText),
                                        const SizedBox(width: 6),
                                        Text(
                                          c.fingerprint != null ? 'Encrypted, certificate pinned' : 'Not encrypted (trusted network only)',
                                          style: Type.captionStrong.copyWith(color: c.fingerprint != null ? g.muted : g.warnText),
                                        ),
                                      ],
                                    ),
                                  ],
                                ],
                              ),
                            ),
                            divider(),
                            row('Sign out of this server', color: g.critical, onTap: _unpair),
                            Text('This phone stops receiving approvals until you pair it again.', style: Type.captionStrong.copyWith(color: g.muted)),
                          ]),
                        ],
                      ),
                    ),
                    stag(
                      Column(
                        crossAxisAlignment: CrossAxisAlignment.stretch,
                        children: [
                          const SectionLabel('Security'),
                          card(gap: 12, [
                            const RequireBiometricsRow(card: false),
                            if (lock != null) ...[
                              divider(),
                              ListenableBuilder(
                                listenable: lock,
                                builder: (context, _) => Column(
                                  crossAxisAlignment: CrossAxisAlignment.stretch,
                                  children: [
                                    row('Lock Gubern', value: lock.after.label),
                                    const SizedBox(height: 4),
                                    _Choice<LockAfter>(
                                      values: LockAfter.values,
                                      selected: lock.after,
                                      label: (v) => v.label,
                                      columns: 2,
                                      onChanged: (v) => unawaited(lock.set(v)),
                                    ),
                                  ],
                                ),
                              ),
                            ],
                            divider(),
                            row('Paired devices'),
                            if (_devices == null)
                              const Column(children: [Skeleton(), SizedBox(height: 10), Skeleton(width: 160)])
                            else if (_devices!.isEmpty)
                              Text('No devices to show.', style: Type.callout.copyWith(color: g.muted))
                            else
                              for (final (j, d) in _devices!.indexed) ...[
                                if (j > 0) divider(),
                                ConstrainedBox(
                                  constraints: const BoxConstraints(minHeight: 52),
                                  child: Row(
                                    children: [
                                      Expanded(
                                        child: Column(
                                          crossAxisAlignment: CrossAxisAlignment.start,
                                          children: [
                                            Text(d.label.isEmpty ? d.id : d.label, style: Type.body.copyWith(color: g.text)),
                                            const SizedBox(height: 4),
                                            Text(
                                              d.id == c?.deviceId
                                                  ? 'this device'
                                                  : (d.lastSeenAt == null ? 'paired ${ago(d.createdAt)}' : 'last used ${ago(d.lastSeenAt!)}'),
                                              style: Type.captionStrong.copyWith(color: g.muted),
                                            ),
                                          ],
                                        ),
                                      ),
                                      if (d.id != c?.deviceId)
                                        TextButton(
                                          onPressed: () => _remove(d),
                                          child: Text('Remove', style: Type.bodyStrong.copyWith(color: g.critical)),
                                        ),
                                    ],
                                  ),
                                ),
                              ],
                          ]),
                        ],
                      ),
                    ),
                    if (me != null && me.scopes.isNotEmpty)
                      stag(
                        Column(
                          crossAxisAlignment: CrossAxisAlignment.stretch,
                          children: [
                            const SectionLabel('What this phone may do'),
                            card([Wrap(spacing: 6, runSpacing: 6, children: [for (final sc in me.scopes) Tag(sc)])]),
                          ],
                        ),
                      ),
                    stag(
                      Column(
                        crossAxisAlignment: CrossAxisAlignment.stretch,
                        children: [
                          const SectionLabel('Appearance'),
                          ValueListenableBuilder<ThemeMode>(
                            valueListenable: s.themeMode,
                            builder: (_, mode, _) => card(gap: 12, [
                              row('Theme', value: switch (mode) { ThemeMode.system => 'System', ThemeMode.dark => 'Dark', ThemeMode.light => 'Light' }),
                              _Choice<ThemeMode>(
                                values: const [ThemeMode.system, ThemeMode.dark, ThemeMode.light],
                                selected: mode,
                                label: (v) => switch (v) { ThemeMode.system => 'System', ThemeMode.dark => 'Dark', ThemeMode.light => 'Light' },
                                columns: 3,
                                onChanged: (v) {
                                  s.themeMode.value = v;
                                  unawaited(s.api.store.setPref('theme', v.name));
                                },
                              ),
                              const Row(
                                children: [
                                  Expanded(child: _ThemePreview(dark: true)),
                                  SizedBox(width: 12),
                                  Expanded(child: _ThemePreview(dark: false)),
                                ],
                              ),
                            ]),
                          ),
                        ],
                      ),
                    ),
                    stag(
                      Column(
                        crossAxisAlignment: CrossAxisAlignment.stretch,
                        children: [
                          const SectionLabel('About'),
                          card([
                            row('App version', value: appVersion, monoValue: true),
                            divider(),
                            row('Server version', value: version.isEmpty ? '–' : version, monoValue: true),
                            divider(),
                            row(
                              'Gubern is open source',
                              value: 'github.com/sandeepbollavaram/gubern',
                              monoValue: true,
                              onTap: () {
                                Clipboard.setData(const ClipboardData(text: 'https://github.com/sandeepbollavaram/gubern'));
                                ScaffoldMessenger.of(context).showSnackBar(const SnackBar(content: Text('Link copied')));
                              },
                            ),
                            divider(),
                            row(
                              'Licenses',
                              trailing: Icon(LucideIcons.chevronRight, size: 16, color: g.muted),
                              onTap: () => showLicensePage(context: context, applicationName: 'Gubern', applicationVersion: appVersion, applicationIcon: const Padding(padding: EdgeInsets.all(12), child: GubernMark(size: 48))),
                            ),
                          ]),
                        ],
                      ),
                    ),
                  ],
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

/// A segmented choice on surface/2: the selected option filled with the
/// brand tint, laid out in [columns].
class _Choice<T> extends StatelessWidget {
  const _Choice({required this.values, required this.selected, required this.label, required this.onChanged, this.columns = 3});
  final List<T> values;
  final T selected;
  final String Function(T) label;
  final ValueChanged<T> onChanged;
  final int columns;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final rows = <List<T>>[for (var i = 0; i < values.length; i += columns) values.sublist(i, (i + columns).clamp(0, values.length))];
    return Column(
      children: [
        for (final (ri, r) in rows.indexed) ...[
          if (ri > 0) const SizedBox(height: 8),
          Container(
            padding: const EdgeInsets.all(4),
            decoration: BoxDecoration(color: g.surfaceHigh, borderRadius: BorderRadius.circular(Radii.sm)),
            child: Row(
              children: [
                for (final v in r)
                  Expanded(
                    child: Semantics(
                      selected: v == selected,
                      button: true,
                      child: GestureDetector(
                        onTap: () {
                          if (v == selected) return;
                          HapticFeedback.selectionClick();
                          onChanged(v);
                        },
                        child: AnimatedContainer(
                          duration: Motion.fast,
                          constraints: const BoxConstraints(minHeight: 44),
                          alignment: Alignment.center,
                          decoration: BoxDecoration(color: v == selected ? g.selected : Colors.transparent, borderRadius: BorderRadius.circular(Radii.xs)),
                          child: Text(label(v), style: Type.callout.copyWith(color: v == selected ? g.brandText : g.secondary)),
                        ),
                      ),
                    ),
                  ),
              ],
            ),
          ),
        ],
      ],
    );
  }
}

/// A static preview of a theme: a mini Operate screen in its colours.
class _ThemePreview extends StatelessWidget {
  const _ThemePreview({required this.dark});
  final bool dark;

  @override
  Widget build(BuildContext context) {
    final t = dark ? GubernColors.dark : GubernColors.light;
    final g = context.g;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Container(
          height: 202,
          width: double.infinity,
          padding: const EdgeInsets.all(12),
          decoration: BoxDecoration(color: t.canvas, borderRadius: BorderRadius.circular(Radii.sm), border: Border.all(color: g.border)),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text('Operate', style: Type.headline.copyWith(color: t.text)),
              const SizedBox(height: 12),
              Container(
                width: double.infinity,
                padding: const EdgeInsets.all(10),
                decoration: BoxDecoration(color: t.surface, borderRadius: BorderRadius.circular(Radii.sm)),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text('api', style: Type.code.copyWith(color: t.text)),
                    const SizedBox(height: 6),
                    Text('Degraded', style: Type.caption.copyWith(color: t.warnText)),
                    const SizedBox(height: 6),
                    Text(':8444', style: Type.codeSmall.copyWith(color: t.secondary)),
                  ],
                ),
              ),
              const SizedBox(height: 12),
              ClipRRect(
                borderRadius: BorderRadius.circular(Radii.pill),
                child: Container(
                  height: 4,
                  color: t.surface3,
                  alignment: Alignment.centerLeft,
                  child: FractionallySizedBox(widthFactor: .12, child: Container(color: t.brand)),
                ),
              ),
              const SizedBox(height: 12),
              Text('\$1.20 today', style: Type.codeSmall.copyWith(color: t.text)),
            ],
          ),
        ),
        const SizedBox(height: 8),
        Text(dark ? 'Dark' : 'Light', style: Type.caption.copyWith(color: g.secondary)),
      ],
    );
  }
}
