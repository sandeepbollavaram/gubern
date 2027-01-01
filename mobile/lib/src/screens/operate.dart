import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:lucide_icons_flutter/lucide_icons.dart';

import '../api.dart';
import '../ui/kit.dart';
import '../ui/scroll_motion.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'shell.dart';

/// Operate (Figma "Operate"): the server at a glance — stat tiles, AI spend,
/// routes with backend health, the sandbox, connectors, runs, agents, skills
/// and the node. Routes, spend and connectors open detail screens.
class OperateTab extends StatefulWidget {
  const OperateTab({super.key, required this.scope});
  final AppScope scope;
  @override
  State<OperateTab> createState() => _OperateTabState();
}

class _OperateTabState extends State<OperateTab> {
  StatusInfo? _status;
  CostInfo? _cost;
  HealingInfo? _health;
  List<RunInfo>? _runs;
  List<AgentInfo>? _agents;
  List<SkillInfo>? _skills;
  SandboxInfo? _sandbox;
  List<ConnectorInfo>? _connectors;
  List<RouteInfo>? _routes;
  bool _loaded = false;

  @override
  void initState() {
    super.initState();
    unawaited(_load());
  }

  Future<void> _load() async {
    final api = widget.scope.api;
    Future<Object?> opt(Future<Object?> f) => f.then<Object?>((v) => v).catchError((_) => null);
    final r = await Future.wait<Object?>([
      opt(api.status()),
      opt(api.cost()),
      opt(api.healing()),
      opt(api.runs(limit: 12)),
      opt(api.agents()),
      opt(api.skills()),
      opt(api.sandbox()),
      opt(api.connectors()),
      opt(api.routes()),
    ]);
    if (!mounted) return;
    setState(() {
      _status = r[0] as StatusInfo?;
      _cost = r[1] as CostInfo?;
      _health = r[2] as HealingInfo?;
      _runs = r[3] as List<RunInfo>?;
      _agents = r[4] as List<AgentInfo>?;
      _skills = r[5] as List<SkillInfo>?;
      _sandbox = r[6] as SandboxInfo?;
      _connectors = r[7] as List<ConnectorInfo>?;
      _routes = r[8] as List<RouteInfo>?;
      _loaded = true;
    });
  }

  Future<void> _cancel(RunInfo r) async {
    final ok = await showDialog<bool>(
      context: context,
      builder: (d) => AlertDialog(
        title: Text('Stop this run?', style: Type.headline.copyWith(color: context.g.text)),
        content: Text('The agent stops at its next step. Session ${r.sessionId}.', style: Type.callout.copyWith(color: context.g.secondary)),
        actions: [
          TextButton(onPressed: () => Navigator.pop(d, false), child: const Text('Keep running')),
          TextButton(onPressed: () => Navigator.pop(d, true), child: Text('Stop', style: TextStyle(color: context.g.critical))),
        ],
      ),
    );
    if (ok != true) return;
    HapticFeedback.mediumImpact();
    try {
      await widget.scope.api.cancelRun(r.id);
    } catch (e) {
      if (mounted) ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text('$e')));
    }
    await Future<void>.delayed(const Duration(milliseconds: 400));
    unawaited(_load());
  }

  void _push(Widget screen) => Navigator.push(context, MaterialPageRoute(builder: (_) => screen));

  @override
  Widget build(BuildContext context) {
    var i = 0;
    Widget stag(Widget w) => FadeSlideIn.indexed(i++, child: Padding(padding: const EdgeInsets.only(bottom: 28), child: w));
    return SafeArea(
      bottom: false,
      child: CollapsingTitle(title: 'Operate', child: GubernRefresh(
        onRefresh: _load,
        child: ListView(
          padding: EdgeInsets.fromLTRB(16, 0, 16, GlassTabBar.reserve(context)),
          children: [
            LargeTitle(
              'Operate',
              trailing: Row(
                mainAxisSize: MainAxisSize.min,
                children: [
                  HeaderIcon(LucideIcons.search, tooltip: 'Search', onTap: () => unawaited(widget.scope.openSearch(context))),
                  HeaderIcon(LucideIcons.refreshCw, tooltip: 'Refresh', onTap: _load),
                ],
              ),
            ),
            const SizedBox(height: 28),
            if (!_loaded)
              const SkeletonList(count: 4)
            else ...[
              stag(_Stats(status: _status, health: _health, cost: _cost, routes: _routes)),
              if (_cost != null) stag(_SpendPanel(cost: _cost!, onOpen: () => _push(SpendDetailScreen(cost: _cost!, api: widget.scope.api)))),
              if (_routes != null && _routes!.isNotEmpty)
                stag(_RoutesPanel(routes: _routes!, onOpen: (r) => _push(RouteDetailScreen(route: r))))
              else if (_status != null && _status!.routeNames.isNotEmpty)
                stag(_RouteNamesPanel(status: _status!)),
              if (_health != null && _health!.checks.isNotEmpty) stag(_HealthPanel(health: _health!)),
              stag(_RunsPanel(runs: _runs, onCancel: _cancel, onOpen: (r) => widget.scope.openChat(context, sessionId: r.sessionId))),
              if (_sandbox != null) stag(_SandboxPanel(info: _sandbox!)),
              if (_connectors != null && _connectors!.isNotEmpty) stag(_ConnectorsPanel(connectors: _connectors!, onOpen: (c) => _push(ConnectorDetailScreen(connector: c)))),
              if (_agents != null && _agents!.isNotEmpty) stag(_AgentsPanel(agents: _agents!)),
              if (_skills != null) stag(_SkillsPanel(skills: _skills!)),
              if (_status != null) stag(_ServerPanel(status: _status!)),
            ],
          ],
        ),
      )),
    );
  }
}

