import 'dart:async';

import 'package:flutter/foundation.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:lucide_icons_flutter/lucide_icons.dart';
import 'package:mobile_scanner/mobile_scanner.dart';

import '../api.dart';
import '../credential_store.dart';
import '../lock.dart';
import '../pairing_link.dart';
import '../stepup.dart';
import '../ui/brand.dart';
import '../ui/kit.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';
import 'onboarding.dart';

/// Pairing (Figma "Pairing A–F"): connect by scanning the dashboard's QR
/// code or entering its link, see what you paired with, then how approvals
/// are protected.
class PairScreen extends StatefulWidget {
  const PairScreen({super.key, required this.store, required this.deviceKey, required this.onPaired});
  final CredentialStore store;
  final DeviceKey deviceKey;
  final void Function(GubernApi) onPaired;

  @override
  State<PairScreen> createState() => _PairScreenState();
}

class _PairScreenState extends State<PairScreen> {
  bool _busy = false;
  String? _error;

  Future<void> _pair(String raw, String label) async {
    setState(() => _error = null);
    PairingLink link;
    try {
      link = PairingLink.parse(raw);
    } on FormatException catch (e) {
      setState(() => _error = e.message);
      return;
    }
    if (link.insecure && !(await _confirmInsecure(link))) return;
    setState(() => _busy = true);
    try {
      final creds = await GubernApi.pair(link, widget.deviceKey, widget.store, label: label.trim().isEmpty ? 'My phone' : label.trim());
      HapticFeedback.mediumImpact();
      final api = GubernApi(creds, widget.store);
      if (!mounted) return;
      await _paired(api, label.trim().isEmpty ? 'My phone' : label.trim());
    } catch (e) {
      setState(() => _error = _friendly(e));
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  /// D: who and what this phone is now paired with; then F: how approvals
  /// are protected.
  Future<void> _paired(GubernApi api, String label) async {
    final results = await Future.wait<Object?>([
      api.status().then<Object?>((v) => v).catchError((_) => null),
      api.me().then<Object?>((v) => v).catchError((_) => null),
    ]);
    if (!mounted) return;
    await showModalBottomSheet<void>(
      context: context,
      isDismissible: false,
      enableDrag: false,
      builder: (_) => _PairedSheet(host: api.creds?.server.host ?? '', status: results[0] as StatusInfo?, me: results[1] as Me?, phone: label),
    );
    if (!mounted) return;
    await Navigator.push(context, MaterialPageRoute(builder: (_) => const ApprovalSecurityScreen()));
    widget.onPaired(api);
  }

  String _friendly(Object e) {
    final s = e.toString();
    if (s.contains('invalid, used or expired')) return 'That code is invalid, already used, or expired. Create a new one in the dashboard.';
    if (s.contains('Connection refused') || s.contains('SocketException')) {
      return "Can't reach the Gubern server. Check that the phone and the server are on the same network.";
    }
    if (s.contains('Handshake')) return "The server's certificate doesn't match the code. Pairing was stopped to protect you.";
    return 'Pairing failed: $s';
  }

  Future<bool> _confirmInsecure(PairingLink link) async {
    final ok = await showModalBottomSheet<bool>(
      context: context,
      builder: (c) {
        final g = c.g;
        return SafeArea(
          child: Padding(
            padding: const EdgeInsets.fromLTRB(16, 0, 16, 16),
            child: Column(
              mainAxisSize: MainAxisSize.min,
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                Pill(label: 'Not encrypted', color: g.warn, textColor: g.warnText, icon: LucideIcons.lockOpen, large: true),
                const SizedBox(height: 16),
                Text('Unencrypted connection', style: Type.title2.copyWith(color: g.text)),
                const SizedBox(height: 8),
                Text(
                  "${link.server.host} doesn't use https, so this phone's traffic to it isn't encrypted. Pair only on a network you trust, such as your home Wi-Fi or a private VPN.",
                  style: Type.body.copyWith(color: g.secondary),
                ),
                const SizedBox(height: 24),
                // The safe choice is the prominent one.
                FilledButton(onPressed: () => Navigator.pop(c, false), child: const Text('Cancel')),
                const SizedBox(height: 8),
                OutlinedButton.icon(
                  style: OutlinedButton.styleFrom(foregroundColor: g.warnText, side: BorderSide(color: g.warn.withValues(alpha: .5))),
                  onPressed: () => Navigator.pop(c, true),
                  icon: const Icon(LucideIcons.lockOpen, size: 18),
                  label: const Text('Pair anyway'),
                ),
              ],
            ),
          ),
        );
      },
    );
    return ok == true;
  }

  Future<void> _scan() async {
    final raw = await Navigator.push<Object>(context, MaterialPageRoute(builder: (_) => const ScannerScreen()));
    if (!mounted) return;
    if (raw == ScannerScreen.enterLink) return _enterLink();
    if (raw is String) await _pair(raw, 'My phone');
  }

  Future<void> _enterLink() async {
    final result = await Navigator.push<(String, String)>(context, MaterialPageRoute(builder: (_) => const LinkEntryScreen()));
    if (result != null && mounted) await _pair(result.$1, result.$2);
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final bottom = MediaQuery.paddingOf(context).bottom;
    return Scaffold(
      body: Ambient(
        child: SafeArea(
          bottom: false,
          child: CustomScrollView(
            slivers: [
              SliverPadding(
                padding: const EdgeInsets.symmetric(horizontal: 16),
                sliver: SliverFillRemaining(
                  hasScrollBody: false,
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.start,
                    children: [
                      const BrandHeader(),
                      const SizedBox(height: 48),
                      FadeSlideIn(child: Text('Connect to your Gubern', style: Type.title2.copyWith(color: g.text))),
                      const SizedBox(height: 12),
                      FadeSlideIn(
                        delay: const Duration(milliseconds: 60),
                        child: Text(
                          'Pair this phone with your server to approve agent actions from anywhere. The phone talks only to your server.',
                          style: Type.body.copyWith(color: g.secondary),
                        ),
                      ),
                      const SizedBox(height: 24),
                      FadeSlideIn(
                        delay: const Duration(milliseconds: 120),
                        child: _Option(
                          icon: LucideIcons.qrCode,
                          title: 'Scan a QR code',
                          body: 'In the dashboard: Settings → Devices → Pair a phone',
                          onTap: _busy ? null : _scan,
                        ),
                      ),
                      const SizedBox(height: 12),
                      FadeSlideIn(
                        delay: const Duration(milliseconds: 160),
                        child: _Option(
                          icon: LucideIcons.link,
                          title: 'Enter the pairing link',
                          body: 'The link under the code; it works once, for 10 minutes',
                          onTap: _busy ? null : _enterLink,
                        ),
                      ),
                      AnimatedSize(
                        duration: Motion.base,
                        curve: Motion.curve,
                        child: _busy
                            ? Padding(
                                padding: const EdgeInsets.only(top: 24),
                                child: Row(
                                  children: [
                                    const SizedBox.square(dimension: 18, child: CircularProgressIndicator(strokeWidth: 2)),
                                    const SizedBox(width: 12),
                                    Text('Pairing…', style: Type.callout.copyWith(color: g.secondary)),
                                  ],
                                ),
                              )
                            : _error == null
                            ? const SizedBox(width: double.infinity)
                            : Padding(padding: const EdgeInsets.only(top: 24), child: FadeSlideIn(child: Notice(text: _error!, color: g.critical, icon: LucideIcons.circleAlert))),
                      ),
                      const Spacer(),
                      const SizedBox(height: 24),
                      MixedText(
                        "Don't have a Gubern server yet? See `gubern setup` on your computer.",
                        style: Type.captionStrong.copyWith(color: g.muted),
                        codeDelta: 0,
                      ),
                      SizedBox(height: bottom > 0 ? bottom + 16 : 24),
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
}

class _Option extends StatelessWidget {
  const _Option({required this.icon, required this.title, required this.body, required this.onTap});
  final IconData icon;
  final String title, body;
  final VoidCallback? onTap;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Semantics(
      button: true,
      child: Pressable(
        onTap: onTap,
        child: Container(
          padding: const EdgeInsets.all(16),
          decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.lg), border: Border.all(color: g.border)),
          child: Row(
            children: [
              IconTile(icon, color: g.brandText, alpha: .14),
              const SizedBox(width: 16),
              Expanded(
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.start,
                  children: [
                    Text(title, style: Type.bodyStrong.copyWith(color: g.text)),
                    const SizedBox(height: 2),
                    Text(body, style: Type.captionStrong.copyWith(color: g.muted)),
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

/// C: paste the pairing link (the dashboard shows it under the QR code). A
/// link, not a short code: it carries the server and its certificate
/// fingerprint, so the phone pins the server it pairs with.
class LinkEntryScreen extends StatefulWidget {
  const LinkEntryScreen({super.key});
  @override
  State<LinkEntryScreen> createState() => _LinkEntryScreenState();
}

class _LinkEntryScreenState extends State<LinkEntryScreen> {
  final _link = TextEditingController();
  final _name = TextEditingController(text: 'My phone');

  @override
  void initState() {
    super.initState();
    _link.addListener(() => setState(() {}));
  }

  @override
  void dispose() {
    _link.dispose();
    _name.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final media = MediaQuery.of(context);
    return Scaffold(
      body: Ambient(
        child: SafeArea(
          bottom: false,
          child: Column(
            children: [
              const NavHeader(title: '', back: 'Connect'),
              Expanded(
                child: ListView(
                  padding: const EdgeInsets.fromLTRB(16, 48, 16, 16),
                  children: [
                    Text('Enter the pairing link', style: Type.title2.copyWith(color: g.text)),
                    const SizedBox(height: 8),
                    Text('From Settings → Devices → Pair a phone', style: Type.captionStrong.copyWith(color: g.muted)),
                    const SizedBox(height: 40),
                    TextField(
                      controller: _link,
                      autofocus: true,
                      autocorrect: false,
                      enableSuggestions: false,
                      minLines: 2,
                      maxLines: 4,
                      style: Type.code.copyWith(color: g.text),
                      decoration: InputDecoration(
                        hintText: 'gubern://pair?…',
                        hintStyle: Type.code.copyWith(color: g.muted),
                        suffixIcon: IconButton(
                          tooltip: 'Paste',
                          icon: Icon(LucideIcons.clipboardPaste, size: 20, color: g.secondary),
                          onPressed: () async {
                            final d = await Clipboard.getData('text/plain');
                            if (d?.text != null) _link.text = d!.text!.trim();
                          },
                        ),
                      ),
                    ),
                    const SizedBox(height: 12),
                    TextField(
                      controller: _name,
                      style: Type.body.copyWith(color: g.text),
                      decoration: InputDecoration(labelText: 'Name for this phone', prefixIcon: Icon(LucideIcons.smartphone, size: 20, color: g.secondary)),
                    ),
                    const SizedBox(height: 16),
                    Text(
                      'The link includes your server and its certificate fingerprint, so this phone only ever talks to that server.',
                      style: Type.caption.copyWith(fontWeight: FontWeight.w400, color: g.muted),
                    ),
                  ],
                ),
              ),
              Padding(
                padding: EdgeInsets.fromLTRB(16, 8, 16, media.viewInsets.bottom > 0 ? 12 : (media.padding.bottom > 0 ? media.padding.bottom + 8 : 24)),
                child: FilledButton(
                  onPressed: _link.text.trim().isEmpty ? null : () => Navigator.pop(context, (_link.text.trim(), _name.text)),
                  child: const Text('Pair this phone'),
                ),
              ),
            ],
          ),
        ),
      ),
    );
  }
}

/// B: the camera, framed, with corners that breathe; a glass card offers
/// the link instead.
class ScannerScreen extends StatefulWidget {
  const ScannerScreen({super.key});

  /// Returned when the person chose to enter the link instead.
  static const enterLink = #enterLink;

  @override
  State<ScannerScreen> createState() => _ScannerScreenState();
}

class _ScannerScreenState extends State<ScannerScreen> with SingleTickerProviderStateMixin {
  bool _done = false;
  late final AnimationController _c = AnimationController(vsync: this, duration: const Duration(milliseconds: 1600));

  @override
  void didChangeDependencies() {
    super.didChangeDependencies();
    if (!reducedMotion(context) && !_c.isAnimating) _c.repeat(reverse: true);
  }

  @override
  void dispose() {
    _c.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final bottom = MediaQuery.paddingOf(context).bottom;
    return Scaffold(
      body: Ambient(
        child: SafeArea(
          bottom: false,
          child: Column(
            children: [
              const NavHeader(title: '', back: 'Connect'),
              Expanded(
                child: Center(
                  child: Column(
                    mainAxisSize: MainAxisSize.min,
                    children: [
                      SizedBox.square(
                        dimension: 240,
                        child: Stack(
                          children: [
                            Positioned.fill(
                              child: ClipRRect(
                                borderRadius: BorderRadius.circular(Radii.tile),
                                child: ColoredBox(
                                  color: g.surface3,
                                  child: MobileScanner(
                                    errorBuilder: (context, error) => Center(
                                      child: Padding(
                                        padding: const EdgeInsets.all(16),
                                        child: Text("The camera isn't available. Enter the link instead.", textAlign: TextAlign.center, style: Type.callout.copyWith(color: g.secondary)),
                                      ),
                                    ),
                                    onDetect: (capture) {
                                      final v = capture.barcodes.firstOrNull?.rawValue;
                                      if (!_done && v != null && v.startsWith('gubern://')) {
                                        _done = true;
                                        HapticFeedback.lightImpact();
                                        Navigator.pop(context, v);
                                      }
                                    },
                                  ),
                                ),
                              ),
                            ),
                            Positioned.fill(
                              child: AnimatedBuilder(
                                animation: _c,
                                builder: (_, _) => Padding(
                                  padding: EdgeInsets.all(4 - 4 * Curves.easeInOut.transform(_c.value)),
                                  child: CustomPaint(painter: _CornersPainter(g.brand)),
                                ),
                              ),
                            ),
                          ],
                        ),
                      ),
                      const SizedBox(height: 24),
                      Text('Camera preview', style: Type.captionStrong.copyWith(color: g.muted)),
                    ],
                  ),
                ),
              ),
              Padding(
                padding: EdgeInsets.fromLTRB(16, 0, 16, bottom > 0 ? bottom + 24 : 24),
                child: Glass(
                  padding: const EdgeInsets.all(16),
                  child: Column(
                    crossAxisAlignment: CrossAxisAlignment.stretch,
                    children: [
                      Text('Point at the QR code in your Gubern dashboard.', style: Type.body.copyWith(color: g.text)),
                      const SizedBox(height: 12),
                      TextButton(
                        onPressed: () => Navigator.pop(context, ScannerScreen.enterLink),
                        child: Text('Enter the link instead', style: Type.bodyStrong.copyWith(color: g.brandText)),
                      ),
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
}

class _CornersPainter extends CustomPainter {
  _CornersPainter(this.color);
  final Color color;

  @override
  void paint(Canvas canvas, Size s) {
    final p = Paint()
      ..color = color
      ..style = PaintingStyle.stroke
      ..strokeWidth = 3
      ..strokeCap = StrokeCap.round;
    const l = 30.0, r = 16.0;
    final w = s.width, h = s.height;
    canvas
      ..drawPath(Path()..moveTo(0, l)..lineTo(0, r)..quadraticBezierTo(0, 0, r, 0)..lineTo(l, 0), p)
      ..drawPath(Path()..moveTo(w - l, 0)..lineTo(w - r, 0)..quadraticBezierTo(w, 0, w, r)..lineTo(w, l), p)
      ..drawPath(Path()..moveTo(w, h - l)..lineTo(w, h - r)..quadraticBezierTo(w, h, w - r, h)..lineTo(w - l, h), p)
      ..drawPath(Path()..moveTo(l, h)..lineTo(r, h)..quadraticBezierTo(0, h, 0, h - r)..lineTo(0, h - l), p);
  }

  @override
  bool shouldRepaint(_CornersPainter o) => o.color != color;
}

/// D: what this phone is now paired with.
class _PairedSheet extends StatelessWidget {
  const _PairedSheet({required this.host, required this.status, required this.me, required this.phone});
  final String host, phone;
  final StatusInfo? status;
  final Me? me;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final name = me?.name ?? '';
    return SafeArea(
      child: Padding(
        padding: const EdgeInsets.fromLTRB(16, 8, 16, 16),
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            Stack(
              clipBehavior: Clip.none,
              children: [
                const AnimatedGubernMark(size: 48),
                Positioned(
                  right: -6,
                  bottom: -4,
                  child: Container(
                    width: 20,
                    height: 20,
                    decoration: BoxDecoration(color: g.surface, shape: BoxShape.circle, border: Border.all(color: g.ok, width: 1.5)),
                    child: Icon(LucideIcons.check, size: 12, color: g.ok),
                  ),
                ),
              ],
            ),
            const SizedBox(height: 16),
            Text('Paired with\n$host', textAlign: TextAlign.center, style: Type.title2.copyWith(color: g.text)),
            const SizedBox(height: 24),
            ContextTable(labelWidth: 112, [
              if (status != null) ContextRow('Server version', status!.version, mono: true),
              if (name.isNotEmpty) ContextRow('Signed in as', name),
              ContextRow('This phone', phone),
            ]),
            const SizedBox(height: 24),
            FilledButton(onPressed: () => Navigator.pop(context), child: const Text('Continue')),
          ],
        ),
      ),
    );
  }
}

/// F: how approvals are protected. The key that signs approvals lives in
/// this phone's secure hardware and always asks for Face ID, a fingerprint
/// or the device PIN, so the switch is shown on and can't be turned off.
class ApprovalSecurityScreen extends StatelessWidget {
  const ApprovalSecurityScreen({super.key});

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final bottom = MediaQuery.paddingOf(context).bottom;
    return PopScope(
      canPop: false,
      child: Scaffold(
        body: Ambient(
          child: SafeArea(
            bottom: false,
            child: Padding(
              padding: const EdgeInsets.symmetric(horizontal: 16),
              child: Column(
                crossAxisAlignment: CrossAxisAlignment.start,
                children: [
                  const BrandHeader(),
                  const SizedBox(height: 64),
                  FadeSlideIn(child: Icon(defaultTargetPlatform == TargetPlatform.iOS ? LucideIcons.scanFace : LucideIcons.fingerprintPattern, size: 48, color: g.brandText)),
                  const SizedBox(height: 24),
                  FadeSlideIn(delay: const Duration(milliseconds: 60), child: Text('Protect approvals with your $unlockName', style: Type.title2.copyWith(color: g.text))),
                  const SizedBox(height: 12),
                  FadeSlideIn(
                    delay: const Duration(milliseconds: 100),
                    child: Text(
                      'Approving asks for your $unlockOrPin, so nobody else can approve from your phone.',
                      style: Type.body.copyWith(color: g.secondary),
                    ),
                  ),
                  const SizedBox(height: 24),
                  FadeSlideIn(delay: const Duration(milliseconds: 140), child: const RequireBiometricsRow()),
                  const Spacer(),
                  FilledButton(onPressed: () => Navigator.pop(context), child: const Text('Finish setup')),
                  SizedBox(height: bottom > 0 ? bottom + 8 : 24),
                ],
              ),
            ),
          ),
        ),
      ),
    );
  }
}

/// "Require fingerprint (Face ID on iPhone) to approve", always on: every approval is signed by the
/// hardware key, which asks for biometrics or the PIN.
class RequireBiometricsRow extends StatelessWidget {
  const RequireBiometricsRow({super.key, this.card = true});
  final bool card;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final body = Column(
      crossAxisAlignment: CrossAxisAlignment.start,
      children: [
        SizedBox(
          height: 44,
          child: Row(
            children: [
              Expanded(child: Text('Require $unlockName to approve', style: (card ? Type.bodyStrong : Type.body).copyWith(color: g.text))),
              Tooltip(
                message: 'Always on: the signing key asks for it',
                child: Semantics(label: 'Require $unlockName to approve, always on', child: const ExcludeSemantics(child: Switch(value: true, onChanged: null))),
              ),
            ],
          ),
        ),
        const SizedBox(height: 4),
        Text('Every approval needs it; the key that signs lives in this phone\'s secure hardware.', style: Type.captionStrong.copyWith(color: g.muted)),
      ],
    );
    if (!card) return body;
    return Container(
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(color: g.surface, borderRadius: BorderRadius.circular(Radii.lg), border: Border.all(color: g.border)),
      child: body,
    );
  }
}
