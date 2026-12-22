import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:lucide_icons_flutter/lucide_icons.dart';

import '../api.dart';
import '../hub.dart';
import '../lock.dart';
import '../stepup.dart';
import '../ui/kit.dart';
import '../ui/scroll_motion.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'approval.dart';
import 'auto_approve.dart';
import 'chat.dart';
import 'chats.dart';
import 'emergency_stop.dart';
import 'files.dart';
import 'search.dart';
import 'operate.dart';
import 'settings.dart';

/// Everything a screen needs to talk to Gubern.
class AppScope {
  AppScope({required this.api, required this.deviceKey, required this.hub, required this.themeMode, required this.onUnpaired, this.lock});
  final GubernApi api;

  /// The app lock (null in tests and previews).
  final LockController? lock;
  final DeviceKey deviceKey;
  final Hub hub;
  final ValueNotifier<ThemeMode> themeMode;
  final VoidCallback onUnpaired;

  /// A folder the Files tab should show next (set from Search).
  final ValueNotifier<String?> filesFolder = ValueNotifier(null);

  /// Switches tabs (set by the shell).
  void Function(int tab)? goTab;

  /// Shows [path] in the Files tab.
  void showFolder(String path) {
    filesFolder.value = path;
    goTab?.call(2);
  }

  Future<void> openSearch(BuildContext context) => Navigator.push(context, MaterialPageRoute(builder: (_) => SearchScreen(scope: this)));

  Future<void> openChat(BuildContext context, {String? sessionId, String? title, ChatMode mode = ChatMode.chat}) => Navigator.push(
    context,
    MaterialPageRoute(
      builder: (_) => ChatScreen(api: api, deviceKey: deviceKey, onRevoked: onUnpaired, sessionId: sessionId, title: title, initialMode: mode),
    ),
  );

  /// The chat screen, optionally starting with a first message (New chat).
  Widget chatScreen({String? sessionId, String? title, ChatMode mode = ChatMode.chat, String? initialText, String? workspace, String? network, String? check}) => ChatScreen(
    api: api,
    deviceKey: deviceKey,
    onRevoked: onUnpaired,
    sessionId: sessionId,
    title: title,
    initialMode: mode,
    initialText: initialText,
    initialWorkspace: workspace,
    initialNetwork: network,
    initialCheck: check,
  );

  Future<void> openApproval(BuildContext context, ApprovalView a, {String back = 'Inbox'}) async {
    await Navigator.push(context, MaterialPageRoute(builder: (_) => ApprovalDetailScreen(api: api, deviceKey: deviceKey, approval: a, back: back)));
    unawaited(hub.refresh());
  }

  /// Every chat, as its own screen (the tab bar's Chat tab is home).
  Future<void> openChatHistory(BuildContext context) => Navigator.push(context, MaterialPageRoute(builder: (_) => ChatHistoryScreen(scope: this)));

  Future<void> openSettings(BuildContext context) => Navigator.push(context, MaterialPageRoute(builder: (_) => SettingsScreen(scope: this)));
}

/// The paired app: four tabs under a floating glass tab bar.
class AppShell extends StatefulWidget {
  const AppShell({super.key, required this.api, required this.deviceKey, required this.onUnpaired, required this.themeMode, this.lock});
  final LockController? lock;
  final GubernApi api;
  final DeviceKey deviceKey;
  final VoidCallback onUnpaired;
  final ValueNotifier<ThemeMode> themeMode;

  @override
  State<AppShell> createState() => _AppShellState();
}

class _AppShellState extends State<AppShell> with SingleTickerProviderStateMixin {
  late final Hub _hub = Hub(widget.api, onRevoked: widget.onUnpaired)..start();
  late final AppScope _scope = AppScope(api: widget.api, deviceKey: widget.deviceKey, hub: _hub, themeMode: widget.themeMode, onUnpaired: widget.onUnpaired, lock: widget.lock)
    ..goTab = _go;
  late final AnimationController _fade = AnimationController(vsync: this, duration: Motion.base, value: 1);
  int _tab = 0;

  @override
  void dispose() {
    _hub.dispose();
    _fade.dispose();
    super.dispose();
  }

  void _go(int i) {
    if (i == _tab) return;
    HapticFeedback.selectionClick();
    setState(() => _tab = i);
    if (!reducedMotion(context)) _fade.forward(from: 0);
  }

  @override
  Widget build(BuildContext context) {
    return ListenableBuilder(
      listenable: _hub,
      builder: (context, _) => Scaffold(
        extendBody: true,
        body: Ambient(
          child: AnimatedBuilder(
            animation: _fade,
            builder: (_, child) {
              final t = Curves.easeOutCubic.transform(_fade.value);
              return Opacity(opacity: t, child: Transform.translate(offset: Offset(0, 8 * (1 - t)), child: child));
            },
            child: IndexedStack(
              index: _tab,
              children: [
                // Only the tab on screen takes part in shared-element flights.
                HeroMode(enabled: _tab == 0, child: HomeTab(scope: _scope, onGo: _go)),
                HeroMode(enabled: _tab == 1, child: InboxTab(scope: _scope)),
                HeroMode(enabled: _tab == 2, child: FilesTab(scope: _scope)),
                HeroMode(enabled: _tab == 3, child: OperateTab(scope: _scope)),
              ],
            ),
          ),
        ),
        bottomNavigationBar: GlassTabBar(
          index: _tab,
          onTap: _go,
          tabs: [
            // Four destinations, chat first (the 2026 redesign; mockup
            // approved 2026-12-14). All chats open from Chat.
            const GlassTab(LucideIcons.messageSquare, 'Chat'),
            GlassTab(LucideIcons.inbox, 'Inbox', badge: _hub.needsYou),
            const GlassTab(LucideIcons.hardDrive, 'Files'),
            const GlassTab(LucideIcons.activity, 'Operate'),
          ],
        ),
      ),
    );
  }
}