/// Three stat tiles: routes, checks failing, requests today.
class _Stats extends StatelessWidget {
  const _Stats({required this.status, required this.health, required this.cost, required this.routes});
  final StatusInfo? status;
  final HealingInfo? health;
  final CostInfo? cost;
  final List<RouteInfo>? routes;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final failing = health?.failing ?? 0;
    final attention = (routes ?? const <RouteInfo>[]).where((r) => r.health != 'healthy').length;
    Widget tile(String label, Widget value, {String? note, Color? noteColor}) => Expanded(
      child: Container(
        height: 96,
        padding: const EdgeInsets.all(12),
        decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.tile)),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Text(label, maxLines: 1, overflow: TextOverflow.ellipsis, style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted)),
            const SizedBox(height: 4),
            value,
            if (note != null) ...[
              const SizedBox(height: 4),
              FittedBox(
                fit: BoxFit.scaleDown,
                alignment: Alignment.centerLeft,
                child: Text(note, maxLines: 1, style: Type.caption.copyWith(fontWeight: FontWeight.w400, letterSpacing: 0, color: noteColor ?? g.muted)),
              ),
            ],
          ],
        ),
      ),
    );
    String fmt(double v) {
      final s = v.round().toString();
      return s.replaceAllMapped(RegExp(r'\B(?=(\d{3})+(?!\d))'), (_) => ',');
    }

    return Row(
      children: [
        tile(
          'Routes',
          CountUp((routes?.length ?? status?.routes ?? 0).toDouble(), style: Type.stat.copyWith(color: g.text)),
          note: attention > 0 ? '$attention need${attention == 1 ? 's' : ''} attention' : null,
          noteColor: g.warnText,
        ),
        const SizedBox(width: 12),
        tile('Checks failing', CountUp(failing.toDouble(), style: Type.stat.copyWith(color: failing > 0 ? g.critical : g.text))),
        const SizedBox(width: 12),
        tile('Requests today', CountUp((cost?.requestsToday ?? 0).toDouble(), format: fmt, style: Type.stat.copyWith(color: g.text))),
      ],
    );
  }
}

/// "$1.20 of $10.00", a meter, what's left, and each provider (paused ones
/// explained).
class _SpendPanel extends StatelessWidget {
  const _SpendPanel({required this.cost, required this.onOpen});
  final CostInfo cost;
  final VoidCallback onOpen;

  @override
  Widget build(BuildContext context) {
    final c = cost;
    return Section(
      title: 'AI spend today',
      trailing: _TextLink('Details', onTap: onOpen),
      child: GestureDetector(
        behavior: HitTestBehavior.opaque,
        onTap: onOpen,
        child: SpendSummary(cost: c, providers: true),
      ),
    );
  }
}

/// The spend figure, meter and providers, shared by Operate and AI spend.
class SpendSummary extends StatelessWidget {
  const SpendSummary({super.key, required this.cost, this.providers = false});
  final CostInfo cost;
  final bool providers;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final c = cost;
    final color = c.used > .9 ? g.critical : (c.used > .7 ? g.warn : g.brand);
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Row(
          crossAxisAlignment: CrossAxisAlignment.baseline,
          textBaseline: TextBaseline.alphabetic,
          children: [
            CountUp(c.totalUsd, format: (v) => '\$${v.toStringAsFixed(2)}', style: Type.stat.copyWith(fontFamily: monoFamily, color: g.text)),
            const SizedBox(width: 6),
            if (c.dailyBudget > 0) MixedText('of `\$${c.dailyBudget.toStringAsFixed(2)}`', style: Type.callout.copyWith(color: g.secondary), codeDelta: 0),
            if (c.free) ...[const SizedBox(width: 8), Pill(label: 'Free', color: g.ok)],
          ],
        ),
        const SizedBox(height: 12),
        if (c.dailyBudget > 0) ...[
          Meter(value: c.used, color: color),
          const SizedBox(height: 12),
          MixedText(
            '`${(c.used * 100).round()}%` of the daily budget · `\$${c.remaining.toStringAsFixed(2)}` left',
            style: Type.callout.copyWith(color: c.used > .7 ? color : g.secondary),
            codeDelta: 0,
          ),
        ] else
          Text('No daily budget is set.', style: Type.callout.copyWith(color: g.secondary)),
        if (providers)
          for (final p in c.providers.where((p) => p.breaker != 'closed' || c.providers.length <= 2)) ...[
            const SizedBox(height: 12),
            ProviderRow(p: p),
          ],
        if (providers)
          for (final p in c.paused) ...[
            const SizedBox(height: 12),
            Row(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Padding(padding: const EdgeInsets.only(top: 2), child: Icon(LucideIcons.circlePause, size: 16, color: g.warnText)),
                const SizedBox(width: 8),
                Expanded(
                  child: Text(
                    '${_cap(p.name)} is paused after ${p.failures} failures in a row; requests go to the next provider for now.',
                    style: Type.callout.copyWith(color: g.secondary),
                  ),
                ),
              ],
            ),
          ],
      ],
    );
  }
}

/// A provider: name, host, and its breaker state.
class ProviderRow extends StatelessWidget {
  const ProviderRow({super.key, required this.p});
  final ProviderHealth p;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final (String word, Color c) = switch (p.breaker) {
      'open' => ('Paused', g.warnText),
      'half-open' || 'half_open' => ('Trying again', g.brandText),
      _ => ('Active', g.ok),
    };
    return Row(
      children: [
        Expanded(
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text(_cap(p.name), style: Type.bodyStrong.copyWith(color: g.text)),
              if (p.host.isNotEmpty) ...[const SizedBox(height: 4), Text(p.host, style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: g.muted))],
            ],
          ),
        ),
        Tag(word, icon: p.breaker == 'open' ? LucideIcons.circlePause : null, mono: false, color: c),
      ],
    );
  }
}

