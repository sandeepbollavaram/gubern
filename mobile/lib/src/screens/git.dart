import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:lucide_icons_flutter/lucide_icons.dart';

import '../api.dart';
import '../ui/kit.dart';
import '../ui/scroll_motion.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'shell.dart' show HeaderIcon;

/// The Git panel for a workspace (owner's request, 2026-11-14): branch and
/// upstream, what changed, each file's diff, a commit, and a push that
/// first asks for an approval (it leaves the computer).
class GitScreen extends StatefulWidget {
  const GitScreen({super.key, required this.api, required this.workspace, this.onApproval});
  final GubernApi api;
  final String workspace;

  /// Opens the push approval (the review screen) once it's asked for.
  final Future<void> Function(String approvalId)? onApproval;
  @override
  State<GitScreen> createState() => _GitScreenState();
}

class _GitScreenState extends State<GitScreen> {
  GitStatus? _st;
  Object? _error;
  final Set<String> _picked = {};
  String? _open;
  String _diff = '';
  final _msg = TextEditingController();
  bool _committing = false, _pushing = false;

  @override
  void initState() {
    super.initState();
    unawaited(_load());
  }

  @override
  void dispose() {
    _msg.dispose();
    super.dispose();
  }

  Future<void> _load() async {
    try {
      final s = await widget.api.gitStatus(widget.workspace);
      if (!mounted) return;
      setState(() {
        _st = s;
        _error = null;
        _picked.removeWhere((p) => !s.files.any((f) => f.path == p));
      });
    } catch (e) {
      if (mounted) setState(() => _error = e);
    }
  }

  Future<void> _toggle(String path) async {
    if (_open == path) return setState(() => _open = null);
    setState(() => (_open = path, _diff = 'Loading…'));
    try {
      final d = await widget.api.gitDiff(widget.workspace, path);
      if (mounted && _open == path) setState(() => _diff = d.isEmpty ? 'No changes.' : d);
    } catch (e) {
      if (mounted) setState(() => _diff = "Couldn't load the diff: $e");
    }
  }

  Future<void> _commit() async {
    final m = _msg.text.trim();
    if (m.isEmpty) return _toast('Write a commit message first.');
    setState(() => _committing = true);
    try {
      final hash = await widget.api.gitCommit(widget.workspace, m, files: _picked.toList());
      HapticFeedback.mediumImpact();
      _msg.clear();
      _picked.clear();
      _toast('Committed $hash');
      await _load();
    } catch (e) {
      _toast(_why(e));
    } finally {
      if (mounted) setState(() => _committing = false);
    }
  }

  Future<void> _push() async {
    setState(() => _pushing = true);
    try {
      final id = await widget.api.gitPush(widget.workspace);
      HapticFeedback.mediumImpact();
      _toast('Push asked for. It runs once approved.');
      if (widget.onApproval != null) await widget.onApproval!(id);
      await _load();
    } catch (e) {
      _toast(_why(e));
    } finally {
      if (mounted) setState(() => _pushing = false);
    }
  }

