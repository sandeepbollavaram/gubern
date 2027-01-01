import 'dart:async';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:lucide_icons_flutter/lucide_icons.dart';

import '../api.dart';
import '../ui/kit.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'files.dart';
import 'shell.dart';

/// Search everywhere (owner's request, 2026-11-14): chats (full text, every
/// message), approvals, and, while PC files are on, the computer's files
/// (names, and contents when asked). Reached from the search icon on every
/// tab.
class SearchScreen extends StatefulWidget {
  const SearchScreen({super.key, required this.scope});
  final AppScope scope;
  @override
  State<SearchScreen> createState() => _SearchScreenState();
}

class _SearchScreenState extends State<SearchScreen> {
  final _q = TextEditingController();
  Timer? _debounce;
  int _seq = 0;
  String _query = '';
  SearchResults? _results;
  Object? _error;
  bool _loading = false;

  FilesAccess? _files;
  String? _filesRoot;
  bool _contents = false;
  List<FileHit>? _fileHits;
  bool _filesPartial = false;
  Object? _filesError;
  bool _filesLoading = false;

  GubernApi get _api => widget.scope.api;

  @override
  void initState() {
    super.initState();
    unawaited(_loadFiles());
  }

  @override
  void dispose() {
    _debounce?.cancel();
    _q.dispose();
    super.dispose();
  }

  Future<void> _loadFiles() async {
    try {
      final a = await _api.filesAccess();
      if (!a.on) {
        if (mounted) setState(() => _files = a);
        return;
      }
      final roots = await _api.fileRoots();
      if (!mounted) return;
      setState(() {
        _files = a;
        _filesRoot = roots.isEmpty ? null : roots.first.path; // Home first
      });
    } catch (_) {
      // No files scope, or off: the files section just doesn't show.
    }
  }

  void _changed(String v) {
    _debounce?.cancel();
    _debounce = Timer(const Duration(milliseconds: 350), () => unawaited(_run(v.trim())));
  }

  Future<void> _run(String q) async {
    final seq = ++_seq;
    setState(() {
      _query = q;
      _error = null;
      _filesError = null;
    });
    if (q.length < 2) {
      setState(() {
        _results = null;
        _fileHits = null;
        _loading = _filesLoading = false;
      });
      return;
    }
    setState(() => _loading = true);
    unawaited(_runFiles(q, seq));
    try {
      final r = await _api.search(q);
      if (mounted && seq == _seq) setState(() => _results = r);
    } catch (e) {
      if (mounted && seq == _seq) setState(() => _error = e);
    } finally {
      if (mounted && seq == _seq) setState(() => _loading = false);
    }
  }

  Future<void> _runFiles(String q, int seq) async {
    final root = _filesRoot;
    if (root == null || !(_files?.on ?? false)) return;
    setState(() => _filesLoading = true);
    try {
      final (hits, partial) = await _api.searchFiles(root, q, content: _contents);
      if (mounted && seq == _seq) {
        setState(() {
          _fileHits = hits;
          _filesPartial = partial;
        });
      }
    } catch (e) {
      if (mounted && seq == _seq) setState(() => _filesError = e);
    } finally {
      if (mounted && seq == _seq) setState(() => _filesLoading = false);
    }
  }

  Future<void> _openApproval(ApprovalHit h) async {
    try {
      final a = await _api.approval(h.id);
      if (!mounted) return;
      await widget.scope.openApproval(context, a, back: 'Search');
    } catch (_) {
      if (mounted) ScaffoldMessenger.of(context).showSnackBar(const SnackBar(content: Text("Couldn't open that approval.")));
    }
  }

