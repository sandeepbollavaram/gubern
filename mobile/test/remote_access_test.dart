import 'dart:convert';
import 'dart:io';

import 'package:flutter_test/flutter_test.dart';
import 'package:gubern_mobile/src/api.dart';
import 'package:gubern_mobile/src/credential_store.dart';
import 'package:gubern_mobile/src/pairing_link.dart';

void main() {
  final fp = 'ab' * 32;

  // R10: a pairing link names the server's other addresses (a=).
  test('a pinned link carries https alternates; anything else is dropped', () {
    final link = PairingLink.parse(
      'gubern://pair?v=1&u=${Uri.encodeComponent('https://192.168.1.20:9443')}&c=ABCD-EFGH-JKLM&fp=$fp'
      '&a=${Uri.encodeComponent('https://pc.tail1234.ts.net:9443')}'
      '&a=${Uri.encodeComponent('http://100.101.102.103:9443')}'
      '&a=${Uri.encodeComponent('https://192.168.1.20:9443')}',
    );
    expect(link.alternates.map((u) => u.toString()), ['https://pc.tail1234.ts.net:9443']);
    final unpinned = PairingLink.parse('gubern://pair?v=1&u=${Uri.encodeComponent('http://127.0.0.1:9090')}&c=ABCD-EFGH-JKLM&a=${Uri.encodeComponent('https://x:1')}');
    expect(unpinned.alternates, isEmpty);
  });

  test('credentials keep their alternates through a save and reload', () async {
    final store = CredentialStore(MemoryStore());
    final c = Credentials(server: Uri.parse('https://192.168.1.20:9443'), deviceId: 'd', secret: 's', fingerprint: fp, alternates: [Uri.parse('https://pc.tail1234.ts.net:9443')]);
    await store.save(c);
    final back = (await store.load())!;
    expect(back.alternates.single.host, 'pc.tail1234.ts.net');
    final moved = back.movedTo(back.alternates.single);
    expect(moved.server.host, 'pc.tail1234.ts.net');
    expect(moved.alternates.single.host, '192.168.1.20');
  });

  // Away from home: the first address refuses, the alternate answers, and
  // the phone keeps using the one that works.
  test('fails over to an alternate address and remembers it', () async {
    final server = await HttpServer.bind(InternetAddress.loopbackIPv4, 0);
    server.listen((req) {
      req.response
        ..headers.contentType = ContentType.json
        ..write(jsonEncode({'version': '1.0.0', 'machine': {'name': 'pc'}}));
      unawaited(req.response.close());
    });
    // A port nothing listens on: bind, note it, close.
    final dead = await ServerSocket.bind(InternetAddress.loopbackIPv4, 0);
    final deadPort = dead.port;
    await dead.close();

    final store = CredentialStore(MemoryStore());
    final c = Credentials(
      server: Uri.parse('http://127.0.0.1:$deadPort'),
      deviceId: 'd',
      secret: 's',
      alternates: [Uri.parse('http://127.0.0.1:${server.port}')],
    );
    final api = GubernApi(c, store, client: HttpClient());
    final s = await api.status();
    expect(s.version, '1.0.0');
    expect(api.creds!.server.port, server.port, reason: 'the alternate that answered becomes the server');
    expect(api.creds!.alternates.single.port, deadPort);
    await Future<void>.delayed(const Duration(milliseconds: 50));
    expect((await store.load())!.server.port, server.port, reason: 'and it is remembered');
    await server.close(force: true);
  });
}

void unawaited(Future<void> f) {}