String _cap(String s) => s.isEmpty ? s : s[0].toUpperCase() + s.substring(1);

class _TextLink extends StatelessWidget {
  const _TextLink(this.label, {required this.onTap});
  final String label;
  final VoidCallback onTap;
  @override
  Widget build(BuildContext context) => GestureDetector(
    onTap: onTap,
    behavior: HitTestBehavior.opaque,
    child: Text(label, style: Type.captionStrong.copyWith(color: context.g.brandText)),
  );
}

Color _healthColor(GubernColors g, String h) => switch (h) {
  'down' => g.critical,
  'degraded' => g.warn,
  _ => g.ok,
};

String _healthWord(String h) => switch (h) {
  'down' => 'Down',
  'degraded' => 'Degraded',
  _ => 'Healthy',
};

String _backendWord(String s) => switch (s) {
  'degraded' => 'Slow',
  'ejected' => 'Out of rotation',
  'half-open' || 'half_open' => 'Trying again',
  'down' => 'Down',
  _ => 'Healthy',
};

/// Routes: a health dot, the name, protocol, listen port and live
/// connections; a warning line when backends are unhealthy.
class _RoutesPanel extends StatelessWidget {
  const _RoutesPanel({required this.routes, required this.onOpen});
  final List<RouteInfo> routes;
  final ValueChanged<RouteInfo> onOpen;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Section(
      title: 'Routes',
      padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 4),
      child: Column(
        children: [
          for (final (i, r) in routes.indexed)
            InkWell(
              onTap: () => onOpen(r),
              child: Container(
                padding: const EdgeInsets.symmetric(vertical: 12),
                decoration: BoxDecoration(border: i == routes.length - 1 ? null : Border(bottom: BorderSide(color: g.border))),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Row(
                      children: [
                        Container(width: 8, height: 8, decoration: BoxDecoration(color: _healthColor(g, r.health), shape: BoxShape.circle)),
                        const SizedBox(width: 8),
                        Expanded(child: Text(r.name, maxLines: 1, overflow: TextOverflow.ellipsis, style: Type.bodyStrong.copyWith(color: g.text))),
                        if (r.protocol.isNotEmpty) ...[Tag(r.protocol), const SizedBox(width: 8)],
                        Text(r.listen, style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: g.secondary)),
                        const SizedBox(width: 8),
                        Text(
                          r.traffic?.p95Ms != null ? formatMs(r.traffic!.p95Ms!) : '${r.active} conn',
                          style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: g.secondary),
                        ),
                      ],
                    ),
                    if (r.unhealthy.isNotEmpty) ...[
                      const SizedBox(height: 8),
                      MixedText(
                        '${r.unhealthy.length} of ${r.backends.length} backends ${r.unhealthy.first.state == 'degraded' ? 'slow' : 'unhealthy'} · `${r.unhealthy.first.addr}`',
                        style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: r.health == 'down' ? g.critical : g.warnText),
                        codeDelta: 0,
                      ),
                    ],
                  ],
                ),
              ),
            ),
        ],
      ),
    );
  }
}

/// Route names only (a server older than GET /api/routes).
class _RouteNamesPanel extends StatelessWidget {
  const _RouteNamesPanel({required this.status});
  final StatusInfo status;

  @override
  Widget build(BuildContext context) => Section(
    title: 'Routes',
    child: Wrap(spacing: 6, runSpacing: 6, children: [for (final r in status.routeNames) Tag(r)]),
  );
}

class _HealthPanel extends StatelessWidget {
  const _HealthPanel({required this.health});
  final HealingInfo health;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final h = health;
    return Section(
      title: 'Health checks',
      trailing: Text(h.failing == 0 ? 'All passing' : '${h.failing} failing'),
      padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 4),
      child: Column(
        children: [
          for (final (i, c) in h.checks.indexed)
            Container(
              padding: const EdgeInsets.symmetric(vertical: 12),
              decoration: BoxDecoration(border: i == h.checks.length - 1 ? null : Border(bottom: BorderSide(color: g.border))),
              child: Row(
                children: [
                  LiveDot(color: c.healthy ? g.ok : g.critical, live: !c.healthy, size: 8),
                  const SizedBox(width: 4),
                  Expanded(child: Text(c.name, style: Type.bodyStrong.copyWith(color: g.text))),
                  Text(
                    c.healthy ? '${c.latencyMs.toStringAsFixed(0)} ms' : '${c.failures} fail${c.failures == 1 ? '' : 's'}',
                    style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: c.healthy ? g.secondary : g.critical),
                  ),
                ],
              ),
            ),
        ],
      ),
    );
  }
}

class _RunsPanel extends StatelessWidget {
  const _RunsPanel({required this.runs, required this.onCancel, required this.onOpen});
  final List<RunInfo>? runs;
  final ValueChanged<RunInfo> onCancel, onOpen;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final rs = runs;
    return Section(
      title: 'Recent runs',
      padding: EdgeInsets.symmetric(horizontal: 16, vertical: rs == null || rs.isEmpty ? 16 : 4),
      child: rs == null
          ? Text("Runs aren't available to this phone.", style: Type.callout.copyWith(color: g.muted))
          : rs.isEmpty
          ? Text('No runs yet.', style: Type.callout.copyWith(color: g.muted))
          : Column(
              children: [
                for (final (i, r) in rs.indexed)
                  InkWell(
                    onTap: () => onOpen(r),
                    child: Container(
                      padding: const EdgeInsets.symmetric(vertical: 10),
                      decoration: BoxDecoration(border: i == rs.length - 1 ? null : Border(bottom: BorderSide(color: g.border))),
                      child: Row(
                        children: [
                          _RunStatus(r.status),
                          const SizedBox(width: 10),
                          Expanded(
                            child: Column(
                              crossAxisAlignment: CrossAxisAlignment.start,
                              children: [
                                r.title.isNotEmpty
                                    ? Text(r.title, maxLines: 1, overflow: TextOverflow.ellipsis, style: Type.calloutStrong.copyWith(color: g.text))
                                    : Text(r.sessionId, maxLines: 1, overflow: TextOverflow.ellipsis, style: Type.codeSmall.copyWith(color: g.text)),
                                Text(
                                  '${r.lastSeq} events${r.startedAt == null ? '' : ' · ${ago(r.startedAt!)}'}',
                                  style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted),
                                ),
                              ],
                            ),
                          ),
                          if (r.live)
                            TextButton(
                              onPressed: () => onCancel(r),
                              style: TextButton.styleFrom(foregroundColor: g.critical, minimumSize: const Size(44, 36)),
                              child: Text('Stop', style: Type.calloutStrong.copyWith(color: g.critical)),
                            )
                          else
                            Icon(LucideIcons.chevronRight, color: g.muted, size: 16),
                        ],
                      ),
                    ),
                  ),
              ],
            ),
    );
  }
}

