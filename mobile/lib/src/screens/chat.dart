import 'dart:async';
import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';

import '../api.dart';
import '../commands.dart';
import '../stepup.dart';
import 'package:lucide_icons_flutter/lucide_icons.dart';

import '../ui/brand.dart';
import '../ui/kit.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'approval.dart';
import 'files.dart';
import 'git.dart';

// ---------------------------------------------------------------------------
// Transcript model
// ---------------------------------------------------------------------------

sealed class Item {
  Item(this.key);
  final String key;
}

class UserItem extends Item {
  UserItem(super.key, this.text);
  final String text;
}

class AssistantItem extends Item {
  AssistantItem(super.key, this.text, {this.streaming = false});
  String text;
  bool streaming;
}

class ToolStep {
  ToolStep(this.id, this.tool, this.label);
  final String id, tool, label;
  String status = 'running'; // running | ok | failed
  int durationMs = 0;
  String output = '';

  /// What a running command has printed so far (tool_output), the last
  /// 8 KB of it; the live terminal under the step.
  String live = '';
}

class ToolsItem extends Item {
  ToolsItem(super.key);
  final List<ToolStep> steps = [];
}

class ApprovalItem extends Item {
  ApprovalItem(super.key, this.approval);
  ApprovalView approval;
  String state = 'pending'; // pending | approved | rejected | expired
  String decidedBy = '';
  String decidedVia = '';
}

class SkillItem extends Item {
  SkillItem(super.key, this.name, this.hash);
  final String name, hash;
}

/// A page the agent opened in its browser (Phase 5).
class BrowserItem extends Item {
  BrowserItem(super.key, this.url, this.title, this.image, this.ok);
  final String url, title;
  final Uint8List? image;
  final bool ok;
}

class ChangesItem extends Item {
  ChangesItem(super.key, this.runId);
  final String runId;
}

/// The server's statement after a read-only run asked for (or claimed) a
/// change: nothing was changed, whatever the reply says.
class ReadOnlyItem extends Item {
  ReadOnlyItem(super.key, this.text);
  final String text;
}

class StatusItem extends Item {
  StatusItem(super.key, this.text, this.tone);
  final String text;
  final String tone; // warn | danger | info
}

/// One conversation: history, the live run, and actions on it.
class ChatController extends ChangeNotifier {
  ChatController(this.api, this.sessionId, {required this.onRevoked});
  final GubernApi api;
  final VoidCallback onRevoked;
  String? sessionId;

  final List<Item> items = [];
  bool loading = false;
  bool running = false;
  String? runId;
  /// The session's latest run, when the server stopped while it ran.
  String? interruptedRunId;
  int _lastSeq = 0;
  int _n = 0;
  bool _disposed = false;

  String _k(String p) => '$p-${++_n}';

  void _changed() {
    if (!_disposed) notifyListeners();
  }

  Future<void> load() async {
    final sid = sessionId;
    if (sid == null) return;
    loading = true;
    _changed();
    try {
      final hist = await api.history(sid);
      items.insertAll(0, [for (final m in hist) m.role == 'user' ? UserItem(_k('h'), m.content) : AssistantItem(_k('h'), m.content)]);
    } on RevokedException {
      onRevoked();
      return;
    } catch (_) {
      // a new session, or no access: nothing to show
    }
    try {
      for (final a in await api.pendingApprovals(sessionId: sid)) {
        items.add(ApprovalItem(_k('ap'), a));
      }
    } catch (_) {}
    loading = false;
    _changed();
    // Reattach to a run that is still going.
    try {
      final rs = await api.runs(sessionId: sid, limit: 1);
      if (rs.isNotEmpty && rs.first.live) {
        runId = rs.first.id;
        running = true;
        _changed();
        unawaited(_follow(rs.first.id));
      } else if (rs.isNotEmpty && rs.first.status == 'interrupted') {
        interruptedRunId = rs.first.id;
        _changed();
      }
    } catch (_) {}
  }

  /// The chat's mode as the server last reported it (R3): ask, assist or
  /// operate; "" until the first reply.
  String access = '';

  Future<void> send(String text, ChatMode mode, {String? check, String? workspace, String? network, String? accessChoice}) async {
    final sid = sessionId ??= newSessionId();
    items.add(UserItem(_k('u'), text));
    running = true;
    _changed();
    try {
      final rs = await api.submit(sid, text, mode, check: check, workspace: workspace, network: network, access: accessChoice);
      runId = rs.runId;
      if (rs.access.isNotEmpty) access = rs.access;
      _lastSeq = 0;
      await _consume(rs);
      if (!rs.done && running && rs.runId.isNotEmpty) await _follow(rs.runId);
    } on RevokedException {
      onRevoked();
    } on ApiException catch (e) {
      running = false;
      items.add(StatusItem(_k('s'), e.status == 403 ? 'This phone isn\'t allowed to run agents here.' : e.message, 'danger'));
      _changed();
    } catch (_) {
      if (runId != null && running) {
        await _follow(runId!);
      } else {
        running = false;
        items.add(StatusItem(_k('s'), 'The server could not be reached.', 'danger'));
        _changed();
      }
    }
  }

  /// Continues the interrupted run from its last checkpoint.
  Future<void> resume() async {
    final from = interruptedRunId;
    if (from == null || running) return;
    interruptedRunId = null;
    running = true;
    _changed();
    try {
      final rs = await api.resumeRun(from);
      runId = rs.runId;
      _lastSeq = 0;
      await _consume(rs);
      if (!rs.done && running && rs.runId.isNotEmpty) await _follow(rs.runId);
    } on RevokedException {
      onRevoked();
    } on ApiException catch (e) {
      running = false;
      items.add(StatusItem(_k('s'), e.status == 409 ? 'That run can no longer be resumed (${e.message}).' : e.message, 'danger'));
      _changed();
    } catch (_) {
      running = false;
      items.add(StatusItem(_k('s'), 'The server could not be reached.', 'danger'));
      _changed();
    }
  }

  Future<void> _consume(RunStream rs) async {
    await for (final ev in rs.events) {
      if (ev.type == 'done') {
        _finish(ev.status);
        return;
      }
      _apply(ev);
    }
  }

  Future<void> _follow(String id) async {
    var delay = const Duration(seconds: 1);
    while (running && runId == id && !_disposed) {
      try {
        final rs = await api.follow(id, _lastSeq);
        await _consume(rs);
        if (rs.done) return;
        delay = const Duration(seconds: 1);
      } on RevokedException {
        onRevoked();
        return;
      } on ApiException catch (e) {
        if (e.status == 403 || e.status == 404) break;
      } catch (_) {
        // network drop: retry
      }
      await Future<void>.delayed(delay);
      delay = Duration(milliseconds: (delay.inMilliseconds * 2).clamp(1000, 10000));
    }
    _finish(null);
  }

  void _finish(String? status) {
    if (!running) return;
    running = false;
    for (final i in items) {
      if (i is AssistantItem) i.streaming = false;
    }
    if (status == 'cancelled') items.add(StatusItem(_k('s'), 'Stopped.', 'warn'));
    if (status == 'failed') items.add(StatusItem(_k('s'), 'The run failed.', 'danger'));
    if (status == 'completed') items.add(StatusItem(_k('s'), 'Completed and verified.', 'ok'));
    if (status == 'partial') items.add(StatusItem(_k('s'), 'Finished, but not verified.', 'warn'));
    _changed();
  }

