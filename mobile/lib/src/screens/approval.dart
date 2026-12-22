import 'dart:async';
import 'dart:io';

import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:lucide_icons_flutter/lucide_icons.dart';

import '../api.dart';
import '../lock.dart';
import '../stepup.dart';
import '../ui/celebrate.dart';
import '../ui/kit.dart';
import '../ui/theme.dart';
import '../ui/widgets.dart';

/// How a review ended (or why it can't be decided here).
enum _Outcome { pending, approved, rejected, expired, offline, elsewhere, failed }

/// One approval in full (Figma "Review action"): what runs, where, the
/// action hash and the deadline, with a glass decision bar. Approving signs
/// a fresh server challenge with the hardware key (Face ID, fingerprint or
/// PIN). High and critical risk need a slide, so a stray tap can never
/// approve.
class ApprovalDetailScreen extends StatefulWidget {
  const ApprovalDetailScreen({super.key, required this.api, required this.deviceKey, required this.approval, this.back = 'Inbox', this.review = false, this.onDecided});
  final GubernApi api;
  final DeviceKey deviceKey;
  final ApprovalView approval;
  final String back;

  /// This is the Review screen (R15), pushed from the summary: every detail,
  /// with the same decision bar and rules.
  final bool review;

  /// Called when the approval is decided on this screen, so the summary
  /// behind a Review screen shows the same result.
  final void Function(ApprovalView done, String reason)? onDecided;

  @override
  State<ApprovalDetailScreen> createState() => _ApprovalDetailScreenState();
}

class _ApprovalDetailScreenState extends State<ApprovalDetailScreen> {
  late ApprovalView _a = widget.approval;
  bool _busy = false;
  bool _why = true; // shown by default: a person approves only what they can see (doc 38 §13.20 I3)

  /// Review has been opened (R15): for an approval that needs it, the
  /// details stay folded and nothing can approve until then.
  bool _reviewOpened = false;
  bool get _reviewGated => _a.needsReview && !_reviewOpened && !widget.review;

  /// An approval that needs Review keeps its details there; the others show
  /// them under the summary.
  bool get _detailsInReview => _a.needsReview && !widget.review;

  /// Confirmations that were cancelled or failed: the slider shakes back.
  int _fails = 0;
  _Outcome _outcome = _Outcome.pending;
  String _message = '';

  /// The approval just went through on this phone: the burst plays once.
  bool _celebrate = false;
  Timer? _expiry;

  @override
  void initState() {
    super.initState();
    _outcome = _a.expiresAt.isBefore(DateTime.now()) ? _Outcome.expired : _Outcome.pending;
    unawaited(_refresh());
    final left = _a.expiresAt.difference(DateTime.now());
    if (!left.isNegative) {
      _expiry = Timer(left, () {
        if (mounted && _outcome == _Outcome.pending) setState(() => _outcome = _Outcome.expired);
      });
    }
  }

  @override
  void dispose() {
    _expiry?.cancel();
    super.dispose();
  }

  /// Re-reads the approval: someone may have decided it elsewhere, or the
  /// server may be unreachable.
  Future<void> _refresh() async {
    try {
      final fresh = await widget.api.approval(_a.id);
      if (!mounted) return;
      setState(() {
        _a = fresh;
        if (fresh.status != 'pending' && _outcome == _Outcome.pending) _outcome = _Outcome.elsewhere;
      });
    } on SocketException {
      if (mounted && _outcome == _Outcome.pending) setState(() => _outcome = _Outcome.offline);
    } catch (_) {}
  }

