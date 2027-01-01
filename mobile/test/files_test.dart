import 'package:flutter_test/flutter_test.dart';
import 'package:gubern_mobile/src/api.dart';
import 'package:gubern_mobile/src/screens/files.dart';

void main() {
  // D-FILES1: the phone walks the computer's folders in the computer's style.
  test('parent and join on Windows paths', () {
    expect(parentPath(r'C:\Users\demo\Documents'), r'C:\Users\demo');
    expect(parentPath(r'C:\Users'), r'C:\');
    expect(parentPath(r'C:\'), r'C:\');
    expect(joinPath(r'C:\', 'Users'), r'C:\Users');
    expect(joinPath(r'C:\Users', 'demo'), r'C:\Users\demo');
  });

  test('parent and join on Unix paths', () {
    expect(parentPath('/home/demo/docs'), '/home/demo');
    expect(parentPath('/home'), '/');
    expect(joinPath('/', 'home'), '/home');
    expect(joinPath('/home', 'demo'), '/home/demo');
  });

  test('reads the files switch', () {
    final on = FilesAccess.fromJson({'available': true, 'mode': 'write', 'changed_via': 'dashboard'});
    expect(on.on, isTrue);
    expect(on.writable, isTrue);
    final ro = FilesAccess.fromJson({'available': true, 'mode': 'read'});
    expect(ro.on, isTrue);
    expect(ro.writable, isFalse);
    final old = FilesAccess.fromJson(const {});
    expect(old.available, isFalse);
    expect(old.on, isFalse);
  });

  test('reads a folder entry', () {
    final e = FileEntry.fromJson({'name': 'plan.md', 'path': r'C:\plan.md', 'dir': false, 'size': 12, 'modified': '2026-11-14T06:00:00Z', 'protected': false});
    expect(e.name, 'plan.md');
    expect(e.size, 12);
    expect(e.modified, isNotNull);
    expect(e.dir, isFalse);
  });
}
