import 'dart:async';
import 'dart:convert';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:lucide_icons_flutter/lucide_icons.dart';

import '../api.dart';
import '../commands.dart';
import '../ui/kit.dart';
import '../ui/scroll_motion.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'shell.dart';

/// Files (owner decision D-FILES1): the computer's drives and folders, from
/// the phone. Off until the owner turns it on at the PC (read only, or read
/// and write); this phone can always turn it off. Gubern's own keys, audit
/// log and settings, and any ".secrets" folder, are never reachable; every
/// read and change is in the server's audit log.
class FilesTab extends StatefulWidget {
  const FilesTab({super.key, required this.scope});
  final AppScope scope;
  @override
  State<FilesTab> createState() => _FilesTabState();
}

class _FilesTabState extends State<FilesTab> {
  FilesAccess? _access;
  Object? _accessError;
  List<FileRoot>? _roots;
  String? _path;
  List<FileEntry>? _entries;
  Object? _listError;
  bool _busy = false;
  Timer? _poll;

  GubernApi get _api => widget.scope.api;

  @override
  void initState() {
    super.initState();
    unawaited(_load());
    _poll = Timer.periodic(const Duration(seconds: 15), (_) => unawaited(_loadAccess()));
    widget.scope.filesFolder.addListener(_follow);
  }

  @override
  void dispose() {
    _poll?.cancel();
    widget.scope.filesFolder.removeListener(_follow);
    super.dispose();
  }

  // A folder picked in Search opens here.
  void _follow() {
    final p = widget.scope.filesFolder.value;
    if (p == null) return;
    widget.scope.filesFolder.value = null;
    unawaited(_open(p));
  }

  Future<void> _loadAccess() async {
    try {
      final a = await _api.filesAccess();
      if (!mounted) return;
      final was = _access?.on ?? false;
      setState(() {
        _access = a;
        _accessError = null;
      });
      if (a.on && (!was || _roots == null)) await _loadRoots();
      if (!a.on) setState(() => _roots = _entries = null);
    } catch (e) {
      if (mounted) setState(() => _accessError = e);
    }
  }

  Future<void> _loadRoots() async {
    try {
      final r = await _api.fileRoots();
      if (!mounted) return;
      setState(() => _roots = r);
      if (_path == null && r.isNotEmpty) await _open(r.first.path);
    } catch (e) {
      if (mounted) setState(() => _listError = e);
    }
  }

  Future<void> _load() async {
    await _loadAccess();
    if (_path != null && (_access?.on ?? false)) await _open(_path!);
  }

  Future<void> _open(String path) async {
    setState(() {
      _path = path;
      _entries = null;
      _listError = null;
    });
    try {
      final (clean, entries) = await _api.listFiles(path);
      if (!mounted || _path != path) return;
      setState(() {
        _path = clean;
        _entries = entries;
      });
    } catch (e) {
      if (mounted && _path == path) setState(() => _listError = e);
    }
  }

  Future<void> _turnOff() async {
    setState(() => _busy = true);
    try {
      final a = await _api.turnOffFiles();
      HapticFeedback.mediumImpact();
      if (!mounted) return;
      setState(() {
        _access = a;
        _roots = _entries = null;
      });
      ScaffoldMessenger.of(context).showSnackBar(const SnackBar(content: Text('PC files are off for this phone.')));
    } catch (e) {
      if (mounted) _toast(_why(e));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  void _toast(String text) => ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(text)));

  Future<bool> _do(Future<void> Function() op, String ok) async {
    try {
      await op();
      HapticFeedback.lightImpact();
      if (mounted) _toast(ok);
      if (_path != null) await _open(_path!);
      return true;
    } catch (e) {
      HapticFeedback.heavyImpact();
      if (mounted) _toast(_why(e));
      return false;
    }
  }

  Future<String?> _askName(String title, {String initial = '', String action = 'Save'}) {
    final c = TextEditingController(text: initial);
    final g = context.g;
    return showDialog<String>(
      context: context,
      builder: (d) => AlertDialog(
        title: Text(title, style: Type.headline.copyWith(color: g.text)),
        content: TextField(controller: c, autofocus: true, decoration: const InputDecoration(hintText: 'Name'), onSubmitted: (v) => Navigator.pop(d, v.trim())),
        actions: [
          TextButton(onPressed: () => Navigator.pop(d), child: const Text('Cancel')),
          TextButton(onPressed: () => Navigator.pop(d, c.text.trim()), child: Text(action)),
        ],
      ),
    );
  }