/// A tab's large title (Display) with an optional control on the right.
class TabHeader extends StatelessWidget {
  const TabHeader({super.key, required this.scope, required this.title, this.trailing});
  final AppScope scope;
  final String title;
  final Widget? trailing;

  @override
  Widget build(BuildContext context) => Padding(
    padding: const EdgeInsets.symmetric(horizontal: 16),
    child: LargeTitle(title, trailing: trailing),
  );
}

/// A 44 square icon button in secondary text colour (header controls).
class HeaderIcon extends StatelessWidget {
  const HeaderIcon(this.icon, {super.key, required this.tooltip, required this.onTap, this.size = 24});
  final IconData icon;
  final String tooltip;
  final VoidCallback? onTap;
  final double size;

  @override
  Widget build(BuildContext context) => SizedBox.square(
    dimension: 44,
    child: IconButton(tooltip: tooltip, onPressed: onTap, icon: Icon(icon, size: size, color: context.g.secondary)),
  );
}

/// "6 min ago", "3 h ago", "yesterday" (the design's relative times).
String ago(DateTime t) {
  final d = DateTime.now().difference(t);
  if (d.inSeconds < 45) return 'just now';
  if (d.inMinutes < 60) return '${d.inMinutes} min ago';
  if (d.inHours < 24) return '${d.inHours} h ago';
  if (d.inDays == 1) return 'yesterday';
  if (d.inDays < 7) return '${d.inDays} days ago';
  return '${t.year}-${t.month.toString().padLeft(2, '0')}-${t.day.toString().padLeft(2, '0')}';
}

/// "2m 14s", "1h 05m".
String elapsed(Duration d) {
  if (d.inHours > 0) return '${d.inHours}h ${(d.inMinutes % 60).toString().padLeft(2, '0')}m';
  return '${d.inMinutes}m ${(d.inSeconds % 60).toString().padLeft(2, '0')}s';
}

/// "`tool` in `workspace`" or the request's own description.
String approvalTitle(ApprovalView a) {
  if (a.command != null && a.command!.isNotEmpty) return 'run: `${a.command}`';
  if (a.description.isNotEmpty) return a.description;
  if (a.workspace != null && a.workspace!.isNotEmpty) return '`${a.tool}` in `${a.workspace}`';
  return '`${a.tool}`';
}

// ---------------------------------------------------------------------------
// Home
// ---------------------------------------------------------------------------

class HomeTab extends StatefulWidget {
  const HomeTab({super.key, required this.scope, required this.onGo});
  final AppScope scope;
  final ValueChanged<int> onGo;
  @override
  State<HomeTab> createState() => _HomeTabState();
}

class _HomeTabState extends State<HomeTab> {
  HealingInfo? _health;
  CostInfo? _cost;
  StatusInfo? _status;
  List<SessionSummary>? _recent;
  List<RunInfo> _running = const [];
  final Map<String, String> _step = {};
  Timer? _poll;

  @override
  void initState() {
    super.initState();
    unawaited(_load());
    _poll = Timer.periodic(const Duration(seconds: 6), (_) => unawaited(_loadRuns()));
  }

  @override
  void dispose() {
    _poll?.cancel();
    super.dispose();
  }

  Future<void> _load() async {
    final api = widget.scope.api;
    final r = await Future.wait<Object?>([
      api.healing().then<Object?>((v) => v).catchError((_) => null),
      api.cost().then<Object?>((v) => v).catchError((_) => null),
      api.status().then<Object?>((v) => v).catchError((_) => null),
      api.sessions().then<Object?>((v) => v).catchError((_) => null),
    ]);
    if (!mounted) return;
    setState(() {
      _health = r[0] as HealingInfo?;
      _cost = r[1] as CostInfo?;
      _status = r[2] as StatusInfo?;
      _recent = (r[3] as List<SessionSummary>?) ?? const [];
    });
    await _loadRuns();
  }

  Future<void> _loadRuns() async {
    try {
      final runs = (await widget.scope.api.runs(limit: 10)).where((r) => r.live).toList();
      for (final r in runs.take(2)) {
        final ev = await widget.scope.api.activity(sessionId: r.sessionId, limit: 12);
        final last = ev.lastWhere((e) => e.type == 'tool_start', orElse: () => ev.isEmpty ? RunEvent(const {}) : ev.last);
        if (last.tool.isNotEmpty) _step[r.id] = last.label.isEmpty ? last.tool : '${last.tool} ${last.label}';
      }
      if (mounted) setState(() => _running = runs);
    } catch (_) {}
  }

  String _greeting() {
    final h = DateTime.now().hour;
    return h < 5 ? 'Good evening' : h < 12 ? 'Good morning' : (h < 18 ? 'Good afternoon' : 'Good evening');
  }