  Future<void> _decide(bool approve, {String reason = ''}) async {
    setState(() => _busy = true);
    try {
      final done = approve ? await widget.api.approve(_a, widget.deviceKey) : await widget.api.reject(_a, reason: reason);
      // An approval gets the burst (it plays its own haptics); a rejection
      // a single tap.
      if (done.status != 'approved') HapticFeedback.mediumImpact();
      widget.onDecided?.call(done, reason);
      if (!mounted) return;
      setState(() {
        _a = done;
        _outcome = done.status == 'approved' ? _Outcome.approved : _Outcome.rejected;
        _celebrate = done.status == 'approved';
        _message = reason;
      });
    } on SocketException {
      HapticFeedback.heavyImpact();
      setState(() => _outcome = _Outcome.offline);
    } on ApiException catch (e) {
      HapticFeedback.heavyImpact();
      setState(() {
        switch (e.reason) {
          case 'not-pending':
            _outcome = _Outcome.elsewhere;
            unawaited(_refresh());
          case 'expired':
            _outcome = _Outcome.expired;
          default:
            _outcome = _Outcome.failed;
            _message = e.reason == 'action-mismatch' ? 'The action changed since you opened it. Go back and review it again.' : e.message;
        }
      });
    } catch (e) {
      final cancelled = e.toString().contains('cancelled');
      setState(() {
        _fails++;
        _outcome = cancelled ? _Outcome.pending : _Outcome.failed;
        _message = '$e';
      });
      if (cancelled && mounted) {
        ScaffoldMessenger.of(context).showSnackBar(const SnackBar(content: Text('Cancelled. Nothing was decided.')));
      }
    } finally {
      if (mounted) setState(() => _busy = false);
    }
  }

  Future<void> _rejectWithReason() async {
    final reason = await showModalBottomSheet<String>(
      context: context,
      isScrollControlled: true,
      builder: (_) => const _RejectSheet(),
    );
    if (reason != null) await _decide(false, reason: reason);
  }

  /// Pushes the Review screen. Opening it is what lifts the gate; a decision
  /// made there is shown here too, and anything else is re-read.
  Future<void> _openReview() async {
    setState(() => _reviewOpened = true);
    await Navigator.push<void>(
      context,
      _reviewRoute(
        ApprovalDetailScreen(
          api: widget.api,
          deviceKey: widget.deviceKey,
          approval: _a,
          back: 'Summary',
          review: true,
          onDecided: (done, reason) {
            widget.onDecided?.call(done, reason);
            if (!mounted) return;
            setState(() {
              _a = done;
              _outcome = done.status == 'approved' ? _Outcome.approved : _Outcome.rejected;
              _message = reason;
            });
          },
        ),
        reducedMotion(context),
      ),
    );
    if (mounted && _outcome == _Outcome.pending) await _refresh();
  }

  void _more() {
    final g = context.g;
    showModalBottomSheet<void>(
      context: context,
      builder: (context) => SafeArea(
        child: Column(
          mainAxisSize: MainAxisSize.min,
          children: [
            ListTile(
              leading: Icon(LucideIcons.hash, color: g.secondary, size: 20),
              title: Text('Copy action hash', style: Type.body.copyWith(color: g.text)),
              onTap: () {
                Clipboard.setData(ClipboardData(text: _a.actionHash));
                Navigator.pop(context);
              },
            ),
            if (_a.command != null)
              ListTile(
                leading: Icon(LucideIcons.copy, color: g.secondary, size: 20),
                title: Text('Copy command', style: Type.body.copyWith(color: g.text)),
                onTap: () {
                  Clipboard.setData(ClipboardData(text: _a.command!));
                  Navigator.pop(context);
                },
              ),
            const SizedBox(height: 8),
          ],
        ),
      ),
    );
  }

  String _clock(DateTime t) {
    final h = t.hour % 12 == 0 ? 12 : t.hour % 12;
    return '$h:${t.minute.toString().padLeft(2, '0')} ${t.hour < 12 ? 'AM' : 'PM'}';
  }