  bool _badName(String n) => n.isEmpty || n.contains('/') || n.contains(r'\') || n == '.' || n == '..';

  Future<void> _newFolder() async {
    final n = await _askName('New folder', action: 'Create');
    if (n == null || _path == null) return;
    if (_badName(n)) return _toast("A name can't be empty or contain / or \\.");
    await _do(() => _api.makeFolder(_join(_path!, n)), 'Created $n');
  }

  Future<void> _newFile() async {
    final n = await _askName('New text file', initial: 'notes.txt', action: 'Create');
    if (n == null || _path == null) return;
    if (_badName(n)) return _toast("A name can't be empty or contain / or \\.");
    await _do(() => _api.writeFile(_join(_path!, n), const []), 'Created $n');
  }

  Future<void> _rename(FileEntry e) async {
    final n = await _askName('Rename', initial: e.name);
    if (n == null || n == e.name) return;
    if (_badName(n)) return _toast("A name can't be empty or contain / or \\.");
    await _do(() => _api.renameFile(e.path, _join(_parent(e.path), n)), 'Renamed to $n');
  }

  Future<void> _delete(FileEntry e) async {
    final g = context.g;
    final sure = await showDialog<bool>(
      context: context,
      builder: (d) => AlertDialog(
        title: Text('Delete ${e.name}?', style: Type.headline.copyWith(color: g.text)),
        content: Text(
          e.dir ? 'The folder is deleted from the computer if it is empty.' : "The file is deleted from the computer. It doesn't go to the Recycle Bin.",
          style: Type.callout.copyWith(color: g.secondary),
        ),
        actions: [
          TextButton(onPressed: () => Navigator.pop(d, false), child: const Text('Cancel')),
          TextButton(onPressed: () => Navigator.pop(d, true), child: Text('Delete', style: TextStyle(color: g.critical))),
        ],
      ),
    );
    if (sure == true) await _do(() => _api.deleteFile(e.path), 'Deleted ${e.name}');
  }

  Future<void> _workHere(String path) async {
    try {
      final name = await _api.workHere(path);
      if (!mounted || name.isEmpty) return;
      HapticFeedback.mediumImpact();
      await Navigator.push(context, MaterialPageRoute(builder: (_) => widget.scope.chatScreen(mode: ChatMode.agent, workspace: name)));
    } catch (e) {
      if (mounted) _toast(_why(e));
    }
  }

  void _actions(FileEntry e) {
    final g = context.g;
    unawaited(
      showModalBottomSheet<void>(
        context: context,
        builder: (s) => SafeArea(
          child: Column(
            mainAxisSize: MainAxisSize.min,
            crossAxisAlignment: CrossAxisAlignment.stretch,
            children: [
              Padding(padding: const EdgeInsets.fromLTRB(20, 4, 20, 8), child: Text(e.name, style: Type.headline.copyWith(color: g.text), overflow: TextOverflow.ellipsis)),
              if (e.dir)
                ListTile(
                  leading: Icon(LucideIcons.workflow, color: g.brandText),
                  title: Text('Work here with an agent', style: Type.body.copyWith(color: g.text)),
                  subtitle: Text('An Agent chat in this folder, sandboxed to it', style: Type.caption.copyWith(color: g.muted)),
                  onTap: () {
                    Navigator.pop(s);
                    unawaited(_workHere(e.path));
                  },
                ),
              ListTile(
                leading: Icon(LucideIcons.pencil, color: g.secondary),
                title: Text('Rename', style: Type.body.copyWith(color: g.text)),
                onTap: () {
                  Navigator.pop(s);
                  unawaited(_rename(e));
                },
              ),
              ListTile(
                leading: Icon(LucideIcons.trash2, color: g.critical),
                title: Text('Delete', style: Type.body.copyWith(color: g.critical)),
                onTap: () {
                  Navigator.pop(s);
                  unawaited(_delete(e));
                },
              ),
              const SizedBox(height: 8),
            ],
          ),
        ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final a = _access;
    final writable = a?.writable ?? false;
    return SafeArea(
      bottom: false,
      child: CollapsingTitle(title: 'Files', child: GubernRefresh(
        onRefresh: _load,
        child: ListView(
          physics: const AlwaysScrollableScrollPhysics(),
          padding: EdgeInsets.fromLTRB(16, 0, 16, GlassTabBar.reserve(context)),
          children: [
            LargeTitle(
              'Files',
              trailing: Row(
                mainAxisSize: MainAxisSize.min,
                children: [
                  HeaderIcon(LucideIcons.search, tooltip: 'Search', onTap: () => unawaited(widget.scope.openSearch(context))),
                  if (writable && _path != null) ...[
                    HeaderIcon(LucideIcons.filePlus, tooltip: 'New text file', onTap: _newFile),
                    HeaderIcon(LucideIcons.folderPlus, tooltip: 'New folder', onTap: _newFolder),
                  ],
                ],
              ),
            ),
            const SizedBox(height: 12),
            ..._body(context),
          ],
        ),
      )),
    );
  }

  List<Widget> _body(BuildContext context) {
    final g = context.g;
    final a = _access;
    final err = _accessError;
    if (a == null && err == null) return const [SkeletonList(count: 3)];
    if (err is ApiException && err.status == 403) {
      return [
        EmptyState(
          icon: LucideIcons.smartphone,
          color: g.warnText,
          title: 'Pair this phone again for Files',
          body: 'This phone was paired before Files existed, so its key may not open files. In the dashboard, open Devices, pair a new phone, and scan the code with this app.',
        ),
      ];
    }
    if (err != null || a == null) {
      return [EmptyState(icon: LucideIcons.wifiOff, color: g.warnText, title: "Can't check right now", body: _why(err))];
    }
    if (!a.available) {
      return [
        EmptyState(icon: LucideIcons.hardDrive, title: 'Not on this server', body: 'This Gubern server is older than PC files. Update it to browse the computer from here.'),
      ];
    }
    if (!a.on) return [_OffHero(changedVia: a.changedVia)];

    final roots = _roots;
    final path = _path;
    final writable = a.writable;
    return [
      _OnStrip(writable: a.writable, busy: _busy, onOff: _turnOff),
      const SizedBox(height: 16),
      if (roots != null && roots.isNotEmpty)
        SizedBox(
          height: 40,
          child: ListView(
            scrollDirection: Axis.horizontal,
            children: [
              for (final r in roots)
                Padding(
                  padding: const EdgeInsets.only(right: 8),
                  child: _Chip(
                    icon: r.kind == 'home' ? LucideIcons.house : LucideIcons.hardDrive,
                    label: r.name,
                    selected: path != null && path.toLowerCase().startsWith(r.path.toLowerCase()) && (r.kind == 'home' || !_underHome(path, roots)),
                    onTap: () => unawaited(_open(r.path)),
                  ),
                ),
            ],
          ),
        ),
      if (path != null) ...[
        const SizedBox(height: 12),
        _Crumbs(path: path, onOpen: (p) => unawaited(_open(p)), onUp: _parent(path) == path ? null : () => unawaited(_open(_parent(path)))),
        if (writable) ...[
          const SizedBox(height: 8),
          _WorkHereBar(onTap: () => unawaited(_workHere(path))),
        ],
        const SizedBox(height: 12),
      ],
      if (_listError != null)
        Panel(child: Text(_why(_listError), style: Type.callout.copyWith(color: g.warnText)))
      else if (_entries == null)
        const SkeletonList(count: 5)
      else if (_entries!.isEmpty)
        EmptyState(icon: LucideIcons.folderOpen, title: 'Empty folder', body: writable ? 'Add a text file or a folder with the buttons above.' : 'Nothing in here.')
      else
        Container(
          decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.xl), border: Border.all(color: g.border)),
          child: ClipRRect(
            borderRadius: BorderRadius.circular(Radii.xl),
            child: Material(
              type: MaterialType.transparency,
              child: Column(
                children: [
                  for (final (i, e) in _entries!.indexed) ...[
                    if (i > 0) Padding(padding: const EdgeInsets.only(left: 64), child: Divider(color: g.divider, height: 1)),
                    FadeSlideIn.indexed(
                      i,
                      key: ValueKey(e.path),
                      child: _EntryRow(
                        e: e,
                        onTap: e.protected
                            ? () => _toast('Gubern protects this folder (its keys, audit log and settings).')
                            : e.dir
                            ? () => unawaited(_open(e.path))
                            : () => unawaited(_view(e, writable)),
                        onLongPress: writable && !e.protected ? () => _actions(e) : null,
                      ),
                    ),
                  ],
                ],
              ),
            ),
          ),
        ),
    ];
  }

  bool _underHome(String path, List<FileRoot> roots) =>
      roots.any((r) => r.kind == 'home' && path.toLowerCase().startsWith(r.path.toLowerCase()));

  Future<void> _view(FileEntry e, bool writable) async {
    final changed = await Navigator.push<bool>(context, MaterialPageRoute(builder: (_) => FileViewer(api: _api, entry: e, writable: writable)));
    if (changed == true && _path != null) await _open(_path!);
  }
}

// ---------------------------------------------------------------------------
// Pieces
// ---------------------------------------------------------------------------

/// Off: what Files is and how to turn it on (only at the computer).
class _OffHero extends StatelessWidget {
  const _OffHero({required this.changedVia});
  final String changedVia;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Container(
      padding: const EdgeInsets.fromLTRB(20, 28, 20, 22),
      decoration: BoxDecoration(
        borderRadius: BorderRadius.circular(Radii.xxl),
        border: Border.all(color: g.border),
        gradient: LinearGradient(
          begin: Alignment.topLeft,
          end: Alignment.bottomRight,
          colors: [Color.alphaBlend(g.brand.withValues(alpha: g.ambient ? .14 : .07), g.surface), g.surface],
        ),
      ),
      child: Column(
        children: [
          Container(
            width: 72,
            height: 72,
            alignment: Alignment.center,
            decoration: BoxDecoration(
              shape: BoxShape.circle,
              color: g.brand.withValues(alpha: .14),
              boxShadow: [BoxShadow(color: g.brand.withValues(alpha: g.ambient ? .35 : .15), blurRadius: 24, spreadRadius: -4)],
            ),
            child: Icon(LucideIcons.hardDrive, size: 32, color: g.brandText),
          ),
          const SizedBox(height: 18),
          Text("Your computer's files", style: Type.title2.copyWith(color: g.text), textAlign: TextAlign.center),
          const SizedBox(height: 8),
          Text(
            'Browse every drive, open documents and photos, and edit text files from here.',
            style: Type.callout.copyWith(color: g.secondary),
            textAlign: TextAlign.center,
          ),
          const SizedBox(height: 20),
          for (final (icon, text) in [
            (LucideIcons.monitor, 'Turn it on at your computer: Dashboard → Files'),
            (LucideIcons.shieldCheck, 'Choose read only, or read and write'),
            (LucideIcons.lock, "Gubern's own keys and audit log stay out of reach"),
          ])
            Padding(
              padding: const EdgeInsets.only(bottom: 10),
              child: Row(
                children: [
                  IconTile(icon, color: g.brandText, size: 32, iconSize: 16),
                  const SizedBox(width: 12),
                  Expanded(child: Text(text, style: Type.callout.copyWith(color: g.text))),
                ],
              ),
            ),
          if (changedVia == 'mobile') ...[
            const SizedBox(height: 4),
            Text('Turned off from a phone.', style: Type.caption.copyWith(color: g.muted)),
          ],
        ],
      ),
    );
  }
}

/// On: the warning strip with the one-tap Turn off.
class _OnStrip extends StatelessWidget {
  const _OnStrip({required this.writable, required this.busy, required this.onOff});
  final bool writable, busy;
  final VoidCallback onOff;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Semantics(
      container: true,
      child: Container(
        padding: const EdgeInsets.fromLTRB(14, 10, 8, 10),
        decoration: BoxDecoration(
          color: Color.alphaBlend(g.warn.withValues(alpha: .12), g.surface),
          borderRadius: BorderRadius.circular(Radii.lg),
          border: Border.all(color: g.warn.withValues(alpha: .45)),
        ),
        child: Row(
          children: [
            Icon(LucideIcons.hardDrive, size: 18, color: g.warnText),
            const SizedBox(width: 10),
            Expanded(
              child: Text(
                writable ? 'Open to this phone · read and write' : 'Open to this phone · read only',
                style: Type.calloutStrong.copyWith(color: g.warnText),
              ),
            ),
            TextButton(
              onPressed: busy ? null : onOff,
              child: busy
                  ? SizedBox(width: 16, height: 16, child: CircularProgressIndicator(strokeWidth: 2, color: g.warnText))
                  : Text('Turn off', style: Type.calloutStrong.copyWith(color: g.critical)),
            ),
          ],
        ),
      ),
    );
  }
}