  void _toast(String t) {
    if (mounted) ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(t)));
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final st = _st;
    return Scaffold(
      body: Ambient(
        child: SafeArea(
          child: Column(
            children: [
              NavHeader(title: 'Git · ${widget.workspace}', back: 'Chat', trailing: HeaderIcon(LucideIcons.refreshCw, tooltip: 'Refresh', onTap: _load)),
              Expanded(
                child: GubernRefresh(
                  onRefresh: _load,
                  child: ListView(
                    padding: const EdgeInsets.fromLTRB(16, 8, 16, 32),
                    children: [
                      if (_error != null)
                        EmptyState(icon: LucideIcons.gitBranch, color: g.warnText, title: _errorTitle(_error), body: _why(_error))
                      else if (st == null)
                        const SkeletonList(count: 4)
                      else ...[
                        _BranchCard(st: st, pushing: _pushing, onPush: st.upstream.isNotEmpty && st.ahead > 0 ? _push : null),
                        const SizedBox(height: 20),
                        SectionLabel('Changes', count: st.files.isEmpty ? null : st.files.length),
                        if (st.files.isEmpty)
                          Text('Nothing changed since the last commit.', style: Type.callout.copyWith(color: g.muted))
                        else
                          Container(
                            decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.xl), border: Border.all(color: g.border)),
                            child: Column(
                              children: [
                                for (final (i, f) in st.files.indexed) ...[
                                  if (i > 0) Divider(color: g.divider, height: 1),
                                  _FileRow(
                                    f: f,
                                    picked: _picked.contains(f.path),
                                    open: _open == f.path,
                                    onPick: (v) => setState(() => v ? _picked.add(f.path) : _picked.remove(f.path)),
                                    onOpen: () => unawaited(_toggle(f.path)),
                                  ),
                                  if (_open == f.path) Padding(padding: const EdgeInsets.fromLTRB(12, 0, 12, 12), child: DiffView(_diff)),
                                ],
                              ],
                            ),
                          ),
                        if (st.files.isNotEmpty) ...[
                          const SizedBox(height: 20),
                          SectionLabel(_picked.isEmpty ? 'Commit everything' : 'Commit ${_picked.length} selected'),
                          TextField(
                            controller: _msg,
                            minLines: 1,
                            maxLines: 4,
                            style: Type.body.copyWith(color: g.text),
                            decoration: const InputDecoration(hintText: 'What changed, and why'),
                          ),
                          const SizedBox(height: 10),
                          FilledButton.icon(
                            onPressed: _committing ? null : () => unawaited(_commit()),
                            icon: _committing ? const SizedBox(width: 16, height: 16, child: CircularProgressIndicator(strokeWidth: 2)) : const Icon(LucideIcons.gitCommitHorizontal, size: 18),
                            label: Text(_picked.isEmpty ? 'Commit all changes' : 'Commit selected'),
                          ),
                          const SizedBox(height: 6),
                          Text("Commits stay on the computer; nothing is pushed until you approve a push.", style: Type.caption.copyWith(color: g.muted)),
                        ],
                      ],
                    ],
                  ),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }

  static String _errorTitle(Object? e) => switch (e) {
    ApiException(reason: 'not-a-repo') => 'Not a git repository',
    ApiException(reason: 'no-git') => 'Git is not installed on the computer',
    ApiException(status: 403) => "This phone can't use Git here",
    _ => "Can't read Git right now",
  };
}

String _why(Object? e) => switch (e) {
  ApiException(reason: 'not-a-repo') => 'This workspace folder has no git repository.',
  ApiException(reason: 'nothing-to-commit') => 'Nothing to commit.',
  ApiException(reason: 'no-upstream') => 'This branch has no upstream to push to. Set one up on the computer first.',
  ApiException(:final message) => message,
  null => 'Something went wrong.',
  _ => '$e',
};

class _BranchCard extends StatelessWidget {
  const _BranchCard({required this.st, required this.pushing, required this.onPush});
  final GitStatus st;
  final bool pushing;
  final VoidCallback? onPush;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Container(
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(
        borderRadius: BorderRadius.circular(Radii.xl),
        border: Border.all(color: g.border),
        gradient: LinearGradient(colors: [Color.alphaBlend(g.brand.withValues(alpha: g.ambient ? .14 : .07), g.surface), g.surface]),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(
            children: [
              IconTile(LucideIcons.gitBranch, color: g.brandText, size: 38, iconSize: 19),
              const SizedBox(width: 12),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(st.branch.isEmpty ? '(no branch)' : st.branch, style: Type.headline.copyWith(color: g.text)),
                    Text(st.upstream.isEmpty ? 'no upstream' : '→ ${st.upstream}', style: Type.codeSmall.copyWith(color: g.secondary)),
                  ],
                ),
              ),
              if (st.ahead > 0) Tag('↑${st.ahead}', color: g.brandText),
              if (st.behind > 0) ...[const SizedBox(width: 6), Tag('↓${st.behind}', color: g.warnText)],
              if (st.ahead == 0 && st.behind == 0 && st.upstream.isNotEmpty) Tag('in sync', color: g.ok, mono: false),
            ],
          ),
          if (st.lastHash.isNotEmpty) ...[
            const SizedBox(height: 12),
            Text('${st.lastHash}  ${st.lastSubject}', maxLines: 1, overflow: TextOverflow.ellipsis, style: Type.codeSmall.copyWith(color: g.muted)),
          ],
          if (onPush != null) ...[
            const SizedBox(height: 14),
            SizedBox(
              width: double.infinity,
              child: OutlinedButton.icon(
                onPressed: pushing ? null : onPush,
                icon: pushing ? const SizedBox(width: 16, height: 16, child: CircularProgressIndicator(strokeWidth: 2)) : const Icon(LucideIcons.upload, size: 18),
                label: Text('Push ${st.ahead} commit${st.ahead == 1 ? '' : 's'} (asks for approval)'),
              ),
            ),
          ],
        ],
      ),
    );
  }
}