  String _titleFor(String sessionId) {
    for (final s in _recent ?? const <SessionSummary>[]) {
      if (s.id == sessionId) return s.title;
    }
    return sessionId;
  }

  @override
  Widget build(BuildContext context) {
    final s = widget.scope;
    final hub = s.hub;
    final g = context.g;
    final name = hub.me?.name ?? '';
    final first = name.split(' ').first;
    return SafeArea(
      bottom: false,
      child: GubernRefresh(
        onRefresh: () => Future.wait([hub.refresh(), _load()]),
        child: ListView(
          padding: EdgeInsets.fromLTRB(16, 0, 16, GlassTabBar.reserve(context)),
          children: [
            SizedBox(
              height: 40,
              child: Row(
                mainAxisAlignment: MainAxisAlignment.end,
                children: [
                HeaderIcon(LucideIcons.search, tooltip: 'Search', onTap: () => unawaited(s.openSearch(context))),
                const SizedBox(width: 4),
                Semantics(
                  button: true,
                  label: 'Settings and account',
                  excludeSemantics: true,
                  child: GestureDetector(
                    onTap: () => s.openSettings(context),
                    child: Container(
                      width: 32,
                      height: 32,
                      alignment: Alignment.center,
                      decoration: BoxDecoration(color: g.surface3, shape: BoxShape.circle),
                      child: Text(name.isEmpty ? '·' : name.characters.first.toUpperCase(), style: Type.bodyStrong.copyWith(color: g.text)),
                    ),
                  ),
                ),
                ],
              ),
            ),
            const SizedBox(height: 6),
            FadeSlideIn(child: Text(first.isEmpty ? _greeting() : '${_greeting()}, $first', style: Type.display.copyWith(color: g.text))),
            const SizedBox(height: 6),
            FadeSlideIn(delay: const Duration(milliseconds: 40), child: _SystemLine(hub: hub, health: _health, status: _status, cost: _cost)),
            const SizedBox(height: 24),
            FadeSlideIn(delay: const Duration(milliseconds: 80), child: _NeedsYou(scope: s, onOpenInbox: () => widget.onGo(1))),
            if (_running.isNotEmpty) ...[
              const SizedBox(height: 24),
              const SectionLabel('Running now'),
              for (final r in _running.take(2))
                Padding(
                  padding: const EdgeInsets.only(bottom: 10),
                  child: FadeSlideIn(
                    child: _RunCard(
                      run: r,
                      title: r.title.isNotEmpty ? r.title : _titleFor(r.sessionId),
                      step: _step[r.id],
                      model: _cost?.provider ?? '',
                      onOpen: () => s.openChat(context, sessionId: r.sessionId, title: r.title.isNotEmpty ? r.title : _titleFor(r.sessionId)),
                      onStop: () async {
                        HapticFeedback.mediumImpact();
                        try {
                          await s.api.cancelRun(r.id);
                        } catch (_) {}
                        unawaited(_loadRuns());
                      },
                    ),
                  ),
                ),
            ],
            const SizedBox(height: 24),
            SectionLabel('Recent', trailing: _recent != null && _recent!.isNotEmpty ? _TextLink('All', onTap: () => unawaited(s.openChatHistory(context))) : null),
            if (_recent == null)
              const SkeletonList(count: 1)
            else if (_recent!.isEmpty)
              Panel(child: Text('No chats yet. Start one from Chats.', style: Type.callout.copyWith(color: g.muted)))
            else
              SizedBox(
                height: 120,
                child: ListView.separated(
                  scrollDirection: Axis.horizontal,
                  clipBehavior: Clip.none,
                  itemCount: hub.withPending(_recent!).take(8).length,
                  separatorBuilder: (_, _) => const SizedBox(width: 12),
                  itemBuilder: (context, i) {
                    final x = hub.withPending(_recent!)[i];
                    return _RecentTile(session: x, onTap: () => s.openChat(context, sessionId: x.id, title: x.title));
                  },
                ),
              ),
          ],
        ),
      ),
    );
  }
}

class _TextLink extends StatelessWidget {
  const _TextLink(this.label, {required this.onTap});
  final String label;
  final VoidCallback onTap;
  @override
  Widget build(BuildContext context) => GestureDetector(
    onTap: onTap,
    behavior: HitTestBehavior.opaque,
    child: Padding(padding: const EdgeInsets.only(left: 12), child: Text(label, style: Type.captionStrong.copyWith(color: context.g.brandText))),
  );
}

/// "● All systems healthy · 12 routes · 3 nodes · $1.20 of $10 today".
class _SystemLine extends StatelessWidget {
  const _SystemLine({required this.hub, required this.health, required this.status, required this.cost});
  final Hub hub;
  final HealingInfo? health;
  final StatusInfo? status;
  final CostInfo? cost;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final failing = health?.failing ?? 0;
    final Color dot;
    final String lead;
    if (!hub.online) {
      dot = g.warn;
      lead = 'Reconnecting to ${hub.host}…';
    } else if (failing > 0) {
      dot = g.critical;
      lead = '`$failing` check${failing == 1 ? '' : 's'} failing';
    } else {
      dot = g.ok;
      lead = health == null ? 'Connected to ${hub.host}' : 'All systems healthy';
    }
    final parts = <String>[lead];
    if (status != null) parts.add('`${status!.routes}` route${status!.routes == 1 ? '' : 's'}');
    final c = cost;
    if (c != null && c.dailyBudget > 0) {
      parts.add('`\$${c.totalUsd.toStringAsFixed(2)}` of `\$${c.dailyBudget.toStringAsFixed(c.dailyBudget % 1 == 0 ? 0 : 2)}` today');
    } else if (c != null) {
      parts.add('`\$${c.totalUsd.toStringAsFixed(2)}` today');
    }
    return Row(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        Padding(
          padding: const EdgeInsets.only(top: 6),
          child: Container(width: 8, height: 8, decoration: BoxDecoration(color: dot, shape: BoxShape.circle)),
        ),
        const SizedBox(width: 8),
        Expanded(child: MixedText(parts.join(' · '), style: Type.callout.copyWith(color: g.secondary), codeDelta: 0)),
      ],
    );
  }
}

