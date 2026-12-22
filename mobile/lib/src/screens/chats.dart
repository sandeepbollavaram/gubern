import 'dart:async';
import 'dart:ui' show ImageFilter;

import 'package:flutter/material.dart';
import 'package:lucide_icons_flutter/lucide_icons.dart';

import '../api.dart';
import '../ui/kit.dart';
import '../ui/scroll_motion.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'shell.dart';

/// Chats (Figma "Chats"): a search field, conversations grouped by day with
/// a status mark (done, waiting on you, working, interrupted), and a glass
/// new-chat button that opens the New chat sheet.
class ChatsTab extends StatefulWidget {
  const ChatsTab({super.key, required this.scope});
  final AppScope scope;
  @override
  State<ChatsTab> createState() => _ChatsTabState();
}

class _ChatsTabState extends State<ChatsTab> {
  List<SessionSummary>? _all;
  Set<String> _live = const {};
  String? _error;
  String _q = '';

  @override
  void initState() {
    super.initState();
    unawaited(_load());
  }

  Future<void> _load() async {
    try {
      final s = await widget.scope.api.sessions();
      final runs = await widget.scope.api.runs(limit: 20).catchError((_) => <RunInfo>[]);
      if (mounted) {
        setState(() {
          _all = s;
          _live = {for (final r in runs.where((r) => r.live)) r.sessionId};
          _error = null;
        });
      }
    } catch (e) {
      if (mounted) setState(() => (_all ??= const [], _error = "Couldn't load chats."));
    }
  }

  Future<void> _open({String? id, String? title}) async {
    await widget.scope.openChat(context, sessionId: id, title: title);
    unawaited(_load());
  }