  @override
  Widget build(BuildContext context) {
    final a = _a;
    final g = context.g;
    final rc = g.risk(a.risk);
    final left = a.expiresAt.difference(DateTime.now());
    final total = a.createdAt == null ? null : a.expiresAt.difference(a.createdAt!);
    final mins = ((total ?? left).inSeconds / 60).ceil();
    final bottom = MediaQuery.paddingOf(context).bottom;
    return Scaffold(
      body: Ambient(
        child: Stack(
          children: [
            SafeArea(
              bottom: false,
              child: Column(
                children: [
                  NavHeader(
                    title: widget.review ? 'Review' : 'Review action',
                    back: widget.back,
                    trailing: SizedBox.square(
                      dimension: 44,
                      child: IconButton(tooltip: 'More actions', onPressed: _more, icon: Icon(LucideIcons.ellipsis, size: 24, color: g.secondary)),
                    ),
                  ),
                  Expanded(
                    child: ListView(
                      padding: EdgeInsets.fromLTRB(16, 12, 16, 220 + bottom),
                      children: [
                        if (widget.review)
                          Row(children: [RiskBadge(a.risk), const Spacer(), if (_outcome == _Outcome.pending) Countdown(a.expiresAt, ring: rc, total: total)])
                        else
                          _Summary(a: a, outcome: _outcome, decidedAt: a.decidedAt == null ? null : _clock(a.decidedAt!), total: total),
                        const SizedBox(height: 24),
                        FadeSlideIn(
                          delay: const Duration(milliseconds: 60),
                          offset: 12,
                          child: Column(
                            crossAxisAlignment: CrossAxisAlignment.stretch,
                            children: [
                        if (_detailsInReview) ...[
                          if (_reviewGated) ...[
                            Notice(
                              text: 'Open Review before deciding: ${[
                                if (a.reviewRequired.contains('changes-several-files')) 'it changes more than one file',
                                if (a.reviewRequired.contains('asks-for-grant')) 'it asks for a grant',
                                if ((a.command?.length ?? 0) > ApprovalView.summaryTargetChars) 'the command is longer than the summary shows',
                              ].join(', ')}.',
                              color: g.warn,
                              icon: LucideIcons.shieldAlert,
                            ),
                            const SizedBox(height: 12),
                          ],
                          OutlinedButton(
                            key: const ValueKey('open-review'),
                            onPressed: () => unawaited(_openReview()),
                            child: const Text('Review details ›'),
                          ),
                        ] else ...[
                        if (a.consequences.isNotEmpty) ...[
                          const SectionLabel('What it will do'),
                          for (final c in a.consequences)
                            Padding(
                              padding: const EdgeInsets.only(bottom: 6),
                              child: Text('• ${c.sentence}', style: Type.callout.copyWith(color: c.severe ? g.critical : g.secondary)),
                            ),
                          const SizedBox(height: 18),
                        ],
                        const SectionLabel('What will run'),
                        if (a.command == null && a.preview == null)
                          Notice(text: 'This request came with no details. Reject it unless you expected it.', color: g.warn, icon: LucideIcons.circleHelp)
                        else ...[
                          if (a.command != null) CodeBlock(a.command!, prompt: true),
                          if (a.command != null && a.preview != null) const SizedBox(height: 10),
                          if (a.preview != null) CodeBlock(a.preview!, maxLines: 14),
                        ],
                        if (a.humanRequired) ...[
                          const SizedBox(height: 10),
                          Notice(
                            text: "Asked because the run read content from outside (a web page or a connector), which may try to steer the agent. Only a person can decide this; auto-approve doesn't apply.",
                            color: g.warn,
                            icon: LucideIcons.shieldAlert,
                          ),
                        ],
                        const SizedBox(height: 24),
                        const SectionLabel('Where'),
                        ContextTable([
                          ContextRow('Session', a.sessionId, mono: true),
                          if (a.workspace != null && a.workspace!.isNotEmpty) ContextRow('Workspace', a.workspace!, mono: true),
                          ContextRow('Tool', a.tool, mono: true),
                          ContextRow('Expires', "If nobody decides in $mins min, it's rejected"),
                          ContextRow(
                            'Action hash',
                            '${a.fingerprint}…',
                            mono: true,
                            color: g.muted,
                            trailing: GestureDetector(
                              onTap: () => showDialog<void>(
                                context: context,
                                builder: (context) => AlertDialog(
                                  title: Text('Action hash', style: Type.headline.copyWith(color: g.text)),
                                  content: Text(
                                    'A fingerprint of this exact action. The dashboard and the chat show the same hash; if it differs, reject.',
                                    style: Type.callout.copyWith(color: g.secondary),
                                  ),
                                  actions: [TextButton(onPressed: () => Navigator.pop(context), child: const Text('OK'))],
                                ),
                              ),
                              child: Padding(padding: const EdgeInsets.only(left: 6, top: 1), child: Icon(LucideIcons.info, size: 16, color: g.muted)),
                            ),
                          ),
                        ]),
                        const SizedBox(height: 24),
                        Semantics(
                          button: true,
                          expanded: _why,
                          child: GestureDetector(
                            behavior: HitTestBehavior.opaque,
                            onTap: () => setState(() => _why = !_why),
                            child: SizedBox(
                              height: 44,
                              child: Row(
                                children: [
                                  Expanded(child: Text('WHY THE AGENT ASKED', style: Type.overline.copyWith(color: g.muted))),
                                  AnimatedRotation(turns: _why ? .5 : 0, duration: Motion.base, child: Icon(LucideIcons.chevronDown, size: 20, color: g.muted)),
                                ],
                              ),
                            ),
                          ),
                        ),
                        AnimatedSize(
                          duration: Motion.base,
                          curve: Motion.curve,
                          child: _why
                              ? Padding(
                                  padding: const EdgeInsets.only(bottom: 16),
                                  child: Text(
                                    a.description.isEmpty
                                        ? 'The agent wants to use ${a.tool}, which this server rates ${riskLabel(a.risk).toLowerCase()}, so it needs a person to decide.'
                                        : '${a.description}. ${a.tool} is rated ${riskLabel(a.risk).toLowerCase()} here, so it needs a person to decide.',
                                    style: Type.callout.copyWith(color: g.secondary),
                                  ),
                                )
                              : const SizedBox(width: double.infinity),
                        ),
                        Text('What happens next', style: Type.caption.copyWith(color: g.muted)),
                        const SizedBox(height: 6),
                        Text(
                          'If you approve, the agent runs this once and continues. If you reject, it stops and tells the chat why.',
                          style: Type.caption.copyWith(color: g.muted),
                        ),
                        ],
                            ],
                          ),
                        ),
                      ],
                    ),
                  ),
                ],
              ),
            ),
            Positioned(
              left: 12,
              right: 12,
              bottom: bottom > 0 ? bottom + 8 : 12,
              child: RiseIn(
                delay: const Duration(milliseconds: 80),
                child: Glass(
                  decision: true,
                  edge: _outcome == _Outcome.pending ? rc.withValues(alpha: .35) : null,
                  padding: const EdgeInsets.all(12),
                  child: AnimatedSize(
                    duration: Motion.settle.duration,
                    curve: Motion.settle,
                    alignment: Alignment.bottomCenter,
                    child: AnimatedSwitcher(duration: Motion.base, switchInCurve: Motion.out, switchOutCurve: Motion.leave, child: _bar(context, rc)),
                  ),
                ),
              ),
            ),
            if (_celebrate)
              Positioned.fill(
                child: ApprovalBurst(
                  color: g.ok,
                  accents: [g.brand, g.ai],
                  onDone: () {
                    if (mounted) setState(() => _celebrate = false);
                  },
                ),
              ),
          ],
        ),
      ),
    );
  }

  Widget _bar(BuildContext context, Color rc) {
    final g = context.g;
    final a = _a;
    Widget done() => OutlinedButton(onPressed: () => Navigator.pop(context, true), child: const Text('Done'));
    switch (_outcome) {
      case _Outcome.approved:
        return Column(
          key: const ValueKey('approved'),
          mainAxisSize: MainAxisSize.min,
          children: [
            _OutcomeCard(
              color: g.ok,
              icon: LucideIcons.circleCheck,
              drawCheck: true,
              title: 'Approved',
              body: 'Signed by this phone and recorded as you. The agent is continuing.',
            ),
            const SizedBox(height: 8),
            done(),
          ],
        );
      case _Outcome.rejected:
        return Column(
          key: const ValueKey('rejected'),
          mainAxisSize: MainAxisSize.min,
          children: [
            _OutcomeCard(
              color: g.secondary,
              neutral: true,
              icon: LucideIcons.circleX,
              body: _message.isEmpty ? 'Rejected. Nothing was run; the agent was told no.' : "Rejected. The agent was told: '$_message'.",
            ),
            const SizedBox(height: 8),
            done(),
          ],
        );
      case _Outcome.expired:
        final total = a.createdAt == null ? null : a.expiresAt.difference(a.createdAt!).inMinutes;
        return _OutcomeCard(
          key: const ValueKey('expired'),
          color: g.warn,
          textColor: g.warnText,
          icon: LucideIcons.clock,
          body: total == null ? 'Expired. Nobody decided in time, so it did not run.' : 'Expired. Nobody decided in $total minutes, so it did not run.',
        );
      case _Outcome.elsewhere:
        final who = (a.decidedBy ?? '').isEmpty ? 'someone' : a.decidedBy!;
        final via = switch (a.decidedVia) {
          'dashboard' => ' in the dashboard',
          'mobile' => ' on a phone',
          'tui' => ' in the terminal',
          'system' => ' by the server',
          _ => '',
        };
        final verb = a.status == 'approved' ? 'Approved' : (a.status == 'expired' ? 'Expired' : 'Rejected');
        return Container(
          key: const ValueKey('elsewhere'),
          padding: const EdgeInsets.all(4),
          child: Row(
            children: [
              Container(
                width: 32,
                height: 32,
                alignment: Alignment.center,
                decoration: BoxDecoration(color: g.surface3, shape: BoxShape.circle),
                child: Text(who.characters.first.toUpperCase(), style: Type.bodyStrong.copyWith(color: g.text)),
              ),
              const SizedBox(width: 12),
              Expanded(
                child: Text(
                  a.status == 'expired'
                      ? 'Expired before anyone decided.'
                      : '$verb by $who$via${a.decidedAt == null ? '' : ' · ${_clock(a.decidedAt!)}'}',
                  style: Type.body.copyWith(color: g.text),
                ),
              ),
            ],
          ),
        );
      case _Outcome.failed:
        return Column(
          key: const ValueKey('failed'),
          mainAxisSize: MainAxisSize.min,
          children: [
            _OutcomeCard(color: g.warn, textColor: g.warnText, icon: LucideIcons.circleAlert, title: 'Not decided', body: _message),
            const SizedBox(height: 8),
            OutlinedButton(onPressed: () => setState(() => _outcome = _Outcome.pending), child: const Text('Try again')),
          ],
        );
      case _Outcome.offline:
      case _Outcome.pending:
        final offline = _outcome == _Outcome.offline;
        if (_busy && !a.highRisk) {
          return SizedBox(
            key: const ValueKey('busy'),
            height: 120,
            child: Center(
              child: Row(
                mainAxisSize: MainAxisSize.min,
                children: [
                  DotsPulse(color: g.brandText),
                  const SizedBox(width: 12),
                  Text('Waiting for your $unlockOrPin…', style: Type.callout.copyWith(color: g.secondary)),
                ],
              ),
            ),
          );
        }
        return Column(
          key: ValueKey('actions-$offline'),
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Opacity(
              opacity: offline ? .45 : 1,
              child: IgnorePointer(
                ignoring: offline,
                child: Column(
                  crossAxisAlignment: CrossAxisAlignment.stretch,
                  children: [
                    if (_reviewGated) ...[
                      FilledButton(
                        key: const ValueKey('approve-gated'),
                        onPressed: null,
                        style: FilledButton.styleFrom(minimumSize: const Size.fromHeight(48)),
                        child: const Text('Open Review to approve'),
                      ),
                      const SizedBox(height: 8),
                      OutlinedButton(onPressed: _busy ? null : _rejectWithReason, child: const Text('Reject')),
                    ] else if (a.highRisk) ...[
                      SlideToConfirm(label: 'Slide to approve', color: rc, enabled: !offline, locked: _busy, failures: _fails, onConfirmed: () => unawaited(_decide(true))),
                      const SizedBox(height: 8),
                      OutlinedButton(onPressed: _busy ? null : _rejectWithReason, child: const Text('Reject')),
                    ] else
                      Row(
                        children: [
                          Expanded(child: OutlinedButton(onPressed: _rejectWithReason, child: const Text('Reject'))),
                          const SizedBox(width: 8),
                          Expanded(
                            child: FilledButton.icon(
                              style: FilledButton.styleFrom(minimumSize: const Size.fromHeight(48), shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(Radii.md))),
                              onPressed: () => unawaited(_decide(true)),
                              icon: const Icon(LucideIcons.fingerprint, size: 20),
                              label: const Text('Approve'),
                            ),
                          ),
                        ],
                      ),
                  ],
                ),
              ),
            ),
            const SizedBox(height: 8),
            Text(
              offline
                  ? "You're offline. Decisions need your server."
                  : _busy
                  ? 'Waiting for your $unlockOrPin…'
                  : (a.highRisk ? 'High risk: slide, then confirm with your $unlockName.' : 'Approving asks for your $unlockOrPin.'),
              textAlign: TextAlign.center,
              style: Type.captionStrong.copyWith(color: g.muted),
            ),
            if (offline)
              TextButton(
                onPressed: () {
                  setState(() => _outcome = _Outcome.pending);
                  unawaited(_refresh());
                },
                child: const Text('Retry'),
              ),
          ],
        );
    }
  }
}