class _FileRow extends StatelessWidget {
  const _FileRow({required this.f, required this.picked, required this.open, required this.onPick, required this.onOpen});
  final GitFile f;
  final bool picked, open;
  final ValueChanged<bool> onPick;
  final VoidCallback onOpen;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final code = f.status.trim();
    final (label, color) = switch (code) {
      '??' => ('new', g.ok),
      'A' => ('added', g.ok),
      'D' => ('deleted', g.critical),
      'R' => ('renamed', g.ai),
      _ => ('changed', g.warnText),
    };
    return InkWell(
      onTap: onOpen,
      child: Padding(
        padding: const EdgeInsets.fromLTRB(4, 4, 12, 4),
        child: Row(
          children: [
            Checkbox(value: picked, onChanged: (v) => onPick(v ?? false), visualDensity: VisualDensity.compact),
            Expanded(child: Text(f.path, maxLines: 2, overflow: TextOverflow.ellipsis, style: Type.codeSmall.copyWith(color: g.text))),
            const SizedBox(width: 8),
            Text(label, style: Type.caption.copyWith(color: color)),
            AnimatedRotation(turns: open ? .25 : 0, duration: Motion.base, child: Icon(LucideIcons.chevronRight, size: 16, color: g.muted)),
          ],
        ),
      ),
    );
  }
}

/// A unified diff with added lines green and removed lines red.
class DiffView extends StatelessWidget {
  const DiffView(this.diff, {super.key});
  final String diff;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final lines = diff.split('\n');
    final shown = lines.length > 400 ? lines.sublist(0, 400) : lines;
    return Container(
      width: double.infinity,
      padding: const EdgeInsets.all(10),
      decoration: BoxDecoration(color: g.canvas, borderRadius: BorderRadius.circular(Radii.code), border: Border.all(color: g.border)),
      child: SingleChildScrollView(
        scrollDirection: Axis.horizontal,
        child: SelectableText.rich(
          TextSpan(
            children: [
              for (final l in shown)
                TextSpan(
                  text: '$l\n',
                  style: Type.codeSmall.copyWith(
                    fontWeight: FontWeight.w400,
                    color: l.startsWith('+') && !l.startsWith('+++')
                        ? g.ok
                        : l.startsWith('-') && !l.startsWith('---')
                        ? g.critical
                        : l.startsWith('@@')
                        ? g.ai
                        : g.secondary,
                  ),
                ),
              if (lines.length > 400) TextSpan(text: '… ${lines.length - 400} more lines', style: Type.caption.copyWith(color: g.muted)),
            ],
          ),
        ),
      ),
    );
  }
}