  void _apply(RunEvent ev) {
    if (ev.seq > 0) {
      if (ev.seq <= _lastSeq) return; // duplicate after a resume
      _lastSeq = ev.seq;
    }
    final last = items.isEmpty ? null : items.last;
    switch (ev.type) {
      case 'text':
        if (last is AssistantItem && last.streaming) {
          last.text += ev.text;
        } else {
          items.add(AssistantItem(_k('a'), ev.text, streaming: true));
        }
      case 'tool_start':
        final step = ToolStep(ev.stepId.isEmpty ? _k('st') : ev.stepId, ev.tool, ev.label.isEmpty ? ev.tool : ev.label);
        if (last is ToolsItem) {
          last.steps.add(step);
        } else {
          items.add(ToolsItem(_k('t'))..steps.add(step));
        }
      case 'tool_output':
        for (final it in items.reversed.whereType<ToolsItem>()) {
          final s = it.steps.where((s) => s.id == ev.stepId).firstOrNull;
          if (s == null) continue;
          s.live += ev.text;
          if (s.live.length > 8192) s.live = s.live.substring(s.live.length - 8192);
          break;
        }
      case 'tool_end':
        for (final it in items.reversed.whereType<ToolsItem>()) {
          final s = it.steps.where((s) => s.id == ev.stepId).firstOrNull;
          if (s == null) continue;
          s.status = ev.status == 'failed' ? 'failed' : (ev.status == 'waiting' ? 'running' : 'ok');
          s.durationMs = ev.durationMs;
          if (ev.output.isNotEmpty) s.output = ev.output;
          break;
        }
      case 'approval_required':
        final a = ev.approvalView;
        if (a != null && !items.any((i) => i is ApprovalItem && i.approval.id == a.id)) {
          items.add(ApprovalItem(_k('ap'), a));
        }
      case 'approval_decided':
        for (final it in items.whereType<ApprovalItem>()) {
          if (it.approval.id != ev.approvalId) continue;
          it.state = ev.status == 'approved' ? 'approved' : (ev.status == 'rejected' ? 'rejected' : 'expired');
          it.decidedBy = ev.decidedBy;
          it.decidedVia = ev.decidedVia;
        }
      case 'check_result':
        final passed = ev.status == 'passed';
        items.add(StatusItem(_k('s'), passed ? 'Check passed: ${ev.label}' : 'Check failed (${ev.text}): ${ev.label}', passed ? 'ok' : 'warn'));
      case 'checkpoint_created':
        if (ev.runId.isNotEmpty && ev.status != '0' && !items.any((i) => i is ChangesItem && i.runId == ev.runId)) {
          items.add(ChangesItem(_k('chg'), ev.runId));
        }
      case 'read_only_notice':
        // 'info' is a plain question: said quietly. Otherwise a change was
        // asked for or claimed: the card offering to allow changes (FG-4).
        if (ev.status == 'info') {
          items.add(StatusItem(_k('s'), 'Read only · nothing changed', 'info'));
        } else {
          items.add(ReadOnlyItem(_k('ro'), ev.text.isEmpty ? 'This chat is read only: nothing on this computer was changed.' : ev.text));
        }
      case 'skill_activated':
        if (ev.label.isNotEmpty) items.add(SkillItem(_k('sk'), ev.label, ev.skillHash));
      case 'browser_step':
        Uint8List? img;
        const prefix = 'data:image/jpeg;base64,';
        if (ev.image.startsWith(prefix)) {
          try {
            img = base64Decode(ev.image.substring(prefix.length));
          } catch (_) {}
        }
        items.add(BrowserItem(_k('br'), ev.label, ev.text, img, ev.status == 'ok'));
      case 'run_finished':
        _finish(ev.status);
        return;
      default:
        return;
    }
    _changed();
  }

  /// After the approval screen closes, refresh the card from the server.
  Future<void> refreshApproval(ApprovalItem it) async {
    try {
      final a = await api.approval(it.approval.id);
      it.approval = a;
      if (a.status != 'pending') {
        it.state = a.status == 'cancelled' ? 'expired' : a.status;
        it.decidedBy = a.decidedBy ?? '';
        it.decidedVia = a.decidedVia ?? '';
      }
      _changed();
    } catch (_) {}
  }

  Future<void> stop() async {
    final id = runId;
    if (id == null) return;
    try {
      await api.cancelRun(id);
    } catch (_) {}
  }

  @override
  void dispose() {
    _disposed = true;
    running = false;
    super.dispose();
  }
}

// ---------------------------------------------------------------------------
// Screen
// ---------------------------------------------------------------------------

class ChatScreen extends StatefulWidget {
  const ChatScreen({
    super.key,
    required this.api,
    required this.deviceKey,
    required this.onRevoked,
    this.sessionId,
    this.title,
    this.initialMode = ChatMode.chat,
    this.initialText,
    this.initialWorkspace,
    this.initialNetwork,
    this.initialCheck,
  });
  final GubernApi api;
  final DeviceKey deviceKey;
  final VoidCallback onRevoked;
  final String? sessionId;
  final String? title;
  final ChatMode initialMode;

  /// A first message to send as soon as the chat opens (from the New chat
  /// sheet), with its workspace, network choice and check.
  final String? initialText;
  final String? initialWorkspace, initialNetwork, initialCheck;

  @override
  State<ChatScreen> createState() => _ChatScreenState();
}

class _ChatScreenState extends State<ChatScreen> {
  late final ChatController _c = ChatController(widget.api, widget.sessionId, onRevoked: widget.onRevoked);
  final _scroll = ScrollController();
  final _input = TextEditingController();

  /// PC files attached with "@" to the next message.
  final List<AttachedFile> _attached = [];

  /// The chat's mode the person picked (R3), sent with the next message;
  /// null keeps what the server has for the chat.
  String? _accessPick;
  String _lastText = '';
  final _focus = FocusNode();
  late ChatMode _mode = widget.initialMode;
  final _check = TextEditingController();
  bool _showCheck = false;
  List<WorkspaceInfo> _workspaces = const [];
  String _workspace = 'default';
  SandboxInfo? _sandbox;
  String _model = '';
  /// The run's network when the person changed it from the server's default.
  String? _netChoice;

  /// The server's default network, or null where it can't be enforced.
  String? get _netDefault => _sandbox != null && (_sandbox!.network == 'on' || _sandbox!.network == 'off') ? _sandbox!.network : null;

  @override
  void initState() {
    super.initState();
    _c.addListener(_onChange);
    unawaited(_c.load());
    unawaited(
      widget.api.workspaces().then((w) {
        if (mounted) setState(() => _workspaces = w.where((x) => x.exists).toList());
      }).catchError((_) {}),
    );
    unawaited(
      widget.api.cost().then((c) {
        if (mounted) setState(() => _model = c.provider);
      }).catchError((_) {}),
    );
    unawaited(
      widget.api.sandbox().then((s) {
        if (mounted) setState(() => _sandbox = s);
      }).catchError((_) {}),
    );
    _input.addListener(() {
      final t = _input.text;
      // Typing "@" at the end attaches a PC file.
      if (t.endsWith('@') && t.length == _lastText.length + 1) {
        _input.text = t.substring(0, t.length - 1);
        _input.selection = TextSelection.collapsed(offset: _input.text.length);
        unawaited(_attach());
      }
      _lastText = _input.text;
      setState(() {});
    });
    if (widget.initialWorkspace != null) _workspace = widget.initialWorkspace!;
    if (widget.initialText != null && widget.initialText!.trim().isNotEmpty) {
      unawaited(
        _c.send(widget.initialText!.trim(), _mode, check: widget.initialCheck, workspace: _workspace, network: widget.initialNetwork),
      );
    }
  }

  int _pendingSeen = 0;

  void _onChange() {
    if (!mounted) return;
    final pending = _c.items.whereType<ApprovalItem>().where((a) => a.state == 'pending').length;
    if (pending > _pendingSeen) HapticFeedback.mediumImpact();
    _pendingSeen = pending;
    setState(() {});
    WidgetsBinding.instance.addPostFrameCallback((_) {
      if (_scroll.hasClients) {
        _scroll.animateTo(_scroll.position.maxScrollExtent, duration: Motion.base, curve: Motion.curve);
      }
    });
  }

  @override
  void dispose() {
    _c.removeListener(_onChange);
    _c.dispose();
    _scroll.dispose();
    _input.dispose();
    _check.dispose();
    _focus.dispose();
    super.dispose();
  }