/// The push into Review: the glide spring, or a cross-fade under Reduce
/// Motion.
Route<void> _reviewRoute(Widget screen, bool reduced) => PageRouteBuilder<void>(
  transitionDuration: reduced ? Motion.base : Motion.glide.duration,
  reverseTransitionDuration: reduced ? Motion.base : Motion.glide.duration,
  pageBuilder: (_, _, _) => screen,
  transitionsBuilder: (_, animation, _, child) => reduced
      ? FadeTransition(opacity: animation, child: child)
      : SlideTransition(position: Tween(begin: const Offset(1, 0), end: Offset.zero).animate(CurvedAnimation(parent: animation, curve: Motion.glide)), child: child),
);

/// The summary card at the top: tinted by risk, the risk chip and time left
/// (or when it was decided), what it does, and the tool.
class _Summary extends StatelessWidget {
  const _Summary({required this.a, required this.outcome, required this.decidedAt, this.total});
  final Duration? total;
  final ApprovalView a;
  final _Outcome outcome;
  final String? decidedAt;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final rc = g.risk(a.risk);
    final cmd = a.command;
    final shown = cmd != null && cmd.length > ApprovalView.summaryTargetChars ? '${cmd.substring(0, ApprovalView.summaryTargetChars)}…' : cmd;
    final title = shown != null && shown.isNotEmpty ? 'run: `$shown`' : (a.description.isEmpty ? '`${a.tool}`' : a.description);
    final right = switch (outcome) {
      _Outcome.approved => Text('Approved ${decidedAt ?? ''}'.trim(), style: Type.codeSmall.copyWith(color: g.secondary)),
      _Outcome.rejected => Text('Rejected ${decidedAt ?? ''}'.trim(), style: Type.codeSmall.copyWith(color: g.secondary)),
      _Outcome.expired => Text('Expired', style: Type.codeSmall.copyWith(color: g.warnText)),
      _Outcome.elsewhere => Text(a.status == 'approved' ? 'Approved elsewhere' : 'Decided elsewhere', style: Type.codeSmall.copyWith(color: g.secondary)),
      _ => Countdown(a.expiresAt, ring: rc, total: total),
    };
    return HeroMode(
      enabled: !reducedMotion(context),
      child: Hero(
        tag: 'approval-${a.id}',
        flightShuttleBuilder: approvalShuttle,
        child: Material(
          type: MaterialType.transparency,
          child: _card(context, g, rc, title, right),
        ),
      ),
    );
  }

  Widget _card(BuildContext context, GubernColors g, Color rc, String title, Widget right) {
    return Container(
      padding: const EdgeInsets.all(16),
      decoration: BoxDecoration(
        // Over the canvas, so the card stays solid while it flies.
        color: Color.alphaBlend(rc.withValues(alpha: a.highRisk ? .10 : .06), g.canvas),
        borderRadius: BorderRadius.circular(Radii.lg),
        border: Border.all(color: rc.withValues(alpha: .35)),
      ),
      child: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          Row(children: [RiskBadge(a.risk), const Spacer(), right]),
          const SizedBox(height: 12),
          Text.rich(
            TextSpan(
              style: Type.headline.copyWith(color: g.text),
              children: [
                for (final (i, p) in title.split('`').indexed)
                  if (p.isNotEmpty) TextSpan(text: p, style: i.isOdd ? const TextStyle(fontFamily: monoFamily, fontWeight: FontWeight.w600) : null),
              ],
            ),
          ),
          const SizedBox(height: 12),
          Row(
            children: [
              Icon(toolIcon(a.tool), size: 16, color: g.secondary),
              const SizedBox(width: 8),
              Text(a.tool, style: Type.codeSmall.copyWith(color: g.secondary)),
            ],
          ),
          // Where it runs, on the summary (R15: never only in Review).
          const SizedBox(height: 10),
          _SummaryFact('Machine', a.machineLabel, key: const ValueKey('fact-machine')),
          if (a.workspace != null && a.workspace!.isNotEmpty) _SummaryFact('Workspace', a.workspace!, key: const ValueKey('fact-workspace')),
          // Consequence chips: from the server, never the model (R15).
          if (a.consequences.isNotEmpty) ...[
            const SizedBox(height: 10),
            Wrap(
              spacing: 6,
              runSpacing: 6,
              children: [
                for (final c in a.consequences)
                  Container(
                    key: ValueKey('chip-${c.code}'),
                    padding: const EdgeInsets.symmetric(horizontal: 8, vertical: 3),
                    decoration: BoxDecoration(
                      borderRadius: BorderRadius.circular(999),
                      border: Border.all(color: (c.severe ? g.critical : g.secondary).withValues(alpha: .6)),
                    ),
                    child: Text(c.label, style: Type.captionStrong.copyWith(color: c.severe ? g.critical : g.text)),
                  ),
              ],
            ),
          ],
        ],
      ),
    );
  }
}