class _RunStatus extends StatelessWidget {
  const _RunStatus(this.status);
  final String status;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return switch (status) {
      'running' => Pill(label: 'Running', color: g.brand, textColor: g.brandText, icon: LucideIcons.loader),
      'waiting_approval' => Pill(label: 'Needs you', color: g.warn, textColor: g.warnText, icon: LucideIcons.hand),
      'verifying' => Pill(label: 'Verifying', color: g.brand, textColor: g.brandText, icon: LucideIcons.listChecks),
      'completed' => Pill(label: 'Verified', color: g.ok, icon: LucideIcons.shieldCheck),
      'partial' => Pill(label: 'Partial', color: g.warn, textColor: g.warnText, icon: LucideIcons.listTodo),
      'interrupted' => Pill(label: 'Interrupted', color: g.warn, textColor: g.warnText, icon: LucideIcons.circlePause),
      'done' || 'succeeded' => Pill(label: 'Done', color: g.ok, icon: LucideIcons.check),
      'failed' => Pill(label: 'Failed', color: g.critical, icon: LucideIcons.x),
      'cancelled' => Pill(label: 'Stopped', color: g.warn, textColor: g.warnText, icon: LucideIcons.square),
      _ => Pill(label: status.isEmpty ? 'Unknown' : status, color: g.muted),
    };
  }
}

/// Where agent commands run: the server's own words for what its sandbox
/// enforces and what it doesn't, so the phone never claims more.
class _SandboxPanel extends StatelessWidget {
  const _SandboxPanel({required this.info});
  final SandboxInfo info;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final color = switch (info.level) { 'isolated' => g.ok, 'contained' => g.warnText, _ => g.muted };
    Widget line(String text, IconData icon, Color c, Color tc) => Padding(
      padding: const EdgeInsets.only(top: 12),
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Padding(padding: const EdgeInsets.only(top: 3), child: Icon(icon, size: 14, color: c)),
          const SizedBox(width: 6),
          Expanded(child: Text(_cap(text), style: Type.callout.copyWith(color: tc))),
        ],
      ),
    );
    return Section(
      title: 'Sandbox',
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              Icon(info.level == 'none' ? LucideIcons.shieldOff : LucideIcons.shield, size: 20, color: color),
              const SizedBox(width: 8),
              Expanded(child: Text(info.label, style: Type.bodyStrong.copyWith(color: g.text))),
            ],
          ),
          const SizedBox(height: 12),
          Text(
            switch (info.level) {
              'isolated' => "Commands agents run, after your approval, can only change the workspace and can't see the rest of this machine.",
              'contained' => "Commands agents run are kept together and capped, and nothing they start outlives them. They aren't fenced off from the rest of the server.",
              _ => 'Commands agents run go straight to the server, after your approval.',
            },
            style: Type.callout.copyWith(color: g.secondary),
          ),
          if (info.reason.isNotEmpty) ...[const SizedBox(height: 8), Text('Why: ${info.reason}.', style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted))],
          if (info.enforced.isNotEmpty || info.notEnforced.isNotEmpty) ...[
            const SizedBox(height: 12),
            Row(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                if (info.enforced.isNotEmpty)
                  Expanded(
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Text('ENFORCED', style: Type.overline.copyWith(color: g.muted)),
                        for (final e in info.enforced) line(e, LucideIcons.check, g.ok, g.secondary),
                      ],
                    ),
                  ),
                if (info.enforced.isNotEmpty && info.notEnforced.isNotEmpty) const SizedBox(width: 16),
                if (info.notEnforced.isNotEmpty)
                  Expanded(
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Text('NOT ENFORCED HERE', style: Type.overline.copyWith(color: g.muted)),
                        for (final e in info.notEnforced) line(e, LucideIcons.minus, g.muted, g.muted),
                      ],
                    ),
                  ),
              ],
            ),
          ],
          const SizedBox(height: 12),
          Wrap(
            spacing: 6,
            runSpacing: 6,
            children: [
              if (info.network.isNotEmpty) Tag('network ${info.network}', color: info.network == 'not enforced' ? g.warnText : null),
              if (info.adapter.isNotEmpty && info.adapter != 'none') Tag(info.adapter),
              if (info.platform.isNotEmpty) Tag(info.platform),
            ],
          ),
        ],
      ),
    );
  }
}