/// Needs you: approvals and alerts in one grouped card.
class _NeedsYou extends StatelessWidget {
  const _NeedsYou({required this.scope, required this.onOpenInbox});
  final AppScope scope;
  final VoidCallback onOpenInbox;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final hub = scope.hub;
    final alerts = hub.alerts;
    final n = hub.pending.length + alerts.length;
    final rows = <Widget>[
      for (final a in hub.pending.take(3)) ApprovalRow(a: a, onTap: () => scope.openApproval(context, a, back: 'Home')),
      for (final a in alerts.take(2)) _AlertRow(a: a, onTap: onOpenInbox),
    ];
    return Column(
      crossAxisAlignment: CrossAxisAlignment.stretch,
      children: [
        EmergencyStopBanner(hub: hub),
        AutoApproveBanner(hub: hub),
        SectionLabel('Needs you', count: hub.loaded && n > 0 ? n : null),
        if (!hub.loaded)
          const Panel(child: Column(crossAxisAlignment: CrossAxisAlignment.start, children: [Skeleton(width: 120), SizedBox(height: 12), Skeleton(width: 220)]))
        else if (n == 0 && !hub.online)
          // Offline: "nothing waiting" can't be known, so don't say it.
          Panel(
            child: Row(
              children: [
                IconTile(LucideIcons.wifiOff, color: g.warnText),
                const SizedBox(width: 12),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text("Can't check right now", style: Type.bodyStrong.copyWith(color: g.text)),
                      Text(offlineNote(hub), style: Type.callout.copyWith(color: g.muted)),
                    ],
                  ),
                ),
              ],
            ),
          )
        else if (n == 0)
          Panel(
            child: Row(
              children: [
                IconTile(LucideIcons.shieldCheck, color: g.ok),
                const SizedBox(width: 12),
                Expanded(
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      Text('All clear', style: Type.bodyStrong.copyWith(color: g.text)),
                      Text('Nothing is waiting for you.', style: Type.callout.copyWith(color: g.muted)),
                    ],
                  ),
                ),
              ],
            ),
          )
        else
          Panel(
            padding: EdgeInsets.zero,
            child: Column(
              children: [
                for (final (i, r) in rows.indexed) ...[
                  if (i > 0) Padding(padding: const EdgeInsets.only(left: 64, right: 8), child: Divider(color: g.divider, height: 1)),
                  r,
                ],
              ],
            ),
          ),
      ],
    );
  }
}

/// A pending approval in Home's Needs you card.
class ApprovalRow extends StatelessWidget {
  const ApprovalRow({super.key, required this.a, required this.onTap});
  final ApprovalView a;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final rc = g.risk(a.risk);
    final where = a.workspace != null && a.workspace!.isNotEmpty ? '`${a.tool}` in `${a.workspace}`' : (a.description.isEmpty ? '`${a.tool}`' : a.description);
    return InkWell(
      onTap: onTap,
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 12),
        child: Row(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            IconTile(toolIcon(a.tool), color: rc),
            const SizedBox(width: 12),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Row(children: [Pill(label: riskLabel(a.risk), color: rc, textColor: g.riskText(a.risk), icon: riskIcon(a.risk)), const Spacer(), Countdown(a.expiresAt)]),
                  const SizedBox(height: 6),
                  MixedText(where, style: Type.bodyStrong.copyWith(color: g.text), maxLines: 2),
                  if (a.command != null && a.command!.isNotEmpty) ...[
                    const SizedBox(height: 6),
                    Text(a.command!, maxLines: 2, overflow: TextOverflow.ellipsis, style: Type.codeSmall.copyWith(color: g.muted)),
                  ],
                ],
              ),
            ),
          ],
        ),
      ),
    );
  }
}

class _AlertRow extends StatelessWidget {
  const _AlertRow({required this.a, required this.onTap});
  final AttentionItem a;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final c = a.severity == 'critical' ? g.critical : (a.severity == 'warning' ? g.warn : g.brand);
    return InkWell(
      onTap: onTap,
      child: Padding(
        padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 12),
        child: Row(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            IconTile(alertIcon(a.kind), color: c),
            const SizedBox(width: 12),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(a.title, style: Type.bodyStrong.copyWith(color: g.text)),
                  if (a.detail.isNotEmpty) ...[
                    const SizedBox(height: 4),
                    Text(a.detail, maxLines: 2, overflow: TextOverflow.ellipsis, style: Type.codeSmall.copyWith(color: g.muted)),
                  ],
                ],
              ),
            ),
            const SizedBox(width: 12),
            Padding(padding: const EdgeInsets.only(top: 3), child: Icon(LucideIcons.chevronRight, size: 16, color: g.muted)),
          ],
        ),
      ),
    );
  }
}

