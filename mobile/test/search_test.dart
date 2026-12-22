import 'package:flutter/material.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:gubern_mobile/src/api.dart';
import 'package:gubern_mobile/src/screens/search.dart';

void main() {
  test('reads chat, approval and file results', () {
    final r = SearchResults.fromJson({
      'chats': [
        {'session_id': 's1', 'title': 'Deploy plan', 'role': 'user', 'snippet': '…please deploy the api…', 'at': '2026-11-14T06:00:00Z'},
      ],
      'approvals': [
        {'id': 'a1', 'tool': 'run_terminal', 'status': 'approved', 'description': 'Deploy', 'command': 'make deploy', 'created_at': '2026-11-14T06:00:00Z'},
      ],
    });
    expect(r.chats.single.title, 'Deploy plan');
    expect(r.approvals.single.command, 'make deploy');
    final f = FileHit.fromJson({'name': 'notes.md', 'path': r'C:\notes.md', 'dir': false, 'size': 10, 'line': 2, 'snippet': 'the budget is approved'});
    expect(f.entry.name, 'notes.md');
    expect(f.line, 2);
  });

  test('highlights every match, any case', () {
    const base = TextStyle();
    const hit = TextStyle(fontWeight: FontWeight.bold);
    final span = highlight('Deploy, then deploy again', 'deploy', base, hit);
    final bold = span.children!.whereType<TextSpan>().where((s) => s.style == hit).map((s) => s.text).toList();
    expect(bold, ['Deploy', 'deploy']);
    expect(highlight('nothing here', 'zzz', base, hit).toPlainText(), 'nothing here');
  });
}