/// MCP connectors: managed from the dashboard; their tool calls arrive here
/// as ordinary approvals.
class _ConnectorsPanel extends StatelessWidget {
  const _ConnectorsPanel({required this.connectors, required this.onOpen});
  final List<ConnectorInfo> connectors;
  final ValueChanged<ConnectorInfo> onOpen;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Section(
      title: 'Connectors',
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          for (final (i, c) in connectors.indexed)
            GestureDetector(
              behavior: HitTestBehavior.opaque,
              onTap: () => onOpen(c),
              child: Container(
                padding: EdgeInsets.only(top: i == 0 ? 0 : 16, bottom: i == connectors.length - 1 ? 0 : 16),
                decoration: BoxDecoration(border: i == connectors.length - 1 ? null : Border(bottom: BorderSide(color: g.border))),
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Row(
                      children: [
                        Container(width: 8, height: 8, decoration: BoxDecoration(color: connectorColor(g, c), shape: BoxShape.circle)),
                        const SizedBox(width: 8),
                        Expanded(child: Text(c.name, style: Type.bodyStrong.copyWith(color: g.text))),
                        Tag(c.transport == 'stdio' ? 'Local program' : 'Remote (HTTP)', mono: false),
                        const SizedBox(width: 8),
                        Icon(LucideIcons.chevronRight, size: 16, color: g.muted),
                      ],
                    ),
                    const SizedBox(height: 8),
                    Text(
                      !c.enabled ? 'Disabled' : '${c.tools.length} tool${c.tools.length == 1 ? '' : 's'} offered',
                      style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted),
                    ),
                    if (c.breaker == 'open') ...[
                      const SizedBox(height: 8),
                      Text('Paused after repeated failures. Calls fail at once for now.', style: Type.callout.copyWith(color: g.warnText)),
                    ] else if (c.state == 'error' && c.error.isNotEmpty) ...[
                      const SizedBox(height: 8),
                      Text(c.error, maxLines: 2, overflow: TextOverflow.ellipsis, style: Type.callout.copyWith(color: g.critical)),
                    ],
                  ],
                ),
              ),
            ),
          const SizedBox(height: 16),
          Text('Connectors are added and turned on from the dashboard. Their tool calls arrive here as approvals.', style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted)),
        ],
      ),
    );
  }
}

Color connectorColor(GubernColors g, ConnectorInfo c) {
  if (!c.enabled) return g.disabled;
  if (c.breaker == 'open') return g.warn;
  return switch (c.state) { 'connected' => g.ok, 'error' => g.critical, 'connecting' => g.warn, _ => g.muted };
}

class _AgentsPanel extends StatelessWidget {
  const _AgentsPanel({required this.agents});
  final List<AgentInfo> agents;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Section(
      title: 'Agents',
      trailing: Text('${agents.length}'),
      child: Column(
        children: [
          for (final (i, a) in agents.indexed)
            Padding(
              padding: EdgeInsets.only(top: i == 0 ? 0 : 12),
              child: Row(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  IconTile(LucideIcons.bot, color: g.brand, size: 32, iconSize: 18, alpha: .16),
                  const SizedBox(width: 12),
                  Expanded(
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Text(a.name.isEmpty ? a.id : a.name, style: Type.bodyStrong.copyWith(color: g.text)),
                        Text(
                          [if (a.role.isNotEmpty) a.role, if (a.tools.isNotEmpty) '${a.tools.length} tools', if (a.profile.isNotEmpty) a.profile].join(' · '),
                          style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted),
                        ),
                      ],
                    ),
                  ),
                ],
              ),
            ),
        ],
      ),
    );
  }
}

class _SkillsPanel extends StatelessWidget {
  const _SkillsPanel({required this.skills});
  final List<SkillInfo> skills;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final on = skills.where((s) => s.enabled).length;
    return Section(
      title: 'Skills',
      trailing: Text('$on of ${skills.length} on'),
      child: skills.isEmpty
          ? Text('No skills in this workspace.', style: Type.callout.copyWith(color: g.muted))
          : Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                for (final s in skills)
                  Padding(
                    padding: const EdgeInsets.only(bottom: 12),
                    child: Row(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Padding(padding: const EdgeInsets.only(top: 2), child: Icon(LucideIcons.bookOpen, size: 16, color: s.enabled ? g.brandText : g.muted)),
                        const SizedBox(width: 10),
                        Expanded(
                          child: Column(
                            crossAxisAlignment: CrossAxisAlignment.start,
                            children: [
                              Text(s.name, style: Type.codeSmall.copyWith(color: s.enabled ? g.text : g.muted)),
                              const SizedBox(height: 2),
                              Text(s.description, maxLines: 2, overflow: TextOverflow.ellipsis, style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted)),
                            ],
                          ),
                        ),
                        const SizedBox(width: 8),
                        if (s.pinned && !s.tampered) ...[
                          Tooltip(message: 'Approved and pinned', child: Icon(LucideIcons.shieldCheck, size: 16, color: g.ok)),
                          const SizedBox(width: 6),
                        ],
                        s.tampered
                            ? Pill(label: 'Changed', color: g.critical, icon: LucideIcons.shieldAlert)
                            : Pill(label: s.enabled ? 'On' : 'Off', color: s.enabled ? g.ok : g.muted),
                      ],
                    ),
                  ),
                if (skills.any((s) => s.tampered)) ...[
                  Notice(
                    text: "A pinned skill changed after it was approved, so agents aren't shown it. Reinstall it from the dashboard to approve the new version.",
                    color: g.critical,
                    icon: LucideIcons.shieldAlert,
                  ),
                  const SizedBox(height: 8),
                ],
                Text(
                  'Skills are switched on or installed from the dashboard; installs arrive here as approvals. They never grant permissions.',
                  style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted),
                ),
              ],
            ),
    );
  }
}

class _ServerPanel extends StatelessWidget {
  const _ServerPanel({required this.status});
  final StatusInfo status;