IconData alertIcon(String kind) => switch (kind) {
  'check' => LucideIcons.heartPulse,
  'slo' => LucideIcons.gauge,
  'checkpoint' => LucideIcons.flag,
  'route' || 'backend' => LucideIcons.route,
  _ => LucideIcons.bell,
};

/// An active run: title and elapsed time, the current step, a progress line,
/// context tags and Stop.
class _RunCard extends StatefulWidget {
  const _RunCard({required this.run, required this.title, required this.step, required this.model, required this.onOpen, required this.onStop});
  final RunInfo run;
  final String title;
  final String? step;
  final String model;
  final VoidCallback onOpen, onStop;

  @override
  State<_RunCard> createState() => _RunCardState();
}

class _RunCardState extends State<_RunCard> with SingleTickerProviderStateMixin {
  late final AnimationController _c = AnimationController(vsync: this, duration: const Duration(milliseconds: 1600));
  Timer? _tick;

  @override
  void initState() {
    super.initState();
    _tick = Timer.periodic(const Duration(seconds: 1), (_) {
      if (mounted) setState(() {});
    });
  }

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (reducedMotion(context)) {
      _c.stop();
    } else if (!_c.isAnimating) {
      _c.repeat();
    }
  }

  @override
  void dispose() {
    _tick?.cancel();
    _c.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final r = widget.run;
    final waiting = r.status == 'waiting' || r.status == 'awaiting_approval';
    return Panel(
      onTap: widget.onOpen,
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Padding(
                padding: const EdgeInsets.only(top: 7.5),
                child: SizedBox.square(dimension: 8, child: OverflowBox(maxWidth: 12, maxHeight: 12, child: PulseDot(color: waiting ? g.warn : g.brand, live: !waiting))),
              ),
              const SizedBox(width: 8),
              Expanded(child: Text(widget.title, maxLines: 2, overflow: TextOverflow.ellipsis, style: Type.bodyStrong.copyWith(color: g.text))),
              if (r.startedAt != null) Text(elapsed(DateTime.now().difference(r.startedAt!)), style: Type.codeSmall.copyWith(color: g.secondary)),
            ],
          ),
          const SizedBox(height: 12),
          Container(
            width: double.infinity,
            padding: const EdgeInsets.symmetric(horizontal: 10, vertical: 6),
            decoration: BoxDecoration(color: g.surfaceHigh, borderRadius: BorderRadius.circular(Radii.xs)),
            child: Row(
              children: [
                Icon(waiting ? LucideIcons.hand : LucideIcons.fileText, size: 16, color: g.secondary),
                const SizedBox(width: 8),
                Expanded(
                  child: Text(
                    waiting ? 'Waiting for your approval' : (widget.step ?? 'Thinking…'),
                    maxLines: 1,
                    overflow: TextOverflow.ellipsis,
                    style: Type.codeSmall.copyWith(color: g.secondary),
                  ),
                ),
              ],
            ),
          ),
          const SizedBox(height: 12),
          // A 2 px line; the brand segment sweeps while the run works.
          SizedBox(
            height: 2,
            child: LayoutBuilder(
              builder: (context, c) => AnimatedBuilder(
                animation: _c,
                builder: (_, _) {
                  final w = c.maxWidth * .27;
                  final x = reducedMotion(context) ? 0.0 : (c.maxWidth + w) * _c.value - w;
                  return ClipRect(
                    child: Stack(
                      children: [
                        Container(color: g.surface3),
                        Positioned(left: x, width: w, top: 0, bottom: 0, child: Container(color: waiting ? g.warn : g.brand)),
                      ],
                    ),
                  );
                },
              ),
            ),
          ),
          const SizedBox(height: 12),
          Row(
            children: [
              Flexible(child: Tag(r.sessionId)),
              if (widget.model.isNotEmpty) ...[const SizedBox(width: 6), Tag(widget.model)],
              const Spacer(),
              Semantics(
                button: true,
                label: 'Stop ${widget.title}',
                excludeSemantics: true,
                child: GestureDetector(
                  behavior: HitTestBehavior.opaque,
                  onTap: widget.onStop,
                  child: SizedBox(
                    height: 44,
                    child: Center(child: Padding(padding: const EdgeInsets.only(left: 12), child: Text('Stop', style: Type.calloutStrong.copyWith(color: g.critical)))),
                  ),
                ),
              ),
            ],
          ),
        ],
      ),
    );
  }
}

class _RecentTile extends StatelessWidget {
  const _RecentTile({required this.session, required this.onTap});
  final SessionSummary session;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Pressable(
      onTap: onTap,
      child: Container(
        width: 148,
        height: 120,
        padding: const EdgeInsets.all(10),
        decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.tile)),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            IconTile(LucideIcons.messageSquare, color: g.brand, size: 32, alpha: .16),
            const SizedBox(height: 6),
            Expanded(child: Text(session.title, maxLines: 2, overflow: TextOverflow.ellipsis, style: Type.bodyStrong.copyWith(color: g.text))),
            Text('Chat · ${ago(session.updatedAt)}', maxLines: 1, overflow: TextOverflow.ellipsis, style: Type.caption.copyWith(color: g.muted)),
          ],
        ),
      ),
    );
  }
}