  Future<void> _pickWorkspace() async {
    final picked = await showModalBottomSheet<String>(
      context: context,
      builder: (c) {
        final g = c.g;
        return SafeArea(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Padding(
                padding: const EdgeInsets.fromLTRB(20, 0, 20, 4),
                child: Text('Work in', style: Theme.of(c).textTheme.titleMedium),
              ),
              Padding(
                padding: const EdgeInsets.fromLTRB(20, 0, 20, 8),
                child: Text('Relative paths, skills and checks use this folder. Folders are added in the dashboard.',
                    style: TextStyle(color: g.muted, fontSize: 13)),
              ),
              for (final w in _workspaces)
                ListTile(
                  leading: Icon(w.name == _workspace ? Icons.radio_button_checked : Icons.radio_button_off, color: w.name == _workspace ? g.brand : g.muted),
                  title: Text(w.name, style: const TextStyle(fontWeight: FontWeight.w500)),
                  subtitle: Text(w.path, maxLines: 1, overflow: TextOverflow.ellipsis, style: mono(c, size: 11.5, color: g.muted)),
                  onTap: () => Navigator.pop(c, w.name),
                ),
              const SizedBox(height: 8),
            ],
          ),
        );
      },
    );
    if (picked != null && mounted) setState(() => _workspace = picked);
  }

  void _send() {
    var t = _input.text.trim();
    if (t.isEmpty || _c.running) return;
    HapticFeedback.selectionClick();
    // "/fix …", "/test" and the rest become Agent-mode tasks.
    var mode = _mode;
    final cmd = expandCommand(t);
    if (cmd != null) {
      mode = cmd.mode;
      t = cmd.text;
      if (_mode != mode) setState(() => _mode = mode);
    }
    t = withAttachments(t, _attached);
    _input.clear();
    setState(_attached.clear);
    final check = (mode == ChatMode.agent || mode == ChatMode.team) && _showCheck ? _check.text.trim() : '';
    final net = _netChoice ?? _netDefault;
    final pick = _accessPick;
    _accessPick = null;
    unawaited(_c.send(t, mode, check: check.isEmpty ? null : check, workspace: _workspace, network: net != _netDefault ? net : null, accessChoice: pick));
  }

  /// Ask → Assist → Operate → Ask: what this chat may do (R3, enforced by
  /// the server).
  void _cycleAccess() {
    HapticFeedback.selectionClick();
    // Until the server reports this chat's mode, show its default: Assist
    // (decision D17, autonomy level L1).
    final cur = _accessPick ?? (_c.access.isEmpty ? 'assist' : _c.access);
    setState(() => _accessPick = switch (cur) { 'ask' => 'assist', 'assist' => 'operate', _ => 'ask' });
  }

  Future<void> _openGit() async {
    final name = _workspace.isEmpty ? (_workspaces.where((w) => w.isDefault).firstOrNull?.name ?? '') : _workspace;
    if (name.isEmpty) return;
    await Navigator.push(
      context,
      MaterialPageRoute(
        builder: (_) => GitScreen(
          api: widget.api,
          workspace: name,
          onApproval: (id) async {
            final a = await widget.api.approval(id);
            if (!mounted) return;
            await Navigator.push(context, MaterialPageRoute(builder: (_) => ApprovalDetailScreen(api: widget.api, deviceKey: widget.deviceKey, approval: a, back: 'Git')));
          },
        ),
      ),
    );
  }

  Future<void> _attach() async {
    if (_attached.length >= 3) {
      ScaffoldMessenger.of(context).showSnackBar(const SnackBar(content: Text('Up to 3 files per message.')));
      return;
    }
    final f = await pickPcFile(context, widget.api);
    if (f != null && mounted) {
      HapticFeedback.lightImpact();
      setState(() => _attached.add(f));
      _focus.requestFocus();
    }
  }

  void _useCommand(SlashCommand c) {
    HapticFeedback.selectionClick();
    _input.text = '/${c.name} ';
    _input.selection = TextSelection.collapsed(offset: _input.text.length);
    _focus.requestFocus();
  }

  Future<void> _review(ApprovalItem it) async {
    await Navigator.push(context, MaterialPageRoute(builder: (_) => ApprovalDetailScreen(api: widget.api, deviceKey: widget.deviceKey, approval: it.approval)));
    await _c.refreshApproval(it);
  }

  String get _title {
    if (widget.title != null && cleanTitle(widget.title!).isNotEmpty) return cleanTitle(widget.title!);
    final first = _c.items.whereType<UserItem>().firstOrNull;
    final t = first == null ? '' : cleanTitle(first.text);
    return t.isEmpty ? 'New chat' : t;
  }

  String get _status {
    if (_c.items.whereType<ApprovalItem>().any((a) => a.state == 'pending')) return 'waiting';
    if (_c.running) return 'working';
    if (_c.interruptedRunId != null) return 'paused';
    return 'idle';
  }

  void _more() {
    final g = context.g;
    showModalBottomSheet<void>(
      context: context,
      builder: (c) => SafeArea(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Padding(padding: const EdgeInsets.fromLTRB(20, 0, 20, 8), child: Text('Mode', style: Type.overline.copyWith(color: g.muted))),
            for (final m in ChatMode.values)
              ListTile(
                leading: Icon(_modeIcon(m), size: 20, color: m == _mode ? g.brandText : g.secondary),
                title: Text(m.label, style: Type.body.copyWith(color: g.text)),
                subtitle: Text(m.hint, style: Type.callout.copyWith(color: g.muted)),
                trailing: m == _mode ? Icon(LucideIcons.check, size: 20, color: g.brandText) : null,
                onTap: () {
                  setState(() => _mode = m);
                  Navigator.pop(c);
                },
              ),
            if (_workspaces.length > 1)
              ListTile(
                leading: Icon(LucideIcons.folder, size: 20, color: g.secondary),
                title: Text('Workspace', style: Type.body.copyWith(color: g.text)),
                subtitle: Text(_workspace, style: Type.codeSmall.copyWith(color: g.muted)),
                onTap: () {
                  Navigator.pop(c);
                  unawaited(_pickWorkspace());
                },
              ),
            if (_c.sessionId != null)
              ListTile(
                leading: Icon(LucideIcons.copy, size: 20, color: g.secondary),
                title: Text('Copy chat id', style: Type.body.copyWith(color: g.text)),
                subtitle: Text(_c.sessionId!, style: Type.codeSmall.copyWith(color: g.muted)),
                onTap: () {
                  Clipboard.setData(ClipboardData(text: _c.sessionId!));
                  Navigator.pop(c);
                },
              ),
            const SizedBox(height: 8),
          ],
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final items = _c.items;
    final last = items.isEmpty ? null : items.last;
    final thinking = _c.running && !(last is AssistantItem && last.streaming);
    final status = _status;
    final bottom = MediaQuery.paddingOf(context).bottom;
    final ws = _workspaces.where((w) => w.name == _workspace).firstOrNull;
    return Scaffold(
      resizeToAvoidBottomInset: true,
      body: Ambient(
        child: Stack(
          children: [
            SafeArea(
              bottom: false,
              child: Column(
                children: [
                  SizedBox(
                    height: 60,
                    child: Padding(
                      padding: const EdgeInsets.symmetric(horizontal: 16),
                      child: Row(
                        children: [
                          Semantics(
                            button: true,
                            label: 'Back',
                            excludeSemantics: true,
                            child: GestureDetector(
                              behavior: HitTestBehavior.opaque,
                              onTap: () => Navigator.maybePop(context),
                              child: SizedBox(
                                width: 76,
                                height: 44,
                                child: Row(
                                  children: [
                                    Icon(LucideIcons.chevronLeft, size: 24, color: g.brandText),
                                    Text('Chats', style: Type.body.copyWith(color: g.brandText)),
                                  ],
                                ),
                              ),
                            ),
                          ),
                          const SizedBox(width: 12),
                          Expanded(
                            child: Column(
                              mainAxisAlignment: MainAxisAlignment.center,
                              crossAxisAlignment: CrossAxisAlignment.start,
                              children: [
                                Text(_title, maxLines: 1, overflow: TextOverflow.ellipsis, style: Type.bodyStrong.copyWith(color: g.text)),
                                const SizedBox(height: 2),
                                AnimatedSwitcher(
                                  duration: Motion.base,
                                  child: Row(
                                    key: ValueKey(status),
                                    children: [
                                      if (status != 'idle') ...[
                                        PulseDot(color: status == 'working' ? g.brand : g.warn, size: 6, live: status == 'working'),
                                        const SizedBox(width: 6),
                                      ],
                                      Text(
                                        switch (status) {
                                          'waiting' => 'Waiting for approval',
                                          'working' => 'Working',
                                          'paused' => 'Paused',
                                          _ => items.isEmpty ? mode(context) : 'Ready',
                                        },
                                        style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted),
                                      ),
                                    ],
                                  ),
                                ),
                              ],
                            ),
                          ),
                          SizedBox.square(
                            dimension: 44,
                            child: IconButton(tooltip: 'More actions', onPressed: _more, icon: Icon(LucideIcons.ellipsis, size: 24, color: g.secondary)),
                          ),
                        ],
                      ),
                    ),
                  ),
                  SizedBox(
                    height: 44,
                    child: ListView(
                      scrollDirection: Axis.horizontal,
                      padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 8),
                      children: [
                        if (_sandbox != null) ...[
                          Tooltip(
                            message: 'Commands run ${_sandbox!.label}',
                            child: Tag(_sandbox!.short, icon: _sandbox!.level == 'none' ? LucideIcons.shieldOff : LucideIcons.lockKeyhole, mono: false),
                          ),
                          const SizedBox(width: 6),
                        ],
                        GestureDetector(onTap: _workspaces.length > 1 ? _pickWorkspace : null, child: Tag(ws == null ? _workspace : _shortPath(ws.path))),
                        const SizedBox(width: 6),
                        Semantics(
                          button: true,
                          label: 'Git for this workspace',
                          child: GestureDetector(
                            onTap: () => unawaited(_openGit()),
                            child: Tag('git', icon: LucideIcons.gitBranch, mono: false),
                          ),
                        ),
                        if (_model.isNotEmpty) ...[const SizedBox(width: 6), Tag(_model)],
                        if (_mode != ChatMode.chat) ...[const SizedBox(width: 6), Tag(_mode.label, icon: _modeIcon(_mode), mono: false)],
                      ],
                    ),
                  ),
                  Expanded(
                    child: _c.loading
                        ? const Padding(padding: EdgeInsets.all(16), child: SkeletonList(count: 3))
                        : items.isEmpty
                        ? _ChatEmpty(
                            mode: _mode,
                            bottom: 150 + bottom,
                            onPick: (s) {
                              _input.text = s;
                              _focus.requestFocus();
                            },
                          )
                        : ListView.builder(
                            controller: _scroll,
                            padding: EdgeInsets.fromLTRB(16, 12, 16, 156 + bottom + (_showCheck ? 52 : 0)),
                            itemCount: items.length + (thinking ? 1 : 0) + (_c.interruptedRunId != null ? 1 : 0),
                            itemBuilder: (context, i) {
                              if (i >= items.length) {
                                if (thinking && i == items.length) {
                                  return const Padding(padding: EdgeInsets.only(top: 4, bottom: 8), child: Align(alignment: Alignment.centerLeft, child: TypingDots()));
                                }
                                return _ResumeBanner(onResume: () => unawaited(_c.resume()));
                              }
                              final it = items[i];
                              return FadeSlideIn(
                                key: ValueKey(it.key),
                                offset: 10,
                                child: Padding(
                                  padding: const EdgeInsets.only(bottom: 16),
                                  child: switch (it) {
                                    UserItem() => _UserBubble(it.text),
                                    AssistantItem() => _AssistantMessage(it),
                                    ToolsItem() => _ToolsGroup(it, live: _c.running),
                                    ApprovalItem() => _InlineApproval(it, onReview: () => _review(it), onReject: () => _reject(it)),
                                    SkillItem() => _SkillChip(it),
                                    BrowserItem() => _BrowserCard(it),
                                    ChangesItem() => _ChangesCard(api: widget.api, runId: it.runId),
                                    StatusItem() => _StatusLine(it),
                                    ReadOnlyItem() => _ReadOnlyCard(
                                        it,
                                        allowed: (_accessPick ?? _c.access) == 'operate',
                                        onAllow: () => setState(() => _accessPick = 'operate'),
                                      ),
                                  },
                                ),
                              );
                            },
                          ),
                  ),
                ],
              ),
            ),
            Positioned(
              left: 12,
              right: 12,
              bottom: (MediaQuery.viewInsetsOf(context).bottom > 0 ? 8 : (bottom > 0 ? bottom + 8 : 12)),
              child: _Composer(
                controller: _input,
                focus: _focus,
                mode: _mode,
                attachments: _attached,
                onAttach: () => unawaited(_attach()),
                onRemoveAttachment: (f) => setState(() => _attached.remove(f)),
                commands: commandSuggestions(_input.text),
                onCommand: _useCommand,
                access: _accessPick ?? (_c.access.isEmpty ? 'assist' : _c.access),
                onAccess: _cycleAccess,
                running: _c.running,
                hasHistory: items.isNotEmpty,
                onMode: _more,
                check: _check,
                showCheck: _showCheck,
                network: _netChoice ?? _netDefault,
                networkNeedsApproval: _netDefault == 'off' && _netChoice == 'on',
                onToggleNetwork: _netDefault == null ? null : () => setState(() => _netChoice = (_netChoice ?? _netDefault) == 'on' ? 'off' : 'on'),
                onToggleCheck: () => setState(() {
                  _showCheck = !_showCheck;
                  if (!_showCheck) _check.clear();
                }),
                onSend: _send,
                onStop: () {
                  HapticFeedback.lightImpact();
                  unawaited(_c.stop());
                },
              ),
            ),
          ],
        ),
      ),
    );
  }

  String mode(BuildContext context) => _mode.hint;

  Future<void> _reject(ApprovalItem it) async {
    try {
      await widget.api.reject(it.approval);
      HapticFeedback.mediumImpact();
    } catch (_) {
      if (mounted) ScaffoldMessenger.of(context).showSnackBar(const SnackBar(content: Text("Couldn't reject. Open it to try again.")));
    }
    await _c.refreshApproval(it);
  }
}