class _Chip extends StatelessWidget {
  const _Chip({required this.icon, required this.label, required this.selected, required this.onTap});
  final IconData icon;
  final String label;
  final bool selected;
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Semantics(
      button: true,
      selected: selected,
      child: GestureDetector(
        onTap: () {
          HapticFeedback.selectionClick();
          onTap();
        },
        child: AnimatedContainer(
          duration: Motion.fast,
          padding: const EdgeInsets.symmetric(horizontal: 14),
          alignment: Alignment.center,
          decoration: BoxDecoration(
            color: selected ? g.selected : g.surface,
            borderRadius: BorderRadius.circular(Radii.pill),
            border: Border.all(color: selected ? g.brand.withValues(alpha: .5) : g.border),
          ),
          child: Row(
            mainAxisSize: MainAxisSize.min,
            children: [
              Icon(icon, size: 16, color: selected ? g.brandText : g.secondary),
              const SizedBox(width: 6),
              Text(label, style: Type.calloutStrong.copyWith(color: selected ? g.brandText : g.text)),
            ],
          ),
        ),
      ),
    );
  }
}

/// "Work here with an agent": an Agent chat in the folder on screen.
class _WorkHereBar extends StatelessWidget {
  const _WorkHereBar({required this.onTap});
  final VoidCallback onTap;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Material(
      color: Colors.transparent,
      child: InkWell(
        borderRadius: BorderRadius.circular(Radii.lg),
        onTap: () {
          HapticFeedback.selectionClick();
          onTap();
        },
        child: Ink(
          padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 12),
          decoration: BoxDecoration(
            borderRadius: BorderRadius.circular(Radii.lg),
            gradient: LinearGradient(colors: [g.brand.withValues(alpha: .18), g.ai.withValues(alpha: .12)]),
            border: Border.all(color: g.brand.withValues(alpha: .35)),
          ),
          child: Row(
            children: [
              Icon(LucideIcons.workflow, size: 18, color: g.brandText),
              const SizedBox(width: 10),
              Expanded(child: Text('Work here with an agent', style: Type.calloutStrong.copyWith(color: g.brandText))),
              Text('/fix  /test  /review', style: Type.codeSmall.copyWith(color: g.muted)),
              const SizedBox(width: 6),
              Icon(LucideIcons.chevronRight, size: 16, color: g.brandText),
            ],
          ),
        ),
      ),
    );
  }
}