/// A full approval card (Inbox): a risk marker on the left edge, risk and
/// time left, what it does, and where it came from.
class ApprovalCard extends StatelessWidget {
  const ApprovalCard({super.key, required this.a, required this.onTap});
  final ApprovalView a;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final rc = g.risk(a.risk);
    final marked = rc != g.ok;
    return Pressable(
      onTap: onTap,
      child: HeroMode(
        enabled: !reducedMotion(context),
        child: Hero(
          tag: 'approval-${a.id}',
          flightShuttleBuilder: approvalShuttle,
          child: Material(type: MaterialType.transparency, child: _card(context, g, rc, marked)),
        ),
      ),
    );
  }

  Widget _card(BuildContext context, GubernColors g, Color rc, bool marked) {
    return Container(
        decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.lg), border: Border.all(color: g.border)),
        child: Stack(
          children: [
            if (marked)
              Positioned(
                left: -1,
                top: 13,
                bottom: 13,
                child: Container(width: 3, decoration: BoxDecoration(color: rc, borderRadius: BorderRadius.circular(Radii.pill))),
              ),
            Padding(
              padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 14),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Row(children: [RiskBadge(a.risk), const Spacer(), Countdown(a.expiresAt)]),
                  const SizedBox(height: 8),
                  MixedText(approvalTitle(a), style: Type.bodyStrong.copyWith(color: g.text), maxLines: 3),
                  const SizedBox(height: 8),
                  MixedText('`${a.tool}` · via agent', style: Type.caption.copyWith(color: g.muted), codeDelta: 0),
                  const SizedBox(height: 2),
                  Text(a.sessionId, style: Type.codeSmall.copyWith(color: g.muted)),
                ],
              ),
            ),
          ],
        ),
    );
  }
}

// ---------------------------------------------------------------------------
// Inbox
// ---------------------------------------------------------------------------

class InboxTab extends StatefulWidget {
  const InboxTab({super.key, required this.scope});
  final AppScope scope;
  @override
  State<InboxTab> createState() => _InboxTabState();
}

class _InboxTabState extends State<InboxTab> {
  int _seg = 0;
  String _risk = 'all';
  List<RunEvent>? _activity;

  Future<void> _loadActivity() async {
    try {
      final a = await widget.scope.api.activity(limit: 80);
      if (mounted) setState(() => _activity = a.reversed.toList());
    } catch (_) {
      if (mounted) setState(() => _activity = const []);
    }
  }

  Future<void> _filter() async {
    final g = context.g;
    final v = await showModalBottomSheet<String>(
      context: context,
      builder: (context) => SafeArea(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Padding(padding: const EdgeInsets.fromLTRB(20, 0, 20, 8), child: Text('Show approvals', style: Type.headline.copyWith(color: g.text))),
            for (final (k, l) in const [('all', 'All risks'), ('high', 'High risk'), ('medium', 'Medium risk'), ('low', 'Low risk')])
              ListTile(
                title: Text(l, style: Type.body.copyWith(color: g.text)),
                trailing: _risk == k ? Icon(LucideIcons.check, color: g.brandText, size: 20) : null,
                onTap: () => Navigator.pop(context, k),
              ),
            const SizedBox(height: 8),
          ],
        ),
      ),
    );
    if (v != null && mounted) setState(() => _risk = v);
  }

  bool _keep(ApprovalView a) {
    final r = a.risk.toUpperCase();
    return switch (_risk) {
      'high' => a.highRisk,
      'medium' => r.startsWith('MEDIUM'),
      'low' => !a.highRisk && !r.startsWith('MEDIUM'),
      _ => true,
    };
  }

  @override
  Widget build(BuildContext context) {
    final s = widget.scope;
    final hub = s.hub;
    final g = context.g;
    return SafeArea(
      bottom: false,
      child: CollapsingTitle(title: 'Inbox', child: GubernRefresh(
        onRefresh: () => _seg == 2 ? _loadActivity() : hub.refresh(),
        child: ListView(
          physics: const AlwaysScrollableScrollPhysics(),
          padding: EdgeInsets.fromLTRB(16, 0, 16, GlassTabBar.reserve(context)),
          children: [
            LargeTitle(
              'Inbox',
              trailing: Row(
                mainAxisSize: MainAxisSize.min,
                children: [
                  HeaderIcon(LucideIcons.search, tooltip: 'Search', onTap: () => unawaited(s.openSearch(context))),
                  if (_seg == 0)
                    Stack(
                      children: [
                        HeaderIcon(LucideIcons.slidersHorizontal, tooltip: 'Filter approvals', onTap: _filter),
                        if (_risk != 'all') Positioned(right: 10, top: 10, child: Container(width: 7, height: 7, decoration: BoxDecoration(color: g.brand, shape: BoxShape.circle))),
                      ],
                    ),
                ],
              ),
            ),
            const SizedBox(height: 16),
            EmergencyStopBanner(hub: widget.scope.hub),
            AutoApproveBanner(hub: widget.scope.hub),
            Segments(
              labels: [
                'Approvals${hub.pending.isEmpty ? '' : ' ${hub.pending.length}'}',
                'Alerts${hub.alerts.isEmpty ? '' : ' ${hub.alerts.length}'}',
                'Activity',
              ],
              index: _seg,
              onChanged: (v) {
                setState(() => _seg = v);
                if (_seg == 2 && _activity == null) unawaited(_loadActivity());
              },
            ),
            const SizedBox(height: 24),
            AnimatedSwitcher(duration: Motion.base, child: KeyedSubtree(key: ValueKey(_seg), child: _body(context))),
          ],
        ),
      )),
    );
  }

  Widget _body(BuildContext context) {
    final s = widget.scope;
    final hub = s.hub;
    final g = context.g;
    switch (_seg) {
      case 0:
        if (!hub.loaded) return const SkeletonList(count: 3);
        final list = hub.pending.where(_keep).toList();
        if (hub.pending.isEmpty && !hub.online) {
          return EmptyState(
            icon: LucideIcons.wifiOff,
            color: g.warnText,
            title: "Can't check right now",
            body: offlineNote(hub),
          );
        }
        if (hub.pending.isEmpty) {
          return EmptyState(
            icon: LucideIcons.shieldCheck,
            color: g.ok,
            title: 'All clear',
            body: 'Nothing is waiting for you. When an agent wants to do something risky, it shows up here.',
          );
        }
        return Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            if (!hub.online)
              Padding(
                padding: const EdgeInsets.only(bottom: 12),
                child: Text(offlineNote(hub), style: Type.callout.copyWith(color: g.warnText)),
              ),
            SectionLabel('Waiting', count: list.length, gap: 12),
            if (list.isEmpty) Text('Nothing at this risk level. Change the filter to see the rest.', style: Type.callout.copyWith(color: g.muted)),
            for (final (i, a) in list.indexed)
              FadeSlideIn.indexed(
                i,
                key: ValueKey(a.id),
                child: Padding(
                  padding: const EdgeInsets.only(bottom: 12),
                  child: InboxSwipe(a: a, scope: s, child: ApprovalCard(a: a, onTap: () => s.openApproval(context, a))),
                ),
              ),
          ],
        );
      case 1:
        final alerts = hub.alerts;
        if (alerts.isEmpty) {
          return const EmptyState(icon: LucideIcons.bellOff, title: 'No alerts', body: 'Failing health checks, SLO burn and checkpoints show up here.');
        }
        return Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            SectionLabel('Open', count: alerts.length, gap: 12),
            for (final (i, a) in alerts.indexed)
              FadeSlideIn.indexed(i, key: ValueKey(a.id), child: Padding(padding: const EdgeInsets.only(bottom: 12), child: _AlertCard(a))),
          ],
        );
      default:
        final act = _activity;
        if (act == null) return const SkeletonList(count: 4);
        if (act.isEmpty) return const EmptyState(icon: LucideIcons.history, title: 'No activity yet', body: 'Tool steps, approvals and runs appear here as agents work.');
        return Column(
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            const SectionLabel('Latest', gap: 12),
            for (final (i, e) in act.indexed) FadeSlideIn.indexed(i, child: ActivityRow(e, last: i == act.length - 1)),
          ],
        );
    }
  }
}