  void _openFile(FileHit h) {
    if (h.entry.dir) {
      widget.scope.showFolder(h.entry.path);
      Navigator.pop(context);
      return;
    }
    unawaited(Navigator.push(context, MaterialPageRoute(builder: (_) => FileViewer(api: _api, entry: h.entry, writable: _files?.writable ?? false))));
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final r = _results;
    final filesOn = _files?.on ?? false;
    return Scaffold(
      body: Ambient(
        child: SafeArea(
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              Padding(
                padding: const EdgeInsets.fromLTRB(8, 8, 16, 8),
                child: Row(
                  children: [
                    IconButton(tooltip: 'Back', onPressed: () => Navigator.pop(context), icon: Icon(LucideIcons.chevronLeft, color: g.brandText)),
                    Expanded(
                      child: Container(
                        height: 48,
                        padding: const EdgeInsets.symmetric(horizontal: 14),
                        decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.lg), border: Border.all(color: g.border)),
                        child: Row(
                          children: [
                            Icon(LucideIcons.search, size: 20, color: g.muted),
                            const SizedBox(width: 10),
                            Expanded(
                              child: TextField(
                                controller: _q,
                                autofocus: true,
                                textInputAction: TextInputAction.search,
                                onChanged: _changed,
                                onSubmitted: (v) => unawaited(_run(v.trim())),
                                style: Type.body.copyWith(color: g.text),
                                decoration: InputDecoration(
                                  border: InputBorder.none,
                                  isDense: true,
                                  hintText: filesOn ? 'Search chats, approvals and PC files' : 'Search chats and approvals',
                                  hintStyle: Type.body.copyWith(color: g.muted),
                                ),
                              ),
                            ),
                            if (_q.text.isNotEmpty)
                              GestureDetector(
                                onTap: () {
                                  _q.clear();
                                  unawaited(_run(''));
                                },
                                child: Icon(LucideIcons.x, size: 18, color: g.muted),
                              ),
                          ],
                        ),
                      ),
                    ),
                  ],
                ),
              ),
              Expanded(
                child: ListView(
                  padding: const EdgeInsets.fromLTRB(16, 8, 16, 32),
                  keyboardDismissBehavior: ScrollViewKeyboardDismissBehavior.onDrag,
                  children: [
                    if (_query.length < 2)
                      _Hint(filesOn: filesOn)
                    else ...[
                      if (_error != null) Notice(text: "Couldn't search right now.", color: g.warn, icon: LucideIcons.cloudOff),
                      _Section(
                        title: 'Chats',
                        count: r?.chats.length,
                        loading: _loading && r == null,
                        empty: 'No chats mention "$_query".',
                        children: [
                          for (final c in r?.chats ?? const <ChatHit>[])
                            _Row(
                              icon: LucideIcons.messageSquare,
                              tint: g.brandText,
                              title: c.title.isEmpty ? 'Chat' : c.title,
                              snippet: c.snippet,
                              query: _query,
                              meta: '${c.role == 'user' ? 'You' : 'Agent'} · ${ago(c.at)}',
                              onTap: () => unawaited(widget.scope.openChat(context, sessionId: c.sessionId, title: c.title)),
                            ),
                        ],
                      ),
                      _Section(
                        title: 'Approvals',
                        count: r?.approvals.length,
                        loading: _loading && r == null,
                        empty: 'No approvals match.',
                        children: [
                          for (final a in r?.approvals ?? const <ApprovalHit>[])
                            _Row(
                              icon: LucideIcons.shieldCheck,
                              tint: a.status == 'pending' ? g.warnText : g.secondary,
                              title: a.description.isEmpty ? a.tool : a.description.replaceAll('`', ''),
                              snippet: a.command.isEmpty ? a.tool : a.command,
                              query: _query,
                              mono: true,
                              meta: '${a.status} · ${ago(a.createdAt)}',
                              onTap: () => unawaited(_openApproval(a)),
                            ),
                        ],
                      ),
                      if (filesOn)
                        _Section(
                          title: 'PC files',
                          count: _fileHits?.length,
                          loading: _filesLoading && _fileHits == null,
                          empty: _filesError != null ? "Couldn't search the computer." : 'No files match in your home folder.',
                          trailing: _ContentsToggle(
                            on: _contents,
                            onChanged: (v) {
                              setState(() => _contents = v);
                              if (_query.length >= 2) unawaited(_runFiles(_query, _seq));
                            },
                          ),
                          footer: _filesPartial ? 'Showing the first matches; narrow the search to see more.' : null,
                          children: [
                            for (final h in _fileHits ?? const <FileHit>[])
                              _Row(
                                icon: h.entry.dir ? LucideIcons.folder : (h.snippet.isEmpty ? LucideIcons.file : LucideIcons.fileText),
                                tint: h.entry.dir ? g.brandText : g.ok,
                                title: h.entry.name,
                                snippet: h.snippet.isEmpty ? h.entry.path : 'Line ${h.line}: ${h.snippet}',
                                query: _query,
                                mono: true,
                                onTap: () => _openFile(h),
                              ),
                          ],
                        ),
                    ],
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

class _Hint extends StatelessWidget {
  const _Hint({required this.filesOn});
  final bool filesOn;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Padding(
      padding: const EdgeInsets.only(top: 40),
      child: Column(
        children: [
          Icon(LucideIcons.search, size: 40, color: g.muted),
          const SizedBox(height: 14),
          Text('Search everything', style: Type.headline.copyWith(color: g.text)),
          const SizedBox(height: 6),
          Text(
            filesOn
                ? 'Every message in every chat, approvals, and the files on your computer.'
                : 'Every message in every chat, and approvals. Turn on PC files at your computer to search its files too.',
            style: Type.callout.copyWith(color: g.secondary),
            textAlign: TextAlign.center,
          ),
        ],
      ),
    );
  }
}

class _Section extends StatelessWidget {
  const _Section({required this.title, required this.count, required this.loading, required this.empty, required this.children, this.trailing, this.footer});
  final String title, empty;
  final int? count;
  final bool loading;
  final List<Widget> children;
  final Widget? trailing;
  final String? footer;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Padding(
      padding: const EdgeInsets.only(bottom: 24),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          SectionLabel(title, count: count != null && count! > 0 ? count : null, trailing: trailing),
          if (loading)
            const SkeletonList(count: 2)
          else if (children.isEmpty)
            Text(empty, style: Type.callout.copyWith(color: g.muted))
          else
            Container(
              decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.xl), border: Border.all(color: g.border)),
              child: ClipRRect(
                borderRadius: BorderRadius.circular(Radii.xl),
                child: Material(
                  type: MaterialType.transparency,
                  child: Column(
                    children: [
                      for (final (i, w) in children.indexed) ...[
                        if (i > 0) Padding(padding: const EdgeInsets.only(left: 62), child: Divider(color: g.divider, height: 1)),
                        w,
                      ],
                    ],
                  ),
                ),
              ),
            ),
          if (footer != null) ...[const SizedBox(height: 8), Text(footer!, style: Type.caption.copyWith(color: g.muted))],
        ],
      ),
    );
  }
}