String _shortPath(String p) => p.replaceFirst(RegExp(r'^/home/[^/]+'), '~').replaceFirst(RegExp(r'^/Users/[^/]+'), '~');

IconData _modeIcon(ChatMode m) => switch (m) {
  ChatMode.chat => LucideIcons.messageSquare,
  ChatMode.agent => LucideIcons.workflow,
  ChatMode.team => LucideIcons.users,
  ChatMode.research => LucideIcons.globe,
};

/// Offers to continue a run the server stopped in the middle of.
/// After a read-only run that asked for a change. Allowing changes applies to
/// the next message only through the person's own tap; the run can't.
class _ReadOnlyCard extends StatelessWidget {
  const _ReadOnlyCard(this.it, {required this.allowed, required this.onAllow});
  final ReadOnlyItem it;
  final bool allowed;
  final VoidCallback onAllow;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Container(
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(
        color: g.warn.withValues(alpha: .10),
        borderRadius: BorderRadius.circular(Radii.md),
        border: Border.all(color: g.warn.withValues(alpha: .35)),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Icon(LucideIcons.eye, color: g.warnText, size: 20),
              const SizedBox(width: 10),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(it.text, style: Type.callout.copyWith(color: g.text, fontWeight: FontWeight.w600)),
                    const SizedBox(height: 4),
                    Text(
                      allowed
                          ? 'Changes are allowed for your next message. Gubern still asks before each change. Send the request again.'
                          : 'Whatever the reply says, no file was created, edited or deleted and no command ran.',
                      style: Type.callout.copyWith(color: g.muted),
                    ),
                  ],
                ),
              ),
            ],
          ),
          if (!allowed) ...[
            const SizedBox(height: 12),
            _SmallButton('Allow changes', filled: true, onTap: onAllow),
          ],
        ],
      ),
    );
  }
}

class _ResumeBanner extends StatelessWidget {
  const _ResumeBanner({required this.onResume});
  final VoidCallback onResume;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Container(
      margin: const EdgeInsets.only(bottom: 16),
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(
        color: g.warn.withValues(alpha: .10),
        borderRadius: BorderRadius.circular(Radii.md),
        border: Border.all(color: g.warn.withValues(alpha: .35)),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Icon(LucideIcons.circlePause, color: g.warnText, size: 20),
              const SizedBox(width: 10),
              Expanded(
                child: Text(
                  'The server stopped during this run. Resuming picks up from its last step; nothing that may already have run is repeated.',
                  style: Type.callout.copyWith(color: g.text),
                ),
              ),
            ],
          ),
          const SizedBox(height: 12),
          _SmallButton('Resume', filled: true, onTap: onResume),
        ],
      ),
    );
  }
}

/// A compact 34-high button (inline cards): filled brand, or text only.
class _SmallButton extends StatelessWidget {
  const _SmallButton(this.label, {required this.onTap, this.filled = false, this.color});
  final String label;
  final VoidCallback? onTap;
  final bool filled;
  final Color? color;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Semantics(
      button: true,
      child: GestureDetector(
        onTap: onTap,
        child: Container(
          constraints: const BoxConstraints(minHeight: 34, minWidth: 44),
          padding: const EdgeInsets.symmetric(horizontal: 12),
          alignment: Alignment.center,
          decoration: BoxDecoration(color: filled ? g.brand : Colors.transparent, borderRadius: BorderRadius.circular(Radii.md)),
          child: Text(label, style: Type.calloutStrong.copyWith(color: filled ? Colors.white : (color ?? g.secondary))),
        ),
      ),
    );
  }
}

class _UserBubble extends StatelessWidget {
  const _UserBubble(this.text);
  final String text;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Align(
      alignment: Alignment.centerRight,
      child: ConstrainedBox(
        constraints: BoxConstraints(maxWidth: MediaQuery.of(context).size.width * .75),
        child: Container(
          padding: const EdgeInsets.symmetric(horizontal: 16, vertical: 12),
          decoration: BoxDecoration(
            color: g.surface3,
            borderRadius: const BorderRadius.only(
              topLeft: Radius.circular(Radii.lg),
              topRight: Radius.circular(Radii.lg),
              bottomLeft: Radius.circular(Radii.lg),
              bottomRight: Radius.circular(Radii.xs),
            ),
          ),
          child: Builder(
            builder: (context) {
              final (body, files) = splitAttachments(text);
              return Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                mainAxisSize: MainAxisSize.min,
                children: [
                  SelectableText(body, style: Type.body.copyWith(color: g.text)),
                  if (files.isNotEmpty) ...[
                    const SizedBox(height: 8),
                    Wrap(
                      spacing: 6,
                      runSpacing: 6,
                      children: [for (final f in files) Tag(f, icon: LucideIcons.paperclip, mono: false)],
                    ),
                  ],
                ],
              );
            },
          ),
        ),
      ),
    );
  }
}