class _AlertCard extends StatelessWidget {
  const _AlertCard(this.a);
  final AttentionItem a;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final c = switch (a.severity) {
      'critical' => g.critical,
      'warning' => g.warn,
      _ => g.brand,
    };
    final text = c == g.warn ? g.warnText : (c == g.brand ? g.brandText : c);
    return Container(
      decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.lg), border: Border.all(color: g.border)),
      child: Stack(
        children: [
          Positioned(left: -1, top: 13, bottom: 13, child: Container(width: 3, decoration: BoxDecoration(color: c, borderRadius: BorderRadius.circular(Radii.pill)))),
          Padding(
            padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 14),
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Row(
                  children: [
                    Pill(label: a.severity[0].toUpperCase() + a.severity.substring(1), color: c, textColor: text, icon: alertIcon(a.kind), large: true),
                    const Spacer(),
                    Text(ago(a.at), style: Type.codeSmall.copyWith(color: g.secondary)),
                  ],
                ),
                const SizedBox(height: 8),
                Text(a.title, style: Type.bodyStrong.copyWith(color: g.text)),
                if (a.detail.isNotEmpty) ...[const SizedBox(height: 4), Text(a.detail, style: Type.codeSmall.copyWith(color: g.muted))],
              ],
            ),
          ),
        ],
      ),
    );
  }
}