/// The folder path as tappable parts, with an Up button.
class _Crumbs extends StatelessWidget {
  const _Crumbs({required this.path, required this.onOpen, required this.onUp});
  final String path;
  final ValueChanged<String> onOpen;
  final VoidCallback? onUp;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final parts = _crumbs(path);
    return Row(
      children: [
        SizedBox.square(
          dimension: 40,
          child: IconButton(tooltip: 'Up one folder', onPressed: onUp, icon: Icon(LucideIcons.arrowUp, size: 20, color: onUp == null ? g.disabled : g.secondary)),
        ),
        Expanded(
          child: SingleChildScrollView(
            scrollDirection: Axis.horizontal,
            reverse: true,
            child: Row(
              children: [
                for (final (i, c) in parts.indexed) ...[
                  if (i > 0) Padding(padding: const EdgeInsets.symmetric(horizontal: 2), child: Icon(LucideIcons.chevronRight, size: 14, color: g.muted)),
                  GestureDetector(
                    onTap: () => onOpen(c.$2),
                    child: Padding(
                      padding: const EdgeInsets.symmetric(vertical: 8, horizontal: 2),
                      child: Text(c.$1, style: Type.codeSmall.copyWith(color: i == parts.length - 1 ? g.text : g.secondary)),
                    ),
                  ),
                ],
              ],
            ),
          ),
        ),
      ],
    );
  }
}

