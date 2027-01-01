import 'package:flutter_test/flutter_test.dart';
import 'package:gubern_mobile/src/api.dart';

void main() {
  test('a connector lists only the tools agents are offered', () {
    final c = ConnectorInfo.fromJson({
      'id': 'github',
      'name': 'GitHub',
      'transport': 'http',
      'enabled': true,
      'status': {
        'state': 'connected',
        'tools': [
          {'full_name': 'mcp__github__list_issues', 'available': true, 'policy': 'allow'},
          {'full_name': 'mcp__github__create_issue', 'available': true, 'policy': 'ask'},
          {'full_name': 'mcp__github__delete_repo', 'available': true, 'policy': 'deny'},
          {'full_name': 'mcp__github__search', 'available': false, 'policy': 'ask'},
        ],
      },
    });
    expect(c.state, 'connected');
    expect(c.breaker, 'closed');
    expect(c.tools, ['mcp__github__list_issues', 'mcp__github__create_issue']);
  });

  test('an open breaker is read', () {
    final c = ConnectorInfo.fromJson({
      'id': 'x', 'name': 'X', 'transport': 'http', 'enabled': true,
      'status': {'state': 'connected', 'guard': {'breaker': 'open', 'consecutive_failures': 5}},
    });
    expect(c.breaker, 'open');
  });

  test('a connector without status reads as disabled', () {
    final c = ConnectorInfo.fromJson({'id': 'x', 'name': 'X', 'transport': 'stdio'});
    expect(c.state, 'disabled');
    expect(c.enabled, isFalse);
    expect(c.tools, isEmpty);
  });

  test('a browser step carries its screenshot', () {
    final e = RunEvent({'type': 'browser_step', 'label': 'https://example.com/', 'text': 'Example', 'image': 'data:image/jpeg;base64,AAAA', 'status': 'ok'});
    expect(e.image, startsWith('data:image/jpeg;base64,'));
    expect(e.label, 'https://example.com/');
  });
}
