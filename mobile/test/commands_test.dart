import 'package:flutter_test/flutter_test.dart';
import 'package:gubern_mobile/src/api.dart';
import 'package:gubern_mobile/src/commands.dart';

void main() {
  test('"/" suggests every command; "/te" narrows; text after a space does not', () {
    expect(commandSuggestions('/').length, slashCommands.length);
    expect(commandSuggestions('/te').map((c) => c.name), ['test']);
    expect(commandSuggestions('/fix the bug'), isEmpty);
    expect(commandSuggestions('hello /fix'), isEmpty);
  });

  test('commands become Agent-mode tasks', () {
    final fix = expandCommand('/fix the login page crashes')!;
    expect(fix.mode, ChatMode.agent);
    expect(fix.text, contains('Find and fix this problem: the login page crashes.'));
    final test = expandCommand('/test')!;
    expect(test.text, startsWith('Run the tests.'));
    expect(expandCommand('/test ./internal/api')!.text, startsWith('Run the tests for ./internal/api.'));
    expect(expandCommand('/commit')!.text, contains('Do not push.'));
    expect(expandCommand('/review')!.text, contains('Do not change anything.'));
  });

  test('unknown commands, and ones missing their subject, are sent as typed', () {
    expect(expandCommand('/agent hi'), isNull);
    expect(expandCommand('/fix'), isNull);
    expect(expandCommand('just text'), isNull);
  });

  test('attachments travel inline and the bubble shows only names', () {
    const files = [AttachedFile(r'C:\proj\plan.md', 'plan.md', '# Plan\n1. ship\n'), AttachedFile('/srv/app/main.go', 'main.go', 'package main')];
    final sent = withAttachments('please review these', files);
    expect(sent, contains('--- Attached file: C:\\proj\\plan.md ---\n```\n# Plan\n1. ship\n```'));
    expect(sent, contains('```\npackage main\n```'));
    final (body, names) = splitAttachments(sent);
    expect(body, 'please review these');
    expect(names, ['plan.md', 'main.go']);
    final (plain, none) = splitAttachments('plain');
    expect(plain, 'plain');
    expect(none, isEmpty);
  });

  test('a file containing fences gets a longer fence', () {
    final sent = withAttachments('x', const [AttachedFile('/a.md', 'a.md', 'has ``` inside')]);
    expect(sent, contains('````\nhas ``` inside\n````'));
  });

  test('a title never includes attached file text', () {
    final sent = withAttachments('/agent review this plan', const [AttachedFile('/a.md', 'a.md', 'SECRET CONTENT')]);
    expect(cleanTitle(sent), 'Review this plan');
  });
}