class _ContentsToggle extends StatelessWidget {
  const _ContentsToggle({required this.on, required this.onChanged});
  final bool on;
  final ValueChanged<bool> onChanged;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Semantics(
      toggled: on,
      label: 'Search inside files',
      child: GestureDetector(
        onTap: () {
          HapticFeedback.selectionClick();
          onChanged(!on);
        },
        child: Row(
          mainAxisSize: MainAxisSize.min,
          children: [
            Icon(on ? LucideIcons.squareCheck : LucideIcons.square, size: 14, color: on ? g.brandText : g.muted),
            const SizedBox(width: 4),
            Text('Inside files', style: Type.caption.copyWith(color: on ? g.brandText : g.muted)),
          ],
        ),
      ),
    );
  }
}

/// A result row: the match highlighted in brand blue.
class _Row extends StatelessWidget {
  const _Row({required this.icon, required this.tint, required this.title, required this.snippet, required this.query, required this.onTap, this.meta, this.mono = false});
  final IconData icon;
  final Color tint;
  final String title, snippet, query;
  final String? meta;
  final bool mono;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final base = (mono ? Type.codeSmall : Type.callout).copyWith(color: g.secondary);
    return InkWell(
      onTap: onTap,
      child: Padding(
        padding: const EdgeInsets.fromLTRB(14, 12, 14, 12),
        child: Row(
          crossAxisAlignment: CrossAxisAlignment.start,
          children: [
            IconTile(icon, color: tint, size: 34, iconSize: 17),
            const SizedBox(width: 14),
            Expanded(
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  Text(title, maxLines: 1, overflow: TextOverflow.ellipsis, style: Type.bodyStrong.copyWith(color: g.text)),
                  const SizedBox(height: 3),
                  Text.rich(highlight(snippet, query, base, base.copyWith(color: g.brandText, fontWeight: FontWeight.w700)), maxLines: 2, overflow: TextOverflow.ellipsis),
                  if (meta != null) ...[const SizedBox(height: 3), Text(meta!, style: Type.caption.copyWith(color: g.muted))],
                ],
              ),
            ),
          ],
        ),
      ),
    );
  }
}

/// [text] with every case-insensitive occurrence of [query] in [hit].
TextSpan highlight(String text, String query, TextStyle base, TextStyle hit) {
  if (query.isEmpty) return TextSpan(text: text, style: base);
  final low = text.toLowerCase();
  final q = query.toLowerCase();
  final spans = <TextSpan>[];
  var i = 0;
  while (true) {
    final at = low.indexOf(q, i);
    if (at < 0) break;
    if (at > i) spans.add(TextSpan(text: text.substring(i, at), style: base));
    spans.add(TextSpan(text: text.substring(at, at + q.length), style: hit));
    i = at + q.length;
  }
  if (i < text.length) spans.add(TextSpan(text: text.substring(i), style: base));
  return TextSpan(children: spans);
}