  Future<void> _new() async {
    final r = await showNewChatSheet(context, widget.scope);
    if (r == null || !mounted) return;
    await Navigator.push(
      context,
      MaterialPageRoute(builder: (_) => widget.scope.chatScreen(mode: r.mode, initialText: r.text, workspace: r.workspace, network: r.network, check: r.check)),
    );
    unawaited(_load());
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final hub = widget.scope.hub;
    final q = _q.toLowerCase();
    final list = hub.withPending(_all ?? const <SessionSummary>[]).where((s) => q.isEmpty || s.title.toLowerCase().contains(q) || s.id.contains(q)).toList();
    final now = DateTime.now();
    final today = DateTime(now.year, now.month, now.day);
    final groups = <String, List<SessionSummary>>{};
    for (final s in list) {
      final d = DateTime(s.updatedAt.year, s.updatedAt.month, s.updatedAt.day);
      final key = d == today ? 'Today' : (today.difference(d).inDays == 1 ? 'Yesterday' : (today.difference(d).inDays < 7 ? 'This week' : 'Earlier'));
      groups.putIfAbsent(key, () => []).add(s);
    }
    return Stack(
      children: [
        SafeArea(
          bottom: false,
          child: CollapsingTitle(title: 'Chats', child: GubernRefresh(
            onRefresh: _load,
            child: ListView(
              physics: const AlwaysScrollableScrollPhysics(),
              padding: EdgeInsets.fromLTRB(16, 0, 16, GlassTabBar.reserve(context) + 48),
              children: [
                LargeTitle('Chats', trailing: HeaderIcon(LucideIcons.search, tooltip: 'Search every message', onTap: () => unawaited(widget.scope.openSearch(context)))),
                const SizedBox(height: 16),
                _SearchField(onChanged: (v) => setState(() => _q = v)),
                const SizedBox(height: 28),
                if (_error != null) ...[Notice(text: _error!, color: g.warn, icon: LucideIcons.cloudOff), const SizedBox(height: 16)],
                if (_all == null)
                  const SkeletonList(count: 5)
                else if (list.isEmpty)
                  EmptyState(
                    icon: LucideIcons.messageSquare,
                    title: _q.isEmpty ? 'No chats yet' : 'No matches',
                    body: _q.isEmpty ? 'Start a chat or give an agent a task. Chats from the dashboard show up here too.' : 'Try a different word.',
                  )
                else
                  for (final e in groups.entries) ...[
                    SectionLabel(e.key),
                    for (final (i, s) in e.value.indexed)
                      FadeSlideIn.indexed(
                        i,
                        key: ValueKey(s.id),
                        child: SessionRow(
                          session: s,
                          needsApproval: hub.pending.any((a) => a.sessionId == s.id),
                          approval: hub.pending.where((a) => a.sessionId == s.id).firstOrNull,
                          running: _live.contains(s.id),
                          onTap: () => _open(id: s.id, title: s.title),
                        ),
                      ),
                    const SizedBox(height: 28),
                  ],
              ],
            ),
          )),
        ),
        Positioned(
          right: 16,
          bottom: GlassTabBar.reserve(context) - 8,
          child: Semantics(
            button: true,
            label: 'New chat',
            excludeSemantics: true,
            child: GestureDetector(
              onTap: _new,
              child: ClipOval(
                child: BackdropFilter(
                  filter: ImageFilter.blur(sigmaX: 10, sigmaY: 10),
                  child: Container(
                    width: 56,
                    height: 56,
                    decoration: BoxDecoration(
                      color: g.ambient ? const Color(0xB31A1D24) : g.surface.withValues(alpha: .85),
                      shape: BoxShape.circle,
                      border: Border.all(color: g.border),
                    ),
                    child: Icon(LucideIcons.penLine, size: 24, color: g.brandText),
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

class _SearchField extends StatelessWidget {
  const _SearchField({required this.onChanged});
  final ValueChanged<String> onChanged;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Container(
      height: 40,
      padding: const EdgeInsets.symmetric(horizontal: 12),
      decoration: BoxDecoration(color: g.surfaceHigh, borderRadius: BorderRadius.circular(Radii.code)),
      child: Row(
        children: [
          Icon(LucideIcons.search, size: 20, color: g.muted),
          const SizedBox(width: 8),
          Expanded(
            child: TextField(
              onChanged: onChanged,
              style: Type.body.copyWith(color: g.text),
              decoration: InputDecoration(
                hintText: 'Search chats',
                hintStyle: Type.body.copyWith(color: g.muted),
                filled: false,
                isCollapsed: true,
                contentPadding: EdgeInsets.zero,
                border: InputBorder.none,
                enabledBorder: InputBorder.none,
                focusedBorder: InputBorder.none,
              ),
            ),
          ),
        ],
      ),
    );
  }
}

String _clock(DateTime t) {
  final now = DateTime.now();
  if (now.difference(t).inSeconds < 60) return 'now';
  final d = DateTime(t.year, t.month, t.day);
  final today = DateTime(now.year, now.month, now.day);
  if (d == today) {
    final h = t.hour % 12 == 0 ? 12 : t.hour % 12;
    return '$h:${t.minute.toString().padLeft(2, '0')} ${t.hour < 12 ? 'AM' : 'PM'}';
  }
  if (today.difference(d).inDays < 7) return const ['Mon', 'Tue', 'Wed', 'Thu', 'Fri', 'Sat', 'Sun'][t.weekday - 1];
  return '${t.month}/${t.day}';
}

/// One conversation (64 high): a status mark, the title and a line of
/// context, and when it last moved.
class SessionRow extends StatelessWidget {
  const SessionRow({super.key, required this.session, required this.onTap, this.needsApproval = false, this.running = false, this.approval});
  final SessionSummary session;
  final VoidCallback onTap;
  final bool needsApproval, running;
  final ApprovalView? approval;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final Widget mark;
    final String? sub;
    if (needsApproval) {
      mark = Icon(LucideIcons.shieldAlert, size: 20, color: g.warn);
      final a = approval;
      sub = a == null ? 'Waiting for your approval' : 'Needs approval: ${a.description.isEmpty ? a.tool : a.description.replaceAll('`', '')}';
    } else if (running) {
      mark = Center(child: PulseDot(color: g.brand));
      sub = 'Working…';
    } else {
      mark = Icon(LucideIcons.check, size: 20, color: g.muted);
      sub = null;
    }
    return InkWell(
      onTap: onTap,
      child: Container(
        constraints: const BoxConstraints(minHeight: 64),
        padding: const EdgeInsets.symmetric(vertical: 8),
        decoration: BoxDecoration(border: Border(bottom: BorderSide(color: g.border))),
        child: Row(
          children: [
            SizedBox(width: 20, height: 24, child: mark),
            const SizedBox(width: 12),
            Expanded(
              child: Column(
                mainAxisAlignment: MainAxisAlignment.center,
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(session.title.replaceAll('`', ''), maxLines: 1, overflow: TextOverflow.ellipsis, style: Type.bodyStrong.copyWith(color: g.text)),
                  if (sub != null) ...[
                    const SizedBox(height: 4),
                    Text(sub, maxLines: 1, overflow: TextOverflow.ellipsis, style: Type.callout.copyWith(color: g.muted)),
                  ],
                ],
              ),
            ),
            const SizedBox(width: 12),
            ConstrainedBox(
              constraints: const BoxConstraints(minWidth: 60),
              child: Column(
                mainAxisAlignment: MainAxisAlignment.center,
                crossAxisAlignment: CrossAxisAlignment.end,
                children: [
                  Text(_clock(session.updatedAt), maxLines: 1, softWrap: false, style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: g.muted)),
                  if (needsApproval) ...[
                    const SizedBox(height: 8),
                    Container(width: 6, height: 6, decoration: BoxDecoration(color: g.brand, shape: BoxShape.circle)),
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

/// What the New chat sheet hands back.
class NewChat {
  const NewChat({required this.text, required this.mode, this.workspace, this.network, this.check});
  final String text;
  final ChatMode mode;
  final String? workspace, network, check;
}

/// The New chat sheet: a task field, pickers (workspace, mode, model,
/// network, a check), suggestions, and send.
Future<NewChat?> showNewChatSheet(BuildContext context, AppScope scope) => showModalBottomSheet<NewChat>(
  context: context,
  isScrollControlled: true,
  showDragHandle: false,
  backgroundColor: Colors.transparent,
  barrierColor: Colors.black.withValues(alpha: .4),
  builder: (_) => _NewChatSheet(scope: scope),
);

class _NewChatSheet extends StatefulWidget {
  const _NewChatSheet({required this.scope});
  final AppScope scope;
  @override
  State<_NewChatSheet> createState() => _NewChatSheetState();
}

class _NewChatSheetState extends State<_NewChatSheet> {
  final _text = TextEditingController();
  final _check = TextEditingController();
  ChatMode _mode = ChatMode.agent;
  String _workspace = 'default';
  List<WorkspaceInfo> _workspaces = const [];
  SandboxInfo? _sandbox;
  String? _network;
  String _model = '';
  List<String> _routes = const [];

  @override
  void initState() {
    super.initState();
    final api = widget.scope.api;
    unawaited(api.workspaces().then((w) {
      if (mounted) setState(() => _workspaces = w.where((x) => x.exists).toList());
    }).catchError((_) {}));
    unawaited(api.sandbox().then((s) {
      if (mounted) setState(() => _sandbox = s);
    }).catchError((_) {}));
    unawaited(api.cost().then((c) {
      if (mounted) setState(() => _model = c.provider);
    }).catchError((_) {}));
    unawaited(api.status().then((s) {
      if (mounted) setState(() => _routes = s.routeNames);
    }).catchError((_) {}));
    _text.addListener(() => setState(() {}));
  }

  @override
  void dispose() {
    _text.dispose();
    _check.dispose();
    super.dispose();
  }

  String? get _netDefault => _sandbox != null && (_sandbox!.network == 'on' || _sandbox!.network == 'off') ? _sandbox!.network : null;
  String? get _net => _network ?? _netDefault;

  WorkspaceInfo? get _ws => _workspaces.where((w) => w.name == _workspace).firstOrNull;

  void _send([String? text]) {
    final t = (text ?? _text.text).trim();
    if (t.isEmpty) return;
    Navigator.pop(
      context,
      NewChat(text: t, mode: _mode, workspace: _workspace == 'default' ? null : _workspace, network: _network, check: _check.text.trim().isEmpty ? null : _check.text.trim()),
    );
  }

  Future<void> _pickWorkspace() async {
    final g = context.g;
    final v = await showModalBottomSheet<String>(
      context: context,
      builder: (c) => SafeArea(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            for (final w in [null, ..._workspaces])
              ListTile(
                leading: Icon(LucideIcons.folder, color: g.secondary, size: 20),
                title: Text(w == null ? 'Default workspace' : w.name, style: Type.body.copyWith(color: g.text)),
                subtitle: w == null ? null : Text(w.path, style: Type.codeSmall.copyWith(color: g.muted)),
                trailing: (w?.name ?? 'default') == _workspace ? Icon(LucideIcons.check, size: 20, color: g.brandText) : null,
                onTap: () => Navigator.pop(c, w?.name ?? 'default'),
              ),
            const SizedBox(height: 8),
          ],
        ),
      ),
    );
    if (v != null) setState(() => _workspace = v);
  }

  Future<void> _pickMode() async {
    final g = context.g;
    final v = await showModalBottomSheet<ChatMode>(
      context: context,
      builder: (c) => SafeArea(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            for (final m in ChatMode.values)
              ListTile(
                title: Text(m.label, style: Type.body.copyWith(color: g.text)),
                subtitle: Text(m.hint, style: Type.callout.copyWith(color: g.muted)),
                trailing: m == _mode ? Icon(LucideIcons.check, size: 20, color: g.brandText) : null,
                onTap: () => Navigator.pop(c, m),
              ),
            const SizedBox(height: 8),
          ],
        ),
      ),
    );
    if (v != null) setState(() => _mode = v);
  }

  Future<void> _addCheck() async {
    final g = context.g;
    await showDialog<void>(
      context: context,
      builder: (c) => AlertDialog(
        title: Text('Add a check', style: Type.headline.copyWith(color: g.text)),
        content: TextField(
          controller: _check,
          autofocus: true,
          style: Type.code.copyWith(color: g.text),
          decoration: const InputDecoration(hintText: 'make test'),
        ),
        actions: [TextButton(onPressed: () => Navigator.pop(c), child: const Text('Done'))],
      ),
    );
    setState(() {});
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final media = MediaQuery.of(context);
    final net = _net;
    final suggestions = [
      if (_routes.isNotEmpty) 'Why is the ${_routes.first} route slow?' else 'Why is a route slow?',
      'Set up nightly backups',
      'Check TLS certificates',
    ];
    Widget chip(IconData? icon, String label, {bool mono = false, VoidCallback? onTap, bool on = false}) => GestureDetector(
      onTap: onTap,
      child: Container(
        constraints: const BoxConstraints(minHeight: 28),
        padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 4),
        decoration: BoxDecoration(color: on ? g.selected : g.surfaceHigh, borderRadius: BorderRadius.circular(Radii.xs)),
        child: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            if (icon != null) ...[Icon(icon, size: 16, color: on ? g.brandText : g.secondary), const SizedBox(width: 6)],
            Text(label, style: (mono ? Type.codeSmall : Type.captionStrong).copyWith(color: on ? g.brandText : g.secondary)),
          ],
        ),
      ),
    );
    return Padding(
      padding: EdgeInsets.only(top: media.padding.top + 9),
      child: ClipRRect(
        borderRadius: const BorderRadius.vertical(top: Radius.circular(Radii.xxl)),
        child: BackdropFilter(
          filter: ImageFilter.blur(sigmaX: 18, sigmaY: 18),
          child: Container(
            decoration: BoxDecoration(
              color: g.ambient ? const Color(0xB812141A) : g.surface.withValues(alpha: .96),
              borderRadius: const BorderRadius.vertical(top: Radius.circular(Radii.xxl)),
              border: Border.all(color: g.glassStroke),
            ),
            padding: EdgeInsets.fromLTRB(16, 8, 16, 16 + media.viewInsets.bottom + media.padding.bottom),
            child: Stack(
              children: [
                Column(
                  crossAxisAlignment: CrossAxisAlignment.stretch,
                  children: [
                    Center(
                      child: Container(
                        width: 36,
                        height: 5,
                        decoration: BoxDecoration(color: g.ambient ? const Color(0x38FFFFFF) : const Color(0x38000000), borderRadius: BorderRadius.circular(Radii.pill)),
                      ),
                    ),
                    const SizedBox(height: 24),
                    Row(
                      children: [
                        Expanded(child: Text('New chat', style: Type.title2.copyWith(color: g.text))),
                        Container(
                          width: 32,
                          height: 32,
                          decoration: BoxDecoration(color: g.surfaceHigh, shape: BoxShape.circle),
                          child: IconButton(
                            tooltip: 'Close',
                            padding: EdgeInsets.zero,
                            onPressed: () => Navigator.pop(context),
                            icon: Icon(LucideIcons.x, size: 20, color: g.secondary),
                          ),
                        ),
                      ],
                    ),
                    const SizedBox(height: 24),
                    Container(
                      height: 180,
                      padding: const EdgeInsets.all(16),
                      decoration: BoxDecoration(color: g.surfaceHigh, borderRadius: BorderRadius.circular(Radii.tile)),
                      child: TextField(
                        controller: _text,
                        autofocus: true,
                        maxLines: null,
                        expands: true,
                        textCapitalization: TextCapitalization.sentences,
                        style: Type.body.copyWith(color: g.text),
                        decoration: InputDecoration(
                          hintText: 'Ask Gubern, or describe a task. Type / for commands',
                          hintStyle: Type.body.copyWith(color: g.muted),
                          hintMaxLines: 3,
                          filled: false,
                          isCollapsed: true,
                          contentPadding: EdgeInsets.zero,
                          border: InputBorder.none,
                          enabledBorder: InputBorder.none,
                          focusedBorder: InputBorder.none,
                        ),
                      ),
                    ),
                    const SizedBox(height: 24),
                    SingleChildScrollView(
                      scrollDirection: Axis.horizontal,
                      clipBehavior: Clip.none,
                      child: Row(
                        children: [
                          chip(LucideIcons.folder, _ws == null ? '~/default' : _ws!.path.replaceFirst(RegExp(r'^/home/[^/]+'), '~'), mono: true, onTap: _pickWorkspace),
                          const SizedBox(width: 8),
                          chip(LucideIcons.workflow, _mode.label, onTap: _pickMode),
                          if (_model.isNotEmpty) ...[const SizedBox(width: 8), chip(null, _model, mono: true)],
                          if (net != null) ...[
                            const SizedBox(width: 8),
                            chip(
                              LucideIcons.globe,
                              net == 'off' ? 'Network off' : 'Network on',
                              onTap: () => setState(() => _network = net == 'off' ? 'on' : 'off'),
                            ),
                          ],
                          const SizedBox(width: 8),
                          chip(LucideIcons.listChecks, _check.text.isEmpty ? 'Add check' : _check.text, mono: _check.text.isNotEmpty, on: _check.text.isNotEmpty, onTap: _addCheck),
                        ],
                      ),
                    ),
                    const SizedBox(height: 24),
                    for (final s in suggestions) ...[
                      GestureDetector(
                        onTap: () => _text.text = s,
                        child: Container(
                          constraints: const BoxConstraints(minHeight: 48),
                          padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 12),
                          decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.md), border: Border.all(color: g.border)),
                          child: Row(
                            children: [
                              Expanded(child: Text(s, style: Type.body.copyWith(color: g.text))),
                              const SizedBox(width: 12),
                              Icon(LucideIcons.arrowUpLeft, size: 16, color: g.muted),
                            ],
                          ),
                        ),
                      ),
                      const SizedBox(height: 12),
                    ],
                    const SizedBox(height: 56),
                  ],
                ),
                Positioned(
                  right: -1,
                  bottom: 0,
                  child: Semantics(
                    button: true,
                    label: 'Send',
                    excludeSemantics: true,
                    child: GestureDetector(
                      onTap: _send,
                      child: AnimatedContainer(
                        duration: Motion.fast,
                        width: 44,
                        height: 44,
                        decoration: BoxDecoration(color: _text.text.trim().isEmpty ? g.surface3 : g.brand, shape: BoxShape.circle),
                        child: Icon(LucideIcons.arrowUp, size: 24, color: _text.text.trim().isEmpty ? g.muted : Colors.white),
                      ),
                    ),
                  ),
                ),
              ],
            ),
          ),
        ),
      ),
    );
  }
}