class _AssistantMessage extends StatelessWidget {
  const _AssistantMessage(this.it);
  final AssistantItem it;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    // Fenced code blocks become code panels; the rest is plain text.
    final parts = it.text.split('```');
    return Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        for (var i = 0; i < parts.length; i++)
          if (i.isOdd)
            Padding(padding: const EdgeInsets.symmetric(vertical: 6), child: CodeBlock(_stripLang(parts[i])))
          else if (parts[i].trim().isNotEmpty)
            _AgentText(parts[i].trim(), caret: it.streaming && i == parts.length - 1),
        if (it.streaming && it.text.trim().isEmpty) _Caret(color: g.brandText),
      ],
    );
  }

  static String _stripLang(String s) {
    final nl = s.indexOf('\n');
    if (nl > 0 && nl < 20 && !s.substring(0, nl).contains(' ')) return s.substring(nl + 1).trimRight();
    return s.trim();
  }
}

/// The agent's plain-text transcript, line by line: shell commands in mono,
/// approval markers and results as status chips, prose as text.
class _AgentText extends StatelessWidget {
  const _AgentText(this.text, {this.caret = false});
  final String text;
  final bool caret;

  static final _approval = RegExp(r'^\[APPROVAL_REQUIRED\|([^|\]]*)\|([^\]]*)\]\s*(.*)$');
  static final _actionRef = RegExp(r'\s*\(action [0-9a-f]+\)');

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final out = <Widget>[];
    final prose = <String>[];
    void flush() {
      final p = prose.join('\n').trim();
      prose.clear();
      if (p.isNotEmpty) out.add(SelectableText(p, style: Type.body.copyWith(color: g.text)));
    }

    for (final raw in text.split('\n')) {
      final l = raw.trim();
      final m = _approval.firstMatch(l);
      if (l.startsWith(r'$ ')) {
        flush();
        out.add(Padding(padding: const EdgeInsets.symmetric(vertical: 3), child: Text(l, style: Type.codeSmall.copyWith(color: g.secondary))));
      } else if (m != null) {
        flush();
        final desc = m.group(3)!.replaceAll(_actionRef, '');
        out.add(
          Padding(
            padding: const EdgeInsets.symmetric(vertical: 4),
            child: Wrap(
              spacing: 6,
              runSpacing: 4,
              crossAxisAlignment: WrapCrossAlignment.center,
              children: [
                RiskBadge(m.group(1)!),
                if (desc.isNotEmpty) Text(desc, style: Type.callout.copyWith(color: g.muted)),
              ],
            ),
          ),
        );
      } else if (l.startsWith('📂')) {
        flush();
        out.add(
          Padding(
            padding: const EdgeInsets.symmetric(vertical: 2),
            child: Row(
              children: [
                Icon(LucideIcons.folderOpen, size: 14, color: g.muted),
                const SizedBox(width: 6),
                Expanded(child: Text(l.replaceFirst('📂', '').trim(), maxLines: 1, overflow: TextOverflow.ellipsis, style: Type.codeSmall.copyWith(color: g.codePath))),
              ],
            ),
          ),
        );
      } else if (l.startsWith('✓') || l.startsWith('✗') || l.startsWith('✔') || l.startsWith('✘')) {
        flush();
        final ok = l.startsWith('✓') || l.startsWith('✔');
        out.add(
          Padding(
            padding: const EdgeInsets.symmetric(vertical: 3),
            child: Row(
              children: [
                Icon(ok ? LucideIcons.check : LucideIcons.x, size: 16, color: ok ? g.ok : g.critical),
                const SizedBox(width: 8),
                Expanded(child: Text(l.substring(1).trim(), style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted))),
              ],
            ),
          ),
        );
      } else {
        prose.add(raw);
      }
    }
    flush();
    if (caret) out.add(_Caret(color: g.brandText));
    return Column(crossAxisAlignment: CrossAxisAlignment.start, children: out);
  }
}

/// A blinking text caret while the answer streams in.
class _Caret extends StatefulWidget {
  const _Caret({required this.color});
  final Color color;
  @override
  State<_Caret> createState() => _CaretState();
}

class _CaretState extends State<_Caret> with SingleTickerProviderStateMixin {
  late final AnimationController _c = AnimationController(vsync: this, duration: const Duration(milliseconds: 900));

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (!reducedMotion(context) && !_c.isAnimating) _c.repeat(reverse: true);
  }

  @override
  void dispose() {
    _c.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) => FadeTransition(
    opacity: _c,
    child: Container(margin: const EdgeInsets.only(left: 2, top: 2), width: 2, height: 18, color: widget.color),
  );
}

/// Tool steps, grouped: "Checked 2 local sources · 1.8 s", each step with
/// its time. Open while running; tap to expand or collapse; tap a step for
/// its output.
class _ToolsGroup extends StatefulWidget {
  const _ToolsGroup(this.it, {required this.live});
  final ToolsItem it;
  final bool live;
  @override
  State<_ToolsGroup> createState() => _ToolsGroupState();
}

class _ToolsGroupState extends State<_ToolsGroup> {
  bool? _open;
  String? _expanded;

  String _summary(List<ToolStep> steps) {
    final reads = steps.where((s) => const {'read_file', 'list_files', 'list_dir'}.contains(s.tool)).length;
    final failed = steps.where((s) => s.status == 'failed').length;
    final base = reads == steps.length ? 'Checked $reads local source${reads == 1 ? '' : 's'}' : 'Used tools for ${steps.length} step${steps.length == 1 ? '' : 's'}';
    return failed > 0 ? '$base · $failed failed' : base;
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final steps = widget.it.steps;
    final runningNow = steps.any((s) => s.status == 'running');
    final open = (_open ?? steps.length <= 3) || runningNow;
    final total = steps.fold<int>(0, (a, s) => a + s.durationMs);
    return AnimatedContainer(
      duration: Motion.base,
      decoration: BoxDecoration(
        color: g.surface,
        borderRadius: BorderRadius.circular(Radii.md),
        border: Border.all(color: runningNow ? g.brand.withValues(alpha: .4) : g.border),
      ),
      padding: const EdgeInsets.all(12),
      child: Column(
        children: [
          Semantics(
            button: true,
            expanded: open,
            child: GestureDetector(
              behavior: HitTestBehavior.opaque,
              onTap: () => setState(() => _open = !open),
              child: Row(
                children: [
                  Icon(runningNow ? toolIcon(steps.lastWhere((s) => s.status == 'running').tool) : LucideIcons.fileText, size: 16, color: g.secondary),
                  const SizedBox(width: 6),
                  Expanded(
                    child: Text(
                      runningNow ? 'Running ${steps.lastWhere((s) => s.status == 'running').label}' : _summary(steps),
                      maxLines: 1,
                      overflow: TextOverflow.ellipsis,
                      style: Type.calloutStrong.copyWith(color: g.text),
                    ),
                  ),
                  if (total > 0) ...[const SizedBox(width: 6), Text(_dur(total), style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: g.muted))],
                  const SizedBox(width: 6),
                  AnimatedRotation(turns: open ? .5 : 0, duration: Motion.base, child: Icon(LucideIcons.chevronDown, size: 16, color: g.muted)),
                ],
              ),
            ),
          ),
          AnimatedSize(
            duration: Motion.base,
            curve: Motion.curve,
            alignment: Alignment.topCenter,
            child: !open
                ? const SizedBox(width: double.infinity)
                : Padding(
                    padding: const EdgeInsets.only(top: 8),
                    child: Column(
                      children: [
                        for (final s in steps)
                          GestureDetector(
                            behavior: HitTestBehavior.opaque,
                            onTap: s.output.isEmpty ? null : () => setState(() => _expanded = _expanded == s.id ? null : s.id),
                            child: Column(
                              crossAxisAlignment: CrossAxisAlignment.start,
                              children: [
                                ConstrainedBox(
                                  constraints: const BoxConstraints(minHeight: 36),
                                  child: Row(
                                    children: [
                                      SizedBox.square(
                                        dimension: 16,
                                        child: AnimatedSwitcher(
                                          duration: Motion.base,
                                          child: s.status == 'running'
                                              ? CircularProgressIndicator(key: const ValueKey('r'), strokeWidth: 1.6, color: g.brandText)
                                              : Icon(
                                                  s.status == 'failed' ? LucideIcons.x : LucideIcons.check,
                                                  key: ValueKey(s.status),
                                                  size: 16,
                                                  color: s.status == 'failed' ? g.critical : g.muted,
                                                ),
                                        ),
                                      ),
                                      const SizedBox(width: 8),
                                      Expanded(child: Text(s.label, maxLines: 2, overflow: TextOverflow.ellipsis, style: Type.callout.copyWith(color: g.secondary))),
                                      if (s.durationMs > 0) Text(_dur(s.durationMs), style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: g.muted)),
                                    ],
                                  ),
                                ),
                                if (s.status == 'running' && s.live.isNotEmpty) ...[
                                  const SizedBox(height: 4),
                                  _LiveTerminal(s.live),
                                  const SizedBox(height: 8),
                                ] else if (_expanded == s.id) ...[const SizedBox(height: 4), CodeBlock(s.output, maxLines: 16), const SizedBox(height: 8)],
                              ],
                            ),
                          ),
                      ],
                    ),
                  ),
          ),
        ],
      ),
    );
  }

  static String _dur(int ms) => ms < 1000 ? '$ms ms' : '${(ms / 1000).toStringAsFixed(1)} s';
}