  @override
  Widget build(BuildContext context) {
    final s = status;
    final g = context.g;
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        const SectionLabel('Node'),
        Container(
          padding: const EdgeInsets.all(16),
          decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.lg), border: Border.all(color: g.border)),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Row(
                children: [
                  Flexible(child: Text(s.nodeId.isEmpty ? 'this node' : s.nodeId, overflow: TextOverflow.ellipsis, style: Type.code.copyWith(fontSize: 16, color: g.text))),
                  const SizedBox(width: 8),
                  if (s.clusterName.isNotEmpty) Tag(s.clusterName, mono: false, color: g.brandText),
                  const Spacer(),
                  Text(s.version, style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: g.muted)),
                ],
              ),
              const SizedBox(height: 12),
              ContextTable([
                if (s.tlsProvider.isNotEmpty) ContextRow('TLS', s.tlsProvider),
                if (s.secretBackend.isNotEmpty) ContextRow('Secrets', s.secretBackend),
                ContextRow('Policy', s.policyDefaultAllow ? 'Allow by default' : 'Deny by default'),
                if (s.workingDir.isNotEmpty) ContextRow('Workspace', s.workingDir, mono: true),
                ContextRow('Audit log', '${s.auditCount} entries'),
                ContextRow('Plugins', '${s.pluginCount}'),
              ]),
            ],
          ),
        ),
      ],
    );
  }
}

// ---------------------------------------------------------------------------
// Detail screens
// ---------------------------------------------------------------------------

/// A pushed detail screen: the nav header and a large title.
class _DetailScaffold extends StatelessWidget {
  const _DetailScaffold({required this.header, required this.title, required this.children, this.titleTrailing, this.titleStyle});
  final String header, title;
  final Widget? titleTrailing;
  final TextStyle? titleStyle;
  final List<Widget> children;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Scaffold(
      body: Ambient(
        child: SafeArea(
          bottom: false,
          child: Column(
            children: [
              NavHeader(title: header, back: 'Operate'),
              Expanded(
                child: ListView(
                  padding: EdgeInsets.fromLTRB(16, 12, 16, 32 + MediaQuery.paddingOf(context).bottom),
                  children: [
                    Row(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Expanded(child: Text(title, style: titleStyle ?? Type.display.copyWith(color: g.text))),
                        ?titleTrailing,
                      ],
                    ),
                    ...children,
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

/// Route detail (Figma "Route detail"): health, protocol and port, and each
/// backend's state with why it's out of rotation.
class RouteDetailScreen extends StatelessWidget {
  const RouteDetailScreen({super.key, required this.route});
  final RouteInfo route;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final r = route;
    final hc = _healthColor(g, r.health);
    return _DetailScaffold(
      header: 'Route detail',
      title: r.name,
      titleTrailing: Padding(padding: const EdgeInsets.only(top: 8), child: Tag(_healthWord(r.health), mono: false, color: r.health == 'healthy' ? g.ok : (r.health == 'down' ? g.critical : g.warnText))),
      children: [
        const SizedBox(height: 8),
        Row(children: [if (r.protocol.isNotEmpty) ...[Tag(r.protocol), const SizedBox(width: 8)], Text(r.listen, style: Type.codeSmall.copyWith(color: g.secondary))]),
        const SizedBox(height: 8),
        Text('${r.active} active connection${r.active == 1 ? '' : 's'}', style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: g.codePath)),
        if (r.traffic != null) ...[
          const SizedBox(height: 28),
          const SectionLabel('Health & latency'),
          _TrafficCard(t: r.traffic!),
        ],
        const SizedBox(height: 28),
        SectionLabel('Backends', count: r.backends.isEmpty ? null : r.backends.length),
        if (r.backends.isEmpty)
          Panel(child: Text('This route has no backend pool (TCP or a single upstream), so there is nothing to eject.', style: Type.callout.copyWith(color: g.secondary)))
        else
          Container(
            padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 4),
            decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.lg), border: Border.all(color: g.border)),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                if (r.unhealthy.isNotEmpty)
                  Padding(
                    padding: const EdgeInsets.only(top: 12),
                    child: Text(
                      '${r.unhealthy.length} of ${r.backends.length} backends ${r.unhealthy.every((b) => b.state == 'degraded') ? 'slow' : 'unhealthy'}',
                      style: Type.callout.copyWith(color: hc == g.ok ? g.warnText : (r.health == 'down' ? g.critical : g.warnText)),
                    ),
                  ),
                for (final (i, b) in r.backends.indexed)
                  Container(
                    padding: const EdgeInsets.symmetric(vertical: 12),
                    decoration: BoxDecoration(border: i == r.backends.length - 1 ? null : Border(bottom: BorderSide(color: g.border))),
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.start,
                      children: [
                        Row(
                          children: [
                            Expanded(child: Text(b.addr, style: Type.code.copyWith(color: g.text))),
                            Tag(
                              _backendWord(b.state),
                              mono: false,
                              color: b.state == 'healthy' ? g.ok : (b.state == 'down' ? g.critical : g.warnText),
                            ),
                          ],
                        ),
                        if (b.traffic != null && b.traffic!.requests > 0) ...[
                          const SizedBox(height: 8),
                          Text(
                            [
                              if (b.traffic!.p95Ms != null) 'p95 ${formatMs(b.traffic!.p95Ms!)}',
                              'errors ${(b.traffic!.errorRate * 100).toStringAsFixed(b.traffic!.errorRate < .1 ? 1 : 0)}%',
                              '${b.traffic!.requests} req',
                            ].join(' · '),
                            style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: b.state == 'healthy' ? g.secondary : g.warnText),
                          ),
                        ],
                        if (b.state != 'healthy') ...[
                          const SizedBox(height: 8),
                          Text(
                            [
                              if (b.failures > 0) '${b.failures} failure${b.failures == 1 ? '' : 's'} in a row',
                              if (b.ejections > 0) 'ejected ${b.ejections}×',
                              if (b.ejectedUntil != null && b.ejectedUntil!.isAfter(DateTime.now())) 'back in ${b.ejectedUntil!.difference(DateTime.now()).inSeconds} s',
                            ].join(' · '),
                            style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: g.warnText),
                          ),
                          if (b.lastError.isNotEmpty) ...[
                            const SizedBox(height: 4),
                            Text(b.lastError, maxLines: 3, overflow: TextOverflow.ellipsis, style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted)),
                          ],
                        ],
                      ],
                    ),
                  ),
              ],
            ),
          ),
        const SizedBox(height: 16),
        Text(
          'A backend that fails 5 times in a row is taken out of rotation for 30 seconds, doubling up to 5 minutes; one trial request then decides if it returns. Never more than half the pool is out at once.',
          style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted),
        ),
      ],
    );
  }
}