/// One labelled fact on the summary card (machine, workspace).
class _SummaryFact extends StatelessWidget {
  const _SummaryFact(this.label, this.value, {super.key});
  final String label, value;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Padding(
      padding: const EdgeInsets.only(top: 2),
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          SizedBox(width: 92, child: Text(label, style: Type.caption.copyWith(color: g.muted))),
          Expanded(child: Text(value, maxLines: 1, overflow: TextOverflow.ellipsis, style: Type.codeSmall.copyWith(color: g.text))),
        ],
      ),
    );
  }
}

/// A result inside the decision bar: tinted, an icon, words.
class _OutcomeCard extends StatelessWidget {
  const _OutcomeCard({super.key, required this.color, required this.icon, required this.body, this.title, this.textColor, this.neutral = false, this.drawCheck = false});

  /// Draws the check mark in (the one success moment on this screen).
  final bool drawCheck;
  final Color color;
  final Color? textColor;
  final IconData icon;
  final String? title;
  final String body;
  final bool neutral;

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    final tc = textColor ?? color;
    return Container(
      width: double.infinity,
      padding: const EdgeInsets.all(12),
      decoration: BoxDecoration(
        color: neutral ? g.surface3 : color.withValues(alpha: .14),
        borderRadius: BorderRadius.circular(Radii.md),
      ),
      child: Row(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          drawCheck ? AnimatedCheck(color: tc, size: 22) : Icon(icon, size: 22, color: neutral ? g.secondary : tc),
          const SizedBox(width: 12),
          Expanded(
            child: Column(
              crossAxisAlignment: CrossAxisAlignment.start,
              children: [
                if (title != null) ...[Text(title!, style: Type.headline.copyWith(color: tc)), const SizedBox(height: 4)],
                Text(body, style: Type.body.copyWith(color: neutral ? g.text : (title != null ? g.text : tc))),
              ],
            ),
          ),
        ],
      ),
    );
  }
}