/// A running command's output as it prints: the last lines, in a terminal
/// panel with a live dot (owner's request: "live terminal").
class _LiveTerminal extends StatelessWidget {
  const _LiveTerminal(this.text);
  final String text;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final lines = text.trimRight().split('\n');
    final tail = lines.length > 10 ? lines.sublist(lines.length - 10) : lines;
    return Semantics(
      liveRegion: true,
      label: 'Command output',
      child: Container(
        width: double.infinity,
        padding: const EdgeInsets.fromLTRB(12, 10, 12, 10),
        decoration: BoxDecoration(color: const Color(0xFF0B0F14), borderRadius: BorderRadius.circular(Radii.code), border: Border.all(color: g.border)),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            Row(
              children: [
                Container(width: 6, height: 6, decoration: BoxDecoration(color: g.ok, shape: BoxShape.circle)),
                const SizedBox(width: 6),
                Text('live', style: Type.caption.copyWith(color: g.ok)),
                if (lines.length > 10) ...[const Spacer(), Text('last 10 of ${lines.length} lines', style: Type.caption.copyWith(color: g.muted))],
              ],
            ),
            const SizedBox(height: 6),
            Text(tail.join('\n'), style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: const Color(0xFFD7E0EA), height: 1.45)),
          ],
        ),
      ),
    );
  }
}

/// An approval inside the chat: risk and time left, what it does, the path
/// or command, the tool, and Reject / Review. Once decided it shrinks to a
/// one-line record.
class _InlineApproval extends StatelessWidget {
  const _InlineApproval(this.it, {required this.onReview, required this.onReject});
  final ApprovalItem it;
  final VoidCallback onReview, onReject;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final a = it.approval;
    final rc = g.risk(a.risk);
    if (it.state != 'pending') {
      final (IconData icon, Color c, String word) = switch (it.state) {
        'approved' => (LucideIcons.check, g.ok, 'Approved'),
        'rejected' => (LucideIcons.ban, g.critical, 'Rejected'),
        _ => (LucideIcons.clock, g.muted, 'Expired'),
      };
      final by = it.decidedBy.isEmpty ? '' : ' by ${it.decidedBy}';
      final via = it.decidedVia.isEmpty ? '' : ' via ${it.decidedVia}';
      return Row(
        children: [
          Icon(icon, size: 16, color: c),
          const SizedBox(width: 8),
          Expanded(child: Text('${a.tool} · $word$by$via', style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: g.muted))),
        ],
      );
    }
    final path = a.command ?? a.workspace;
    final title = a.description.isEmpty ? a.tool : a.description.replaceAll('`', '');
    return HeroMode(
      enabled: !reducedMotion(context),
      child: Hero(
        tag: 'approval-${a.id}',
        flightShuttleBuilder: approvalShuttle,
        child: Material(type: MaterialType.transparency, child: _pending(context, g, a, rc, path, title)),
      ),
    );
  }

  Widget _pending(BuildContext context, GubernColors g, ApprovalView a, Color rc, String? path, String title) {
    return Container(
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.lg), border: Border.all(color: rc.withValues(alpha: .35))),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(children: [RiskBadge(a.risk), const Spacer(), Countdown(a.expiresAt, style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400))]),
          const SizedBox(height: 8),
          Text(title, style: Type.bodyStrong.copyWith(color: g.text)),
          if (path != null && path.isNotEmpty) ...[
            const SizedBox(height: 8),
            Text(path, maxLines: 3, overflow: TextOverflow.ellipsis, style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: g.codePath)),
          ],
          const SizedBox(height: 8),
          Row(
            children: [
              Icon(toolIcon(a.tool), size: 16, color: g.muted),
              const SizedBox(width: 6),
              Text(a.tool, style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: g.muted)),
            ],
          ),
          const SizedBox(height: 8),
          Row(
            mainAxisAlignment: MainAxisAlignment.end,
            children: [
              if (!a.highRisk) _SmallButton('Reject', onTap: onReject),
              const SizedBox(width: 8),
              _SmallButton('Review', filled: true, onTap: onReview),
            ],
          ),
        ],
      ),
    );
  }
}

/// What a run changed in a git workspace, with diffs and an undo that
/// waits for an approval.
class _ChangesCard extends StatefulWidget {
  const _ChangesCard({required this.api, required this.runId});
  final GubernApi api;
  final String runId;
  @override
  State<_ChangesCard> createState() => _ChangesCardState();
}

class _ChangesCardState extends State<_ChangesCard> {
  List<RunCheckpoint>? _cps;
  int? _open;
  String _diff = '';
  bool _asked = false;

  /// Per file (Claude Code-style review): kept, or undo asked.
  final Set<String> _kept = {};
  final Set<String> _undoAsked = {};

  @override
  void initState() {
    super.initState();
    unawaited(widget.api.runChanges(widget.runId).then((c) {
      if (mounted) setState(() => _cps = c);
    }).catchError((_) {}));
  }

  Future<void> _toggle(int step) async {
    if (_open == step) return setState(() => _open = null);
    setState(() => (_open = step, _diff = 'Loading…'));
    final d = await widget.api.runDiff(widget.runId, step).catchError((_) => "Couldn't load the diff.");
    if (mounted) setState(() => _diff = d.isEmpty ? 'No changes.' : d);
  }

  Future<void> _undo() async {
    try {
      await widget.api.restoreRun(widget.runId, 0);
      if (!mounted) return;
      setState(() => _asked = true);
      ScaffoldMessenger.of(context).showSnackBar(const SnackBar(content: Text('Undo requested. Approve it in the Inbox to restore the files.')));
    } catch (_) {
      if (mounted) ScaffoldMessenger.of(context).showSnackBar(const SnackBar(content: Text("Couldn't request the undo.")));
    }
  }

  Future<void> _undoFile(String path) async {
    try {
      await widget.api.restoreRun(widget.runId, 0, files: [path]);
      HapticFeedback.mediumImpact();
      if (!mounted) return;
      setState(() => _undoAsked.add(path));
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text('Undo of $path requested. Approve it in the Inbox.')));
    } catch (e) {
      if (mounted) ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text("Couldn't request the undo: $e")));
    }
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final steps = (_cps ?? const <RunCheckpoint>[]).where((c) => c.step > 0 && c.files.isNotEmpty).toList();
    if (steps.isEmpty) return const SizedBox.shrink();
    final files = {for (final c in steps) for (final f in c.files) f.substring(2)};
    return Container(
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.lg), border: Border.all(color: g.border)),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              Icon(LucideIcons.gitCommitHorizontal, size: 20, color: g.secondary),
              const SizedBox(width: 8),
              Text('Changed ${files.length} file${files.length == 1 ? '' : 's'}', style: Type.bodyStrong.copyWith(color: g.text)),
            ],
          ),
          const SizedBox(height: 12),
          Text('checkpointed in git, your branch untouched', style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted)),
          const SizedBox(height: 4),
          for (final c in steps)
            for (final f in c.files) ...[
              GestureDetector(
                behavior: HitTestBehavior.opaque,
                onTap: () => unawaited(_toggle(c.step)),
                child: ConstrainedBox(
                  constraints: const BoxConstraints(minHeight: 44),
                  child: Row(
                    children: [
                      Text(
                        f[0],
                        style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: f.startsWith('A') ? g.ok : (f.startsWith('D') ? g.critical : g.warnText)),
                      ),
                      const SizedBox(width: 8),
                      Expanded(
                        child: Text(
                          f.substring(2),
                          maxLines: 1,
                          overflow: TextOverflow.ellipsis,
                          style: Type.codeSmall.copyWith(
                            fontWeight: FontWeight.w400,
                            color: _kept.contains(f.substring(2)) || _undoAsked.contains(f.substring(2)) ? g.muted : g.text,
                            decoration: _undoAsked.contains(f.substring(2)) ? TextDecoration.lineThrough : null,
                          ),
                        ),
                      ),
                      if (_undoAsked.contains(f.substring(2)))
                        Text('undo asked', style: Type.caption.copyWith(color: g.warnText))
                      else if (_kept.contains(f.substring(2)))
                        Text('kept', style: Type.caption.copyWith(color: g.ok))
                      else ...[
                        _FileAction(icon: LucideIcons.check, label: 'Keep ${f.substring(2)}', color: g.ok, onTap: () => setState(() => _kept.add(f.substring(2)))),
                        _FileAction(icon: LucideIcons.undo2, label: 'Undo ${f.substring(2)}', color: g.critical, onTap: () => unawaited(_undoFile(f.substring(2)))),
                      ],
                      AnimatedRotation(turns: _open == c.step ? .25 : 0, duration: Motion.base, child: Icon(LucideIcons.chevronRight, size: 16, color: g.muted)),
                    ],
                  ),
                ),
              ),
              if (_open == c.step && f == c.files.last) Padding(padding: const EdgeInsets.only(bottom: 8), child: CodeBlock(_diff, maxLines: 18)),
            ],
          const SizedBox(height: 4),
          _SmallButton(_asked ? 'Waiting for approval' : 'Undo these changes', color: _asked ? g.muted : g.critical, onTap: _asked ? null : _undo),
        ],
      ),
    );
  }
}