class _EntryRow extends StatelessWidget {
  const _EntryRow({required this.e, required this.onTap, this.onLongPress});
  final FileEntry e;
  final VoidCallback onTap;
  final VoidCallback? onLongPress;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final (icon, tint) = e.protected
        ? (LucideIcons.lock, g.muted)
        : e.dir
        ? (LucideIcons.folder, g.brandText)
        : _isImage(e.name)
        ? (LucideIcons.image, g.ai)
        : _isText(e.name)
        ? (LucideIcons.fileText, g.ok)
        : (LucideIcons.file, g.secondary);
    final meta = [
      if (!e.dir) _size(e.size),
      if (e.modified != null) ago(e.modified!),
      if (e.protected) 'protected',
    ].join(' · ');
    return InkWell(
      onTap: onTap,
      onLongPress: onLongPress == null
          ? null
          : () {
              HapticFeedback.mediumImpact();
              onLongPress!();
            },
      child: ConstrainedBox(
        constraints: const BoxConstraints(minHeight: 60),
        child: Padding(
          padding: const EdgeInsets.symmetric(horizontal: 14, vertical: 10),
          child: Row(
            children: [
              IconTile(icon, color: tint, size: 36, iconSize: 18),
              const SizedBox(width: 14),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(e.name, maxLines: 1, overflow: TextOverflow.ellipsis, style: Type.body.copyWith(color: e.hidden || e.protected ? g.muted : g.text)),
                    if (meta.isNotEmpty) ...[const SizedBox(height: 2), Text(meta, style: Type.caption.copyWith(color: g.muted))],
                  ],
                ),
              ),
              if (e.dir && !e.protected) Icon(LucideIcons.chevronRight, size: 18, color: g.muted),
            ],
          ),
        ),
      ),
    );
  }
}

// ---------------------------------------------------------------------------
// Viewer
// ---------------------------------------------------------------------------

/// A file from the computer: text (editable when writes are allowed) or an
/// image. Anything else says what it is.
class FileViewer extends StatefulWidget {
  const FileViewer({super.key, required this.api, required this.entry, required this.writable});
  final GubernApi api;
  final FileEntry entry;
  final bool writable;
  @override
  State<FileViewer> createState() => _FileViewerState();
}

class _FileViewerState extends State<FileViewer> {
  Uint8List? _bytes;
  String? _text;
  Object? _error;
  bool _editing = false;
  bool _saving = false;
  bool _changed = false;
  late final TextEditingController _edit = TextEditingController();

  FileEntry get e => widget.entry;
  bool get _image => _isImage(e.name);
  bool get _viewable => _image || _isText(e.name);

  @override
  void initState() {
    super.initState();
    if (_viewable && e.size <= (_image ? 5 << 20 : 1 << 20)) unawaited(_load());
  }

