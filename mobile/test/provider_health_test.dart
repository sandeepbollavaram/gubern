import 'package:flutter_test/flutter_test.dart';
import 'package:gubern_mobile/src/api.dart';

void main() {
  test('paused AI providers are read from /api/ai/cost', () {
    final c = CostInfo.fromJson({
      'provider': 'claude',
      'total_usd': 0.4,
      'providers': [
        {'name': 'claude', 'breaker': 'open', 'consecutive_failures': 5, 'open_until': '2026-11-09T12:00:30Z', 'last_error': 'status 503'},
        {'name': 'ollama', 'host': 'gpu-a:11434', 'breaker': 'closed', 'consecutive_failures': 0},
      ],
    });
    expect(c.providers.length, 2);
    expect(c.paused.map((p) => p.name), ['claude']);
    expect(c.paused.first.failures, 5);
    expect(c.providers[1].host, 'gpu-a:11434');
  });

  test('an older server without providers reads as none paused', () {
    final c = CostInfo.fromJson({'provider': 'openai', 'total_usd': 0});
    expect(c.providers, isEmpty);
    expect(c.paused, isEmpty);
  });
}