/// The measured requests of the last few minutes: count, errors, p50, p95.
class _TrafficCard extends StatelessWidget {
  const _TrafficCard({required this.t});
  final TrafficInfo t;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final minutes = (t.windowSeconds / 60).round();
    Widget stat(String label, String value, {Color? color}) => Expanded(
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text(label, style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted)),
          const SizedBox(height: 4),
          Text(value, style: Type.code.copyWith(fontSize: 18, color: color ?? g.text)),
        ],
      ),
    );
    return Container(
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.lg), border: Border.all(color: g.border)),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Text('Last $minutes minutes', style: Type.callout.copyWith(color: g.secondary)),
          const SizedBox(height: 12),
          Row(
            children: [
              stat('Requests', '${t.requests}'),
              stat('Errors', t.requests == 0 ? '–' : '${(t.errorRate * 100).toStringAsFixed(1)}%', color: t.errors > 0 ? g.warnText : null),
              stat('p50', t.p50Ms == null ? '–' : formatMs(t.p50Ms!)),
              stat('p95', t.p95Ms == null ? '–' : formatMs(t.p95Ms!)),
            ],
          ),
          const SizedBox(height: 12),
          Text(
            t.requests == 0 ? 'No requests in this window yet.' : 'Measured from the requests this route served (time to the backend\'s response).',
            style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted),
          ),
        ],
      ),
    );
  }
}

/// Seven days of spend as bars, today highlighted, with the real figures.
class _SpendChart extends StatelessWidget {
  const _SpendChart({required this.days});
  final List<DayUsage> days;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final top = days.fold<double>(0, (m, d) => d.usd > m ? d.usd : m);
    final total = days.fold<double>(0, (s, d) => s + d.usd);
    const names = ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun'];
    return Container(
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.lg), border: Border.all(color: g.border)),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          SizedBox(
            height: 140,
            child: Semantics(
              label: [for (final d in days) '${names[d.date.weekday - 1]} \$${d.usd.toStringAsFixed(2)}'].join(', '),
              excludeSemantics: true,
              child: Row(
                crossAxisAlignment: CrossAxisAlignment.end,
                children: [
                  for (final (i, d) in days.indexed)
                    Expanded(
                      child: Padding(
                        padding: const EdgeInsets.symmetric(horizontal: 5),
                        child: Column(
                          mainAxisAlignment: MainAxisAlignment.end,
                          children: [
                            if (i == days.length - 1)
                              FittedBox(fit: BoxFit.scaleDown, child: Text('\$${d.usd.toStringAsFixed(2)}', softWrap: false, style: Type.codeSmall.copyWith(color: g.brandText))),
                            const SizedBox(height: 4),
                            TweenAnimationBuilder<double>(
                              tween: Tween(begin: reducedMotion(context) ? 1 : 0, end: 1),
                              duration: Motion.glide.duration + Motion.stagger * i,
                              curve: Motion.glide,
                              builder: (_, v, _) => Container(
                                height: top == 0 ? 2 : (2 + 96 * (d.usd / top)) * v.clamp(0, 1.1),
                                decoration: BoxDecoration(
                                  color: i == days.length - 1 ? g.brand : g.brand.withValues(alpha: .55),
                                  borderRadius: BorderRadius.circular(4),
                                ),
                              ),
                            ),
                          ],
                        ),
                      ),
                    ),
                ],
              ),
            ),
          ),
          const SizedBox(height: 8),
          Row(
            children: [
              for (final (i, d) in days.indexed)
                Expanded(
                  child: Text(
                    i == days.length - 1 ? 'Today' : names[d.date.weekday - 1],
                    textAlign: TextAlign.center,
                    style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: i == days.length - 1 ? g.text : g.muted),
                  ),
                ),
            ],
          ),
          const SizedBox(height: 12),
          Text(
            '\$${total.toStringAsFixed(2)} over 7 days, as the server counted it from the configured per-token rates.',
            style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted),
          ),
        ],
      ),
    );
  }
}

/// AI spend (Figma "AI spend"): today's figure against the budget, the last
/// seven days, and each provider with its breaker state.
class SpendDetailScreen extends StatefulWidget {
  const SpendDetailScreen({super.key, required this.cost, this.api});
  final CostInfo cost;

  /// Loads the last 7 days; without it the chart isn't shown.
  final GubernApi? api;

  @override
  State<SpendDetailScreen> createState() => _SpendDetailScreenState();
}

class _SpendDetailScreenState extends State<SpendDetailScreen> {
  List<DayUsage>? _days;
  bool _failed = false;