  @override
  void dispose() {
    _edit.dispose();
    super.dispose();
  }

  Future<void> _load() async {
    try {
      final b = await widget.api.readFile(e.path, max: _image ? 5 << 20 : 1 << 20);
      if (!mounted) return;
      setState(() {
        _bytes = b;
        if (!_image) _text = utf8.decode(b, allowMalformed: true);
      });
    } catch (err) {
      if (mounted) setState(() => _error = err);
    }
  }

  Future<void> _save() async {
    setState(() => _saving = true);
    try {
      await widget.api.writeFile(e.path, utf8.encode(_edit.text), overwrite: true);
      HapticFeedback.mediumImpact();
      if (!mounted) return;
      setState(() {
        _text = _edit.text;
        _editing = false;
        _changed = true;
      });
      ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text('Saved ${e.name} on the computer')));
    } catch (err) {
      HapticFeedback.heavyImpact();
      if (mounted) ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(_why(err))));
    } finally {
      if (mounted) setState(() => _saving = false);
    }
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final canEdit = widget.writable && _text != null;
    // System back also tells the list whether a file changed.
    return PopScope(
      canPop: false,
      onPopInvokedWithResult: (didPop, _) {
        if (!didPop) Navigator.pop(context, _changed);
      },
      child: Scaffold(
        body: Ambient(
          child: SafeArea(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.stretch,
              children: [
                Row(
                  children: [
                    IconButton(
                      tooltip: 'Back',
                      onPressed: () => Navigator.pop(context, _changed),
                      icon: Icon(LucideIcons.chevronLeft, color: g.brandText),
                    ),
                    Expanded(
                      child: Column(
                        crossAxisAlignment: CrossAxisAlignment.start,
                        children: [
                          Text(e.name, maxLines: 1, overflow: TextOverflow.ellipsis, style: Type.headline.copyWith(color: g.text)),
                          Text(_size(e.size), style: Type.caption.copyWith(color: g.muted)),
                        ],
                      ),
                    ),
                    if (canEdit && !_editing)
                      TextButton(
                        onPressed: () => setState(() {
                          _edit.text = _text!;
                          _editing = true;
                        }),
                        child: const Text('Edit'),
                      ),
                    if (_editing) ...[
                      TextButton(onPressed: _saving ? null : () => setState(() => _editing = false), child: const Text('Cancel')),
                      FilledButton(
                        onPressed: _saving ? null : () => unawaited(_save()),
                        child: _saving ? const SizedBox(width: 16, height: 16, child: CircularProgressIndicator(strokeWidth: 2)) : const Text('Save'),
                      ),
                      const SizedBox(width: 8),
                    ],
                  ],
                ),
                Divider(color: g.divider, height: 1),
                Expanded(child: _content(g)),
              ],
            ),
          ),
        ),
      ),
    );
  }

  Widget _content(GubernColors g) {
    if (_error != null) {
      return Center(child: Padding(padding: const EdgeInsets.all(24), child: Text(_why(_error), style: Type.callout.copyWith(color: g.warnText), textAlign: TextAlign.center)));
    }
    if (!_viewable || e.size > (_image ? 5 << 20 : 1 << 20)) {
      return EmptyState(
        icon: LucideIcons.file,
        title: _viewable ? 'Too large to open here' : 'No preview on the phone',
        body: 'Open it on the computer, or from the dashboard\'s Files page.',
      );
    }
    if (_bytes == null) return const Center(child: CircularProgressIndicator());
    if (_image) {
      return InteractiveViewer(
        maxScale: 6,
        child: Center(child: Image.memory(_bytes!, fit: BoxFit.contain, semanticLabel: e.name, errorBuilder: (_, _, _) => Text("Couldn't show this image.", style: Type.callout.copyWith(color: g.muted)))),
      );
    }
    if (_editing) {
      return Padding(
        padding: const EdgeInsets.all(12),
        child: TextField(
          controller: _edit,
          maxLines: null,
          expands: true,
          autofocus: true,
          style: Type.codeSmall.copyWith(color: g.text, height: 1.5),
          decoration: const InputDecoration(border: InputBorder.none),
        ),
      );
    }
    return SingleChildScrollView(
      padding: const EdgeInsets.all(16),
      child: SelectableText(_text!.isEmpty ? '(empty file)' : _text!, style: Type.codeSmall.copyWith(color: _text!.isEmpty ? g.muted : g.text, height: 1.5)),
    );
  }
}

// ---------------------------------------------------------------------------
// Helpers
// ---------------------------------------------------------------------------

