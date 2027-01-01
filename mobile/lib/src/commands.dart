import 'api.dart';

/// Composer slash commands and @file attachments (owner's request,
/// 2026-11-14: "work like Claude Code in chat"). Pure functions, so the
/// phone and its tests agree on exactly what is sent.

/// One slash command: what it's called, what it does, and the task an
/// agent is given. `{}` is replaced by what the person typed after it.
class SlashCommand {
  const SlashCommand(this.name, this.summary, this.task, {this.needsArg = false});
  final String name, summary, task;
  final bool needsArg;
}

const slashCommands = [
  SlashCommand(
    'fix',
    'Find and fix a problem',
    'Find and fix this problem: {}. Make the smallest change that fixes it, run the relevant tests, and summarise what you changed and why.',
    needsArg: true,
  ),
  SlashCommand(
    'test',
    'Run the tests and fix failures',
    'Run the tests{for}. If any fail, find out why and fix them, then run them again until they pass. Summarise the results.',
  ),
  SlashCommand(
    'review',
    'Review the current changes',
    'Review the current code changes (git status and git diff){for}. Point out bugs, risks and missing tests, file by file, with line references. Do not change anything.',
  ),
  SlashCommand(
    'commit',
    'Commit the changes (never pushes)',
    'Look at git status and git diff, stage the changes that belong together, and commit them with a clear message{for}. Do not push.',
  ),
  SlashCommand(
    'explain',
    'Explain how some code works',
    'Read the relevant code and explain {}: how it works, where it lives, and anything surprising. Do not change anything.',
    needsArg: true,
  ),
  SlashCommand(
    'plan',
    'Plan a change before making it',
    'Make a step-by-step plan for: {}. Read the code you need first; list the files to change and the tests to add. Do not change anything yet.',
    needsArg: true,
  ),
];

/// The commands matching what's typed so far ("/" alone shows them all),
/// or none when the text isn't a command being typed.
List<SlashCommand> commandSuggestions(String text) {
  if (!text.startsWith('/') || text.contains(' ') || text.contains('\n')) return const [];
  final q = text.substring(1).toLowerCase();
  return [for (final c in slashCommands) if (c.name.startsWith(q)) c];
}

/// Turns "/fix the login bug" into an Agent-mode task. Returns null when the
/// text isn't a known command (it's sent as typed). A command that needs
/// something after it and has nothing gets [needsArg] back as its error.
({ChatMode mode, String text})? expandCommand(String text) {
  final t = text.trim();
  if (!t.startsWith('/')) return null;
  final space = t.indexOf(RegExp(r'\s'));
  final name = (space < 0 ? t.substring(1) : t.substring(1, space)).toLowerCase();
  final arg = space < 0 ? '' : t.substring(space).trim();
  final c = slashCommands.where((c) => c.name == name).firstOrNull;
  if (c == null) return null;
  if (c.needsArg && arg.isEmpty) return null;
  final task = c.task.replaceAll('{}', arg).replaceAll('{for}', arg.isEmpty ? '' : ' for $arg');
  return (mode: ChatMode.agent, text: task);
}

/// A PC file attached to a message with "@".
class AttachedFile {
  const AttachedFile(this.path, this.name, this.content);
  final String path, name, content;
}

/// The most text a single attachment carries (the agent sees it inline).
const maxAttachmentBytes = 64 * 1024;
const _marker = '\n\n--- Attached file: ';

/// [body] with each attachment appended as a fenced block the agent reads.
String withAttachments(String body, List<AttachedFile> files) {
  if (files.isEmpty) return body;
  final b = StringBuffer(body);
  for (final f in files) {
    final fence = f.content.contains('```') ? '````' : '```';
    b
      ..write(_marker)
      ..write(f.path)
      ..write(' ---\n')
      ..write(fence)
      ..write('\n')
      ..write(f.content)
      ..write(f.content.endsWith('\n') ? '' : '\n')
      ..write(fence);
  }
  return b.toString();
}

/// Splits a sent message back into what the person wrote and the names of
/// the files attached to it (the bubble shows chips, not the file text).
(String, List<String>) splitAttachments(String text) {
  final at = text.indexOf(_marker);
  if (at < 0) return (text, const []);
  final body = text.substring(0, at);
  final names = <String>[];
  var i = at;
  while (i >= 0) {
    final start = i + _marker.length;
    final end = text.indexOf(' ---\n', start);
    if (end < 0) break;
    final path = text.substring(start, end);
    names.add(path.split(RegExp(r'[\\/]')).last);
    i = text.indexOf(_marker, end);
  }
  return (body, names);
}