/// A 36-square icon action on a changed file (Keep, Undo).
class _FileAction extends StatelessWidget {
  const _FileAction({required this.icon, required this.label, required this.color, required this.onTap});
  final IconData icon;
  final String label;
  final Color color;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) => Semantics(
    button: true,
    label: label,
    excludeSemantics: true,
    child: GestureDetector(
      behavior: HitTestBehavior.opaque,
      onTap: () {
        HapticFeedback.selectionClick();
        onTap();
      },
      child: SizedBox.square(dimension: 36, child: Icon(icon, size: 16, color: color)),
    ),
  );
}

class _BrowserCard extends StatelessWidget {
  const _BrowserCard(this.it);
  final BrowserItem it;
  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Container(
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.lg), border: Border.all(color: g.border)),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          ClipRRect(
            borderRadius: BorderRadius.circular(Radii.code),
            child: Container(
              height: 206,
              width: double.infinity,
              decoration: BoxDecoration(color: g.surfaceHigh, border: Border.all(color: g.border), borderRadius: BorderRadius.circular(Radii.code)),
              child: it.image != null
                  ? Semantics(
                      image: true,
                      label: 'Screenshot of ${it.title.isEmpty ? it.url : it.title}',
                      child: Image.memory(it.image!, fit: BoxFit.cover, alignment: Alignment.topCenter, gaplessPlayback: true),
                    )
                  : Column(
                      mainAxisAlignment: MainAxisAlignment.center,
                      children: [
                        Icon(LucideIcons.globe, size: 28, color: g.muted),
                        const SizedBox(height: 12),
                        Text('No screenshot', style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted)),
                      ],
                    ),
            ),
          ),
          const SizedBox(height: 12),
          Text(it.title.isEmpty ? 'Page' : it.title, maxLines: 2, overflow: TextOverflow.ellipsis, style: Type.bodyStrong.copyWith(color: g.text)),
          const SizedBox(height: 12),
          Text(it.url, maxLines: 1, overflow: TextOverflow.ellipsis, style: Type.codeSmall.copyWith(fontWeight: FontWeight.w400, color: g.secondary)),
          if (!it.ok) ...[const SizedBox(height: 12), Text("Couldn't open this page.", style: Type.caption.copyWith(color: g.critical))],
        ],
      ),
    );
  }
}

class _SkillChip extends StatelessWidget {
  const _SkillChip(this.it);
  final SkillItem it;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Align(
      alignment: Alignment.centerLeft,
      child: Semantics(
        label: 'Using skill ${it.name}',
        child: Container(
          constraints: const BoxConstraints(minHeight: 28),
          padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 4),
          decoration: BoxDecoration(color: g.surfaceHigh, borderRadius: BorderRadius.circular(Radii.xs)),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              Icon(LucideIcons.bookOpen, size: 16, color: g.secondary),
              const SizedBox(width: 6),
              Text('Using skill ', style: Type.captionStrong.copyWith(color: g.secondary)),
              Text(it.name, style: Type.codeSmall.copyWith(color: g.secondary)),
            ],
          ),
        ),
      ),
    );
  }
}

/// A conversation state line: a hairline above an overline ("STOPPED",
/// "NETWORK OFF"), tinted for warnings and errors.
class _StatusLine extends StatelessWidget {
  const _StatusLine(this.it);
  final StatusItem it;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final c = switch (it.tone) {
      'danger' => g.critical,
      'warn' => g.warnText,
      'ok' => g.ok,
      _ => g.muted,
    };
    return Container(
      width: double.infinity,
      padding: const EdgeInsets.only(top: 16, bottom: 4),
      decoration: BoxDecoration(border: Border(top: BorderSide(color: g.border))),
      child: Text(it.text.toUpperCase(), style: Type.overline.copyWith(color: c)),
    );
  }
}

class _ChatEmpty extends StatelessWidget {
  const _ChatEmpty({required this.mode, required this.onPick, required this.bottom});
  final ChatMode mode;
  final ValueChanged<String> onPick;
  final double bottom;

  static const _ideas = {
    ChatMode.chat: ['Summarise what my agents did today', 'Explain the last failed run'],
    ChatMode.agent: ['Run the tests and fix what fails', 'Check disk usage on the build box'],
    ChatMode.team: ['Plan and ship the README refresh', 'Review open TODOs and triage them'],
    ChatMode.research: ['Compare vector databases for 10M rows', 'What changed in Go 1.26?'],
  };

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return ListView(
      padding: EdgeInsets.fromLTRB(16, 48, 16, bottom),
      children: [
        const Center(child: AnimatedGubernMark(size: 44)),
        const SizedBox(height: 16),
        Center(child: Text(mode.hint, style: Type.title2.copyWith(color: g.text))),
        const SizedBox(height: 6),
        Center(child: Text('Risky steps pause for your approval.', style: Type.callout.copyWith(color: g.muted))),
        const SizedBox(height: 24),
        for (final (i, s) in _ideas[mode]!.indexed)
          FadeSlideIn.indexed(
            i,
            key: ValueKey('$mode$s'),
            child: Padding(
              padding: const EdgeInsets.only(bottom: 12),
              child: GestureDetector(
                onTap: () => onPick(s),
                child: Container(
                  constraints: const BoxConstraints(minHeight: 48),
                  padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 12),
                  decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.md), border: Border.all(color: g.border)),
                  child: Row(
                    children: [
                      Expanded(child: Text(s, style: Type.body.copyWith(color: g.text))),
                      Icon(LucideIcons.arrowUpLeft, size: 16, color: g.muted),
                    ],
                  ),
                ),
              ),
            ),
          ),
      ],
    );
  }
}

/// The glass composer: mode, the reply field, send or stop, and the run's
/// options (network, a completion check).
class _Composer extends StatelessWidget {
  const _Composer({
    required this.controller,
    required this.focus,
    required this.mode,
    required this.attachments,
    required this.onAttach,
    required this.onRemoveAttachment,
    required this.commands,
    required this.onCommand,
    required this.access,
    required this.onAccess,
    required this.running,
    required this.hasHistory,
    required this.onMode,
    required this.check,
    required this.showCheck,
    required this.onToggleCheck,
    required this.network,
    required this.networkNeedsApproval,
    required this.onToggleNetwork,
    required this.onSend,
    required this.onStop,
  });
  final TextEditingController controller;

  /// PC files attached with "@" ([onAttach] opens the picker).
  final List<AttachedFile> attachments;
  final VoidCallback onAttach;
  final ValueChanged<AttachedFile> onRemoveAttachment;

  /// Slash commands matching what's typed ("/" shows them all).
  final List<SlashCommand> commands;
  final ValueChanged<SlashCommand> onCommand;

  /// The chat's mode (R3) and the tap that changes it.
  final String access;
  final VoidCallback onAccess;

  /// Agent mode's optional completion check ("done when this passes").
  final TextEditingController check;
  final bool showCheck;
  final VoidCallback onToggleCheck;