/// One timeline entry: a tinted square on a rail, what happened, and when.
class ActivityRow extends StatelessWidget {
  const ActivityRow(this.e, {super.key, this.last = false});
  final RunEvent e;
  final bool last;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final (IconData icon, Color c, String text) = switch (e.type) {
      'run_started' => (LucideIcons.play, g.brand, 'Run started'),
      'run_finished' => (
        e.status == 'failed' ? LucideIcons.circleAlert : (e.status == 'cancelled' ? LucideIcons.square : LucideIcons.flag),
        e.status == 'failed' ? g.critical : (e.status == 'cancelled' ? g.warn : g.ok),
        'Run ${e.status.isEmpty ? 'finished' : e.status}',
      ),
      'tool_start' => (toolIcon(e.tool), g.brandText, e.label.isEmpty ? e.tool : e.label),
      'tool_end' => (
        e.status == 'failed' ? LucideIcons.x : LucideIcons.check,
        e.status == 'failed' ? g.critical : g.ok,
        '${e.label.isEmpty ? e.tool : e.label} ${e.status == 'failed' ? 'failed' : 'done'}',
      ),
      'approval_required' => (LucideIcons.hand, g.warn, 'Approval asked: ${e.approval?['description'] ?? e.tool}'),
      'approval_decided' => (
        e.status == 'approved' ? LucideIcons.shieldCheck : LucideIcons.ban,
        e.status == 'approved' ? g.ok : g.critical,
        '${e.status == 'approved' ? 'Approved' : 'Rejected'}${e.decidedBy.isEmpty ? '' : ' by ${e.decidedBy}'}${e.decidedVia.isEmpty ? '' : ' via ${e.decidedVia}'}',
      ),
      _ => (LucideIcons.circle, g.muted, e.type),
    };
    return IntrinsicHeight(
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          SizedBox(
            width: 28,
            child: Column(
              children: [
                Container(
                  width: 24,
                  height: 24,
                  decoration: BoxDecoration(color: c.withValues(alpha: .12), borderRadius: BorderRadius.circular(Radii.xs)),
                  child: Icon(icon, size: 14, color: c),
                ),
                if (!last) Expanded(child: Container(width: 1, color: g.border)),
              ],
            ),
          ),
          const SizedBox(width: 10),
          Expanded(
            child: Padding(
              padding: const EdgeInsets.only(bottom: 16, top: 2),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(text, maxLines: 2, overflow: TextOverflow.ellipsis, style: Type.callout.copyWith(color: g.text)),
                  const SizedBox(height: 2),
                  Text('${ago(e.at)} · ${e.sessionId}', style: Type.codeSmall.copyWith(color: g.muted)),
                ],
              ),
            ),
          ),
        ],
      ),
    );
  }
}

/// What the phone can honestly say while the server can't be reached: that it
/// is reconnecting, and how old its last answer is. Pending approvals may be
/// waiting that it can't see.
String offlineNote(Hub hub) {
  final t = hub.updated;
  final when = t == null ? "It hasn't reached the server yet" : 'Last checked ${_hhmm(t)}';
  return 'Reconnecting to ${hub.host}. $when; approvals may be waiting.';
}

String _hhmm(DateTime t) => '${t.hour.toString().padLeft(2, '0')}:${t.minute.toString().padLeft(2, '0')}';

/// Swiping an Inbox row opens its actions (R15, UX spec §4.3): Review,
/// Reject (after a confirmation) and Copy hash. No gesture approves: the row
/// never dismisses, and approving is only possible on the approval screen
/// with its slider or button.
class InboxSwipe extends StatelessWidget {
  const InboxSwipe({super.key, required this.a, required this.scope, required this.child});
  final ApprovalView a;
  final AppScope scope;
  final Widget child;

  @override
  Widget build(BuildContext context) {
    return Dismissible(
      key: ValueKey('swipe-${a.id}'),
      direction: DismissDirection.horizontal,
      // Never dismissed: the swipe only opens the actions.
      confirmDismiss: (_) async {
        await _actions(context);
        return false;
      },
      // Long-press opens the same menu, with a light haptic (R15).
      child: GestureDetector(
        behavior: HitTestBehavior.translucent,
        onLongPress: () {
          HapticFeedback.lightImpact();
          unawaited(_actions(context));
        },
        child: child,
      ),
    );
  }

  Future<void> _actions(BuildContext context) async {
    final g = context.g;
    final choice = await showModalBottomSheet<String>(
      context: context,
      builder: (context) => SafeArea(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            ListTile(leading: const Icon(LucideIcons.listChecks), title: const Text('Review'), onTap: () => Navigator.pop(context, 'review')),
            ListTile(leading: Icon(LucideIcons.x, color: g.critical), title: const Text('Reject…'), onTap: () => Navigator.pop(context, 'reject')),
            ListTile(leading: const Icon(LucideIcons.copy), title: const Text('Copy hash'), onTap: () => Navigator.pop(context, 'copy')),
          ],
        ),
      ),
    );
    if (!context.mounted || choice == null) return;
    switch (choice) {
      case 'review':
        await scope.openApproval(context, a);
      case 'copy':
        await Clipboard.setData(ClipboardData(text: a.actionHash));
      case 'reject':
        final sure = await showDialog<bool>(
          context: context,
          builder: (context) => AlertDialog(
            title: const Text('Reject this request?'),
            content: Text('The agent is told it was rejected and nothing is run: ${approvalTitle(a)}'),
            actions: [
              TextButton(onPressed: () => Navigator.pop(context, false), child: const Text('Cancel')),
              TextButton(key: const ValueKey('confirm-reject'), onPressed: () => Navigator.pop(context, true), child: const Text('Reject')),
            ],
          ),
        );
        if (sure == true && context.mounted) {
          try {
            await scope.api.reject(a);
          } catch (_) {
            // The approval screen shows the state on the next refresh.
          }
          unawaited(scope.hub.refresh());
        }
    }
  }
}

/// Every chat, pushed from the Chat tab.
class ChatHistoryScreen extends StatelessWidget {
  const ChatHistoryScreen({super.key, required this.scope});
  final AppScope scope;

  @override
  Widget build(BuildContext context) => Scaffold(
    body: Ambient(
      child: Column(
        children: [
          SafeArea(bottom: false, child: NavHeader(title: '', back: 'Chat')),
          Expanded(child: MediaQuery.removePadding(context: context, removeTop: true, child: ChatsTab(scope: scope))),
        ],
      ),
    ),
  );
}