/// "Reject this action?": an optional reason the agent is told, with quick
/// picks.
class _RejectSheet extends StatefulWidget {
  const _RejectSheet();
  @override
  State<_RejectSheet> createState() => _RejectSheetState();
}

class _RejectSheetState extends State<_RejectSheet> {
  final _c = TextEditingController();
  static const _picks = ['Not on production', 'Wrong file', 'Do it later'];

  @override
  void dispose() {
    _c.dispose();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    final g = context.g;
    return Padding(
      padding: EdgeInsets.fromLTRB(16, 0, 16, 16 + MediaQuery.viewInsetsOf(context).bottom),
      child: SafeArea(
        top: false,
        child: Column(
          mainAxisSize: MainAxisSize.min,
          crossAxisAlignment: CrossAxisAlignment.stretch,
          children: [
            Row(
              children: [
                Expanded(child: Text('Reject this action?', style: Type.title2.copyWith(color: g.text))),
                Container(
                  width: 32,
                  height: 32,
                  decoration: BoxDecoration(color: g.surface3, shape: BoxShape.circle),
                  child: IconButton(
                    tooltip: 'Close',
                    padding: EdgeInsets.zero,
                    onPressed: () => Navigator.pop(context),
                    icon: Icon(LucideIcons.x, size: 18, color: g.secondary),
                  ),
                ),
              ],
            ),
            const SizedBox(height: 16),
            TextField(
              controller: _c,
              textCapitalization: TextCapitalization.sentences,
              style: Type.body.copyWith(color: g.text),
              decoration: const InputDecoration(hintText: 'Tell the agent why (optional)'),
              onChanged: (_) => setState(() {}),
            ),
            const SizedBox(height: 12),
            Wrap(
              spacing: 8,
              runSpacing: 8,
              children: [
                for (final p in _picks)
                  GestureDetector(
                    onTap: () => setState(() => _c.text = _c.text == p ? '' : p),
                    child: AnimatedContainer(
                      duration: Motion.fast,
                      height: 40,
                      padding: const EdgeInsets.symmetric(horizontal: 12),
                      decoration: BoxDecoration(
                        color: _c.text == p ? g.selected : Colors.transparent,
                        borderRadius: BorderRadius.circular(Radii.pill),
                        border: Border.all(color: _c.text == p ? g.brand.withValues(alpha: .5) : g.glassStroke),
                      ),
                      child: Row(
                        mainAxisSize: MainAxisSize.min,
                        children: [
                          if (_c.text == p) ...[Icon(LucideIcons.check, size: 14, color: g.brandText), const SizedBox(width: 6)],
                          Text(p, style: (_c.text == p ? Type.calloutStrong : Type.callout).copyWith(color: _c.text == p ? g.brandText : g.secondary)),
                        ],
                      ),
                    ),
                  ),
              ],
            ),
            const SizedBox(height: 20),
            Row(
              children: [
                Expanded(
                  child: FilledButton(
                    style: FilledButton.styleFrom(backgroundColor: g.critical, minimumSize: const Size.fromHeight(48), shape: RoundedRectangleBorder(borderRadius: BorderRadius.circular(Radii.md))),
                    onPressed: () => Navigator.pop(context, _c.text),
                    child: const Text('Reject'),
                  ),
                ),
                const SizedBox(width: 12),
                Expanded(child: OutlinedButton(onPressed: () => Navigator.pop(context), child: const Text('Cancel'))),
              ],
            ),
          ],
        ),
      ),
    );
  }
}