  /// The run's network ("on"/"off"); null where the server can't enforce it.
  final String? network;
  final bool networkNeedsApproval;
  final VoidCallback? onToggleNetwork;
  final FocusNode focus;
  final ChatMode mode;
  final bool running, hasHistory;
  final VoidCallback onMode;
  final VoidCallback onSend, onStop;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final canSend = controller.text.trim().isNotEmpty && !running;
    Widget chip(IconData icon, String label, {VoidCallback? onTap, bool on = false, Color? color, String? semantics}) => Semantics(
      button: true,
      toggled: on,
      label: semantics ?? label,
      excludeSemantics: true,
      child: GestureDetector(
        onTap: onTap == null
            ? null
            : () {
                HapticFeedback.selectionClick();
                onTap();
              },
        child: AnimatedContainer(
          duration: Motion.quick,
          constraints: const BoxConstraints(minHeight: 28),
          padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 4),
          decoration: BoxDecoration(color: on ? g.selected : g.surfaceHigh, borderRadius: BorderRadius.circular(Radii.xs)),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              Nudge(trigger: label, child: Icon(icon, size: 16, color: color ?? (on ? g.brandText : g.secondary))),
              const SizedBox(width: 6),
              RollLabel(label, style: Type.captionStrong.copyWith(color: color ?? (on ? g.brandText : g.secondary))),
            ],
          ),
        ),
      ),
    );
    final agentish = mode == ChatMode.agent || mode == ChatMode.team;
    return Glass(
      padding: const EdgeInsets.all(12),
      child: Column(
        mainAxisSize: MainAxisSize.min,
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          AnimatedSize(
            duration: Motion.base,
            curve: Motion.curve,
            child: commands.isEmpty
                ? const SizedBox(width: double.infinity)
                : Padding(
                    padding: const EdgeInsets.only(bottom: 8),
                    child: Column(
                      crossAxisAlignment: CrossAxisAlignment.stretch,
                      children: [
                        for (final c in commands)
                          InkWell(
                            borderRadius: BorderRadius.circular(Radii.sm),
                            onTap: () => onCommand(c),
                            child: Padding(
                              padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 8),
                              child: Row(
                                children: [
                                  Container(
                                    padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 3),
                                    decoration: BoxDecoration(color: g.selected, borderRadius: BorderRadius.circular(Radii.xs)),
                                    child: Text('/${c.name}', style: Type.codeSmall.copyWith(color: g.brandText)),
                                  ),
                                  const SizedBox(width: 10),
                                  Expanded(child: Text(c.summary, style: Type.callout.copyWith(color: g.secondary))),
                                  Icon(LucideIcons.workflow, size: 14, color: g.muted),
                                ],
                              ),
                            ),
                          ),
                      ],
                    ),
                  ),
          ),
          if (attachments.isNotEmpty)
            Padding(
              padding: const EdgeInsets.only(bottom: 8),
              child: Wrap(
                spacing: 6,
                runSpacing: 6,
                children: [
                  for (final f in attachments)
                    Container(
                      padding: const EdgeInsets.fromLTRB(8, 4, 4, 4),
                      decoration: BoxDecoration(color: g.surfaceHigh, borderRadius: BorderRadius.circular(Radii.pill), border: Border.all(color: g.border)),
                      child: Row(
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          Icon(LucideIcons.fileText, size: 14, color: g.ok),
                          const SizedBox(width: 6),
                          ConstrainedBox(
                            constraints: const BoxConstraints(maxWidth: 160),
                            child: Text(f.name, overflow: TextOverflow.ellipsis, style: Type.captionStrong.copyWith(color: g.text)),
                          ),
                          GestureDetector(
                            onTap: () => onRemoveAttachment(f),
                            child: Padding(padding: const EdgeInsets.all(4), child: Icon(LucideIcons.x, size: 14, color: g.muted, semanticLabel: 'Remove ${f.name}')),
                          ),
                        ],
                      ),
                    ),
                ],
              ),
            ),
          Row(
            crossAxisAlignment: CrossAxisAlignment.end,
            children: [
              SizedBox(
                width: 32,
                height: 36,
                child: IconButton(
                  tooltip: 'Mode: ${mode.label}',
                  padding: EdgeInsets.zero,
                  onPressed: onMode,
                  icon: Icon(_modeIcon(mode), size: 20, color: g.secondary),
                ),
              ),
              const SizedBox(width: 8),
              Expanded(
                child: TextField(
                  controller: controller,
                  focusNode: focus,
                  minLines: 1,
                  maxLines: 6,
                  textInputAction: TextInputAction.newline,
                  style: Type.body.copyWith(color: g.text),
                  decoration: InputDecoration(
                    hintText: hasHistory ? 'Reply  ·  / for commands, @ for files' : '${mode.hint}  ·  /  @',
                    hintStyle: Type.body.copyWith(color: g.muted),
                    filled: false,
                    isDense: true,
                    border: InputBorder.none,
                    enabledBorder: InputBorder.none,
                    focusedBorder: InputBorder.none,
                    contentPadding: const EdgeInsets.symmetric(vertical: 6),
                  ),
                ),
              ),
              const SizedBox(width: 8),
              AnimatedSwitcher(
                duration: Motion.base,
                transitionBuilder: (c, a) => ScaleTransition(scale: a, child: FadeTransition(opacity: a, child: c)),
                child: running && !canSend
                    ? Semantics(
                        key: const ValueKey('stop'),
                        button: true,
                        label: 'Stop',
                        excludeSemantics: true,
                        child: GestureDetector(
                          onTap: onStop,
                          child: Container(
                            width: 36,
                            height: 36,
                            decoration: BoxDecoration(color: g.surface3, shape: BoxShape.circle),
                            child: Icon(LucideIcons.square, size: 14, color: g.text),
                          ),
                        ),
                      )
                    : Semantics(
                        key: const ValueKey('send'),
                        button: true,
                        enabled: canSend,
                        label: 'Send',
                        excludeSemantics: true,
                        child: GestureDetector(
                          onTap: canSend ? onSend : null,
                          child: AnimatedContainer(
                            duration: Motion.fast,
                            width: 36,
                            height: 36,
                            decoration: BoxDecoration(color: canSend ? g.brand : g.surface3, shape: BoxShape.circle),
                            child: Icon(LucideIcons.arrowUp, size: 20, color: canSend ? Colors.white : g.muted),
                          ),
                        ),
                      ),
              ),
            ],
          ),
          AnimatedSize(
            duration: Motion.base,
            curve: Motion.curve,
            child: agentish && showCheck
                ? Padding(
                    padding: const EdgeInsets.only(top: 8),
                    child: TextField(
                      controller: check,
                      style: Type.code.copyWith(color: g.text),
                      autocorrect: false,
                      enableSuggestions: false,
                      decoration: InputDecoration(
                        isDense: true,
                        hintText: 'Done when this passes, e.g. go test ./...',
                        hintStyle: Type.callout.copyWith(color: g.muted),
                        prefixIcon: Icon(LucideIcons.listChecks, size: 18, color: g.ok),
                      ),
                    ),
                  )
                : const SizedBox(width: double.infinity),
          ),
          const SizedBox(height: 8),
          Row(
            children: [
              chip(
                switch (access) { 'ask' => LucideIcons.messageCircle, 'assist' => LucideIcons.eye, _ => LucideIcons.shieldCheck },
                // Plain words for what the chat may do (redesign 2026-12-14).
                switch (access) { 'ask' => 'Answer only', 'assist' => 'Read only', _ => 'Ask before changes' },
                onTap: onAccess,
                on: access == 'operate',
                color: access == 'operate' ? g.warnText : null,
                semantics: switch (access) {
                  'ask' => 'Answer only: no tools. Tap to change.',
                  'assist' => 'Read only: reads and searches, changes nothing. Tap to change.',
                  _ => 'Ask before changes: may change files and run commands, each after your approval. Tap to change.',
                },
              ),
              const SizedBox(width: 8),
              chip(LucideIcons.atSign, 'File', onTap: onAttach, semantics: 'Attach a file from your computer'),
              const SizedBox(width: 8),
              if (network != null)
                chip(
                  network == 'on' ? LucideIcons.globe : LucideIcons.globeLock,
                  networkNeedsApproval ? 'Network · ask' : (network == 'on' ? 'Network on' : 'Network off'),
                  onTap: onToggleNetwork,
                  color: networkNeedsApproval ? g.warnText : null,
                  semantics: network == 'on' ? 'Network on for this run' : 'Network off for this run',
                ),
              if (network != null && agentish) const SizedBox(width: 8),
              if (agentish) chip(LucideIcons.listChecks, 'Add check', onTap: onToggleCheck, on: showCheck, semantics: 'Completion check'),
            ],
          ),
        ],
      ),
    );
  }
}