const _imageExt = {'png', 'jpg', 'jpeg', 'gif', 'webp', 'bmp'};
const _textExt = {
  'txt', 'md', 'json', 'yaml', 'yml', 'toml', 'cue', 'go', 'ts', 'tsx', 'js', 'jsx', 'py', 'dart', 'rs', 'java', 'c', 'h', 'cpp', 'cs', 'sh', //
  'ps1', 'bat', 'ini', 'cfg', 'conf', 'log', 'csv', 'xml', 'html', 'css', 'sql', 'env', 'gitignore',
};

String _ext(String n) => n.contains('.') ? n.substring(n.lastIndexOf('.') + 1).toLowerCase() : '';
bool _isImage(String n) => _imageExt.contains(_ext(n));
bool _isText(String n) => _textExt.contains(_ext(n)) || !n.contains('.');

String _size(int n) => n < 1024
    ? '$n B'
    : n < 1 << 20
    ? '${(n / 1024).toStringAsFixed(1)} KB'
    : n < 1 << 30
    ? '${(n / (1 << 20)).toStringAsFixed(1)} MB'
    : '${(n / (1 << 30)).toStringAsFixed(1)} GB';

bool _win(String p) => RegExp(r'^[A-Za-z]:').hasMatch(p);

/// Joins a folder on the computer and a name, in the computer's style.
String joinPath(String dir, String name) => dir.endsWith(r'\') || dir.endsWith('/') ? '$dir$name' : '$dir${_win(dir) ? r'\' : '/'}$name';
String _join(String dir, String name) => joinPath(dir, name);

/// The folder above [p] on the computer (a drive root is its own parent).
String parentPath(String p) {
  final t = p.replaceAll(RegExp(r'[\\/]+$'), '');
  final i = t.lastIndexOf(RegExp(r'[\\/]'));
  if (i < 0) return p;
  final up = t.substring(0, i);
  if (RegExp(r'^[A-Za-z]:$').hasMatch(up)) return '$up\\';
  return up.isEmpty ? '/' : up;
}

String _parent(String p) => parentPath(p);

List<(String, String)> _crumbs(String p) {
  final parts = p.split(RegExp(r'[\\/]')).where((x) => x.isNotEmpty).toList();
  final out = <(String, String)>[];
  var acc = _win(p) ? '' : '/';
  for (final (i, part) in parts.indexed) {
    acc = i == 0 && _win(p) ? '$part\\' : joinPath(acc, part);
    out.add((part, acc));
  }
  return out.isEmpty ? [(p, p)] : out;
}

String _why(Object? e) {
  if (e is ApiException) {
    return switch (e.reason) {
      'files-off' => 'PC files were turned off.',
      'files-read-only' => 'PC files are read only.',
      'protected' => 'Gubern protects this location (its keys, audit log and settings).',
      'exists' => 'Something with that name is already there.',
      'not-empty' => "The folder isn't empty. Only empty folders can be deleted.",
      'too-large' || 'too-large-to-show' => 'Too large to open on the phone.',
      'not-found' => "It isn't there any more.",
      _ => e.message,
    };
  }
  return e == null ? 'Something went wrong.' : '$e';
}

// ---------------------------------------------------------------------------
// Picker (@ in the chat composer)
// ---------------------------------------------------------------------------

/// Picks a text file on the computer to attach to a chat message ("@").
/// Search by name or browse from Home; the file's text (up to 64 KB) comes
/// back, ready to send inline.
Future<AttachedFile?> pickPcFile(BuildContext context, GubernApi api) => showModalBottomSheet<AttachedFile>(
  context: context,
  isScrollControlled: true,
  useSafeArea: true,
  builder: (_) => FractionallySizedBox(heightFactor: .88, child: _FilePicker(api: api)),
);

class _FilePicker extends StatefulWidget {
  const _FilePicker({required this.api});
  final GubernApi api;
  @override
  State<_FilePicker> createState() => _FilePickerState();
}

class _FilePickerState extends State<_FilePicker> {
  FilesAccess? _access;
  Object? _error;
  String? _home, _path;
  List<FileEntry>? _entries;
  List<FileHit>? _hits;
  String _q = '';
  Timer? _debounce;
  bool _reading = false;

  @override
  void initState() {
    super.initState();
    unawaited(_init());
  }

  @override
  void dispose() {
    _debounce?.cancel();
    super.dispose();
  }

  Future<void> _init() async {
    try {
      final a = await widget.api.filesAccess();
      if (!mounted) return;
      setState(() => _access = a);
      if (!a.on) return;
      final roots = await widget.api.fileRoots();
      if (roots.isEmpty || !mounted) return;
      _home = roots.first.path;
      await _open(roots.first.path);
    } catch (e) {
      if (mounted) setState(() => _error = e);
    }
  }

  Future<void> _open(String p) async {
    setState(() {
      _path = p;
      _entries = null;
    });
    try {
      final (clean, entries) = await widget.api.listFiles(p);
      if (mounted && _path == p) {
        setState(() {
          _path = clean;
          _entries = entries;
        });
      }
    } catch (e) {
      if (mounted) setState(() => _error = e);
    }
  }

  void _search(String q) {
    _debounce?.cancel();
    setState(() => _q = q.trim());
    if (_q.length < 2) {
      setState(() => _hits = null);
      return;
    }
    _debounce = Timer(const Duration(milliseconds: 350), () async {
      final home = _home;
      if (home == null) return;
      try {
        final (hits, _) = await widget.api.searchFiles(home, _q);
        if (mounted) setState(() => _hits = hits);
      } catch (e) {
        if (mounted) setState(() => _error = e);
      }
    });
  }

  Future<void> _pick(FileEntry e) async {
    if (e.dir) {
      setState(() {
        _hits = null;
        _q = '';
      });
      await _open(e.path);
      return;
    }
    if (e.size > maxAttachmentBytes) {
      _toast('${e.name} is ${_size(e.size)}; attachments are up to 64 KB of text.');
      return;
    }
    setState(() => _reading = true);
    try {
      final bytes = await widget.api.readFile(e.path, max: maxAttachmentBytes);
      if (bytes.contains(0)) {
        _toast("${e.name} isn't a text file.");
        return;
      }
      if (mounted) Navigator.pop(context, AttachedFile(e.path, e.name, utf8.decode(bytes, allowMalformed: true)));
    } catch (err) {
      _toast(_why(err));
    } finally {
      if (mounted) setState(() => _reading = false);
    }
  }

  void _toast(String t) => ScaffoldMessenger.of(context).showSnackBar(SnackBar(content: Text(t)));

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final a = _access;
    return Material(
      color: g.canvas,
      borderRadius: const BorderRadius.vertical(top: Radius.circular(Radii.xl)),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.stretch,
        children: [
          Padding(
            padding: const EdgeInsets.fromLTRB(20, 16, 12, 8),
            child: Row(
              children: [
                Icon(LucideIcons.atSign, size: 20, color: g.brandText),
                const SizedBox(width: 8),
                Expanded(child: Text('Attach a file from your computer', style: Type.headline.copyWith(color: g.text))),
                IconButton(tooltip: 'Close', onPressed: () => Navigator.pop(context), icon: Icon(LucideIcons.x, color: g.secondary)),
              ],
            ),
          ),
          if (a == null && _error == null)
            const Padding(padding: EdgeInsets.all(16), child: SkeletonList(count: 3))
          else if (_error != null && a == null)
            Padding(padding: const EdgeInsets.all(20), child: Text(_error is ApiException && (_error as ApiException).status == 403 ? 'Pair this phone again to use PC files (Files tab explains).' : _why(_error), style: Type.callout.copyWith(color: g.warnText)))
          else if (a != null && !a.on)
            Padding(
              padding: const EdgeInsets.all(20),
              child: Text('PC files are off. Turn them on at your computer (Dashboard → Files) to attach files here.', style: Type.callout.copyWith(color: g.secondary)),
            )
          else ...[
            Padding(
              padding: const EdgeInsets.symmetric(horizontal: 16),
              child: TextField(
                onChanged: _search,
                style: Type.body.copyWith(color: g.text),
                decoration: InputDecoration(isDense: true, prefixIcon: Icon(LucideIcons.search, size: 18, color: g.muted), hintText: 'Search your home folder'),
              ),
            ),
            if (_q.length < 2 && _path != null)
              Padding(
                padding: const EdgeInsets.fromLTRB(4, 8, 16, 0),
                child: _Crumbs(path: _path!, onOpen: (p) => unawaited(_open(p)), onUp: parentPath(_path!) == _path ? null : () => unawaited(_open(parentPath(_path!)))),
              ),
            if (_reading) const LinearProgressIndicator(minHeight: 2),
            Expanded(
              child: Builder(
                builder: (context) {
                  final list = _q.length >= 2 ? _hits?.map((h) => h.entry).toList() : _entries;
                  if (list == null) return const Padding(padding: EdgeInsets.all(16), child: SkeletonList(count: 4));
                  if (list.isEmpty) return Center(child: Text(_q.length >= 2 ? 'No files match.' : 'Empty folder', style: Type.callout.copyWith(color: g.muted)));
                  return ListView.separated(
                    padding: const EdgeInsets.fromLTRB(8, 8, 8, 24),
                    itemCount: list.length,
                    separatorBuilder: (_, _) => Padding(padding: const EdgeInsets.only(left: 64), child: Divider(color: g.divider, height: 1)),
                    itemBuilder: (_, i) => _EntryRow(e: list[i], onTap: list[i].protected ? () => _toast('Gubern protects this folder.') : () => unawaited(_pick(list[i]))),
                  );
                },
              ),
            ),
          ],
        ],
      ),
    );
  }
}