  @override
  void initState() {
    super.initState();
    final api = widget.api;
    if (api != null) {
      unawaited(api.usageHistory(days: 7).then((d) {
        if (mounted) setState(() => _days = d);
      }).catchError((_) {
        if (mounted) setState(() => _failed = true);
      }));
    }
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final c = widget.cost;
    return _DetailScaffold(
      header: 'AI spend',
      title: '\$${c.totalUsd.toStringAsFixed(2)} today',
      titleStyle: Type.codeLarge.copyWith(fontSize: 28, height: 34 / 28, color: g.text),
      children: [
        const SizedBox(height: 8),
        if (c.dailyBudget > 0) ...[
          Text('of \$${c.dailyBudget.toStringAsFixed(2)}', style: Type.code.copyWith(color: g.secondary)),
          const SizedBox(height: 12),
          Meter(value: c.used, color: c.used > .9 ? g.critical : (c.used > .7 ? g.warn : g.brand)),
          const SizedBox(height: 12),
          Row(
            children: [
              Expanded(child: Text('${(c.used * 100).round()}% of the daily budget', style: Type.callout.copyWith(color: g.secondary))),
              Text('\$${c.remaining.toStringAsFixed(2)} left', style: Type.codeSmall.copyWith(color: g.text)),
            ],
          ),
        ] else
          Text('No daily budget is set.', style: Type.callout.copyWith(color: g.secondary)),
        const SizedBox(height: 8),
        Text('${c.requestsToday} request${c.requestsToday == 1 ? '' : 's'} today', style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: g.muted)),
        if (widget.api != null) ...[
          const SizedBox(height: 28),
          const SectionLabel('Last 7 days'),
          _failed
              ? Panel(child: Text("History isn't available from this server.", style: Type.callout.copyWith(color: g.muted)))
              : _days == null
              ? const SkeletonList(count: 1)
              : _SpendChart(days: _days!),
        ],
        const SizedBox(height: 28),
        const SectionLabel('Providers'),
        Container(
          padding: const EdgeInsets.all(16),
          decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.lg), border: Border.all(color: g.border)),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              if (c.providers.isEmpty) Text(c.provider.isEmpty ? 'No provider reported.' : _cap(c.provider), style: Type.bodyStrong.copyWith(color: g.text)),
              for (final (i, p) in c.providers.indexed) ...[
                if (i > 0) Padding(padding: const EdgeInsets.symmetric(vertical: 12), child: Divider(color: g.border)),
                ProviderRow(p: p),
                if (p.breaker == 'open') ...[
                  const SizedBox(height: 8),
                  Text('Paused after ${p.failures} failures in a row.', style: Type.callout.copyWith(color: g.warnText)),
                ],
                if (p.lastError.isNotEmpty) ...[
                  const SizedBox(height: 4),
                  Text(p.lastError, maxLines: 2, overflow: TextOverflow.ellipsis, style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted)),
                ],
              ],
              const SizedBox(height: 16),
              Divider(color: g.border),
              const SizedBox(height: 16),
              Text(
                'After 5 failures in a row (errors, timeouts, rate limits) a provider is paused for 30 seconds and requests go to the next one. Then one trial request decides whether it comes back.',
                style: Type.callout.copyWith(color: g.secondary),
              ),
            ],
          ),
        ),
      ],
    );
  }
}

/// Connector detail (Figma "Connector"): transport and state, the circuit
/// breaker, and the tools it offers.
class ConnectorDetailScreen extends StatelessWidget {
  const ConnectorDetailScreen({super.key, required this.connector});
  final ConnectorInfo connector;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final c = connector;
    final cc = connectorColor(g, c);
    final stateWord = !c.enabled ? 'Disabled' : (c.breaker == 'open' ? 'Paused' : _cap(c.state));
    return _DetailScaffold(
      header: 'Connector',
      title: c.name,
      children: [
        const SizedBox(height: 8),
        Text(c.id, style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: g.muted)),
        const SizedBox(height: 12),
        Row(
          children: [
            Tag(c.transport == 'stdio' ? 'Local program' : 'Remote (HTTP)', mono: false),
            const SizedBox(width: 8),
            Tag(stateWord, mono: false, color: cc == g.disabled ? g.muted : (cc == g.ok ? g.ok : (cc == g.critical ? g.critical : g.warnText))),
          ],
        ),
        const SizedBox(height: 28),
        const SectionLabel('Tool calls'),
        Container(
          padding: const EdgeInsets.all(16),
          decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.lg), border: Border.all(color: g.border)),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Row(
                children: [
                  Expanded(child: Text('Circuit breaker', style: Type.bodyStrong.copyWith(color: g.text))),
                  Tag(c.breaker == 'open' ? 'Paused' : (c.breaker == 'closed' ? 'Closed' : 'Trying again'), mono: false, color: c.breaker == 'open' ? g.warnText : g.secondary),
                ],
              ),
              const SizedBox(height: 12),
              Text(
                c.breaker == 'open'
                    ? 'Paused after repeated failures. Calls fail at once until a trial call succeeds.'
                    : 'Calls go through. After 5 failures in a row they pause for a while, then one trial call decides.',
                style: Type.callout.copyWith(color: c.breaker == 'open' ? g.warnText : g.secondary),
              ),
              if (c.state == 'error' && c.error.isNotEmpty) ...[
                const SizedBox(height: 12),
                Text(c.error, style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: g.critical)),
              ],
            ],
          ),
        ),
        const SizedBox(height: 28),
        SectionLabel('Tools · ${c.tools.length} offered'),
        if (c.tools.isEmpty)
          Panel(child: Text(c.enabled ? 'No tools reported yet.' : 'Turn it on from the dashboard to see its tools.', style: Type.callout.copyWith(color: g.muted)))
        else
          Container(
            padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 4),
            decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.lg), border: Border.all(color: g.border)),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                for (final (i, t) in c.tools.indexed)
                  Container(
                    width: double.infinity,
                    padding: const EdgeInsets.symmetric(vertical: 12),
                    decoration: BoxDecoration(border: i == c.tools.length - 1 ? null : Border(bottom: BorderSide(color: g.border))),
                    child: Text(t, style: Type.code.copyWith(color: g.text)),
                  ),
              ],
            ),
          ),
        const SizedBox(height: 16),
        Text('Calls to these tools arrive in your Inbox as approvals, rated by the server.', style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted)),
      ],
    );
  }
}
