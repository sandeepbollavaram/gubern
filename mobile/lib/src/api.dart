import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:math';

import 'credential_store.dart';
import 'pairing_link.dart';
import 'pinning.dart';
import 'stepup.dart';

/// The device credential was revoked (or the device was unpaired): the app
/// has already wiped it and must return to pairing.
class RevokedException implements Exception {
  @override
  String toString() => 'This phone is no longer paired with Gubern.';
}

/// The server refused a request.
class ApiException implements Exception {
  ApiException(this.status, this.reason, this.message);
  final int status;
  final String? reason;
  final String message;
  @override
  String toString() => message;
}

/// One approval as the app shows it.
class ApprovalView {
  ApprovalView.fromJson(Map<String, dynamic> j)
    : id = j['id'] as String,
      sessionId = j['session_id'] as String? ?? '',
      tool = j['tool'] as String? ?? '',
      risk = j['risk'] as String? ?? '',
      description = j['description'] as String? ?? '',
      command = j['command'] as String?,
      preview = j['preview'] as String?,
      workspace = j['workspace'] as String?,
      actionHash = j['action_hash'] as String? ?? '',
      status = j['status'] as String? ?? 'pending',
      expiresAt = DateTime.tryParse(j['expires_at'] as String? ?? '') ?? DateTime.now(),
      decidedBy = j['decided_by'] as String?,
      decidedVia = j['decided_via'] as String?,
      reason = j['reason'] as String?,
      decidedAt = DateTime.tryParse(j['decided_at'] as String? ?? '')?.toLocal(),
      createdAt = DateTime.tryParse(j['created_at'] as String? ?? '')?.toLocal();

  final String id, sessionId, tool, risk, description, actionHash, status;
  final String? command, preview, workspace, decidedBy, decidedVia, reason;
  final DateTime expiresAt;
  final DateTime? decidedAt, createdAt;

  bool get highRisk => risk.toUpperCase().startsWith('HIGH') || risk.toUpperCase().startsWith('CRITICAL');

  /// The start of the action hash, shown so the person can compare it with
  /// what the dashboard or Telegram shows for the same action.
  String get fingerprint => actionHash.length >= 16 ? actionHash.substring(0, 16) : actionHash;
}

/// HTTP client for the Gubern API, pinned to the paired server's
/// certificate. A 401 wipes the stored credential (credential revocation).
class GubernApi {
  GubernApi(this.creds, this.store, {HttpClient? client}) : _client = client ?? pinnedClient(creds?.fingerprint);

  /// Null until paired.
  Credentials? creds;
  final CredentialStore store;
  final HttpClient _client;

  /// Pairs this phone: redeems the code with the device's public key, and
  /// stores the returned credential securely.
  static Future<Credentials> pair(PairingLink link, DeviceKey key, CredentialStore store, {required String label, HttpClient? client}) async {
    final api = GubernApi(null, store, client: client ?? pinnedClient(link.fingerprint));
    final body = await api._send('POST', link.server.resolve('/api/pairing/redeem'), {
      'code': link.code,
      'label': label,
      'public_key': await key.publicKey(),
    }, auth: false);
    final c = Credentials(
      server: link.server,
      deviceId: body['device_id'] as String,
      secret: body['secret'] as String,
      fingerprint: link.fingerprint,
      principalId: body['principal_id'] as String?,
    );
    await store.save(c);
    return c;
  }

  Future<Map<String, dynamic>> _send(String method, Uri url, Object? body, {bool auth = true}) async {
    final req = await _client.openUrl(method, url);
    req.headers.set(HttpHeaders.acceptHeader, 'application/json');
    if (auth) {
      final c = creds;
      if (c == null) throw RevokedException();
      req.headers.set(HttpHeaders.authorizationHeader, 'Bearer ${c.secret}');
    }
    if (body != null) {
      req.headers.contentType = ContentType.json;
      req.add(utf8.encode(jsonEncode(body)));
    }
    final res = await req.close();
    final text = await res.transform(utf8.decoder).join();
    Map<String, dynamic> json = {};
    try {
      final decoded = jsonDecode(text);
      if (decoded is Map<String, dynamic>) json = decoded;
    } on FormatException {
      // non-JSON body
    }
    if (res.statusCode == HttpStatus.unauthorized && auth) {
      await store.wipe();
      creds = null;
      throw RevokedException();
    }
    if (res.statusCode >= 300) {
      throw ApiException(res.statusCode, json['reason'] as String?, (json['error'] as String?) ?? 'Request failed (${res.statusCode})');
    }
    return json;
  }

  Uri _url(String path) => creds!.server.resolve(path);

  Future<List<ApprovalView>> pendingApprovals({String? sessionId}) async {
    final q = sessionId == null ? '' : '&session_id=${Uri.encodeQueryComponent(sessionId)}';
    final body = await _send('GET', _url('/api/approvals?status=pending$q'), null);
    return [for (final a in (body['approvals'] as List? ?? const [])) ApprovalView.fromJson(a as Map<String, dynamic>)];
  }

  Future<ApprovalView> approval(String id) async => ApprovalView.fromJson(await _send('GET', _url('/api/approvals/$id'), null));

  /// Rejects, with an optional reason the agent is told: no step-up needed.
  Future<ApprovalView> reject(ApprovalView a, {String reason = ''}) async {
    final body = await _send('POST', _url('/api/approvals/${a.id}/decision'), {
      'approved': false,
      'action_hash': a.actionHash,
      if (reason.trim().isNotEmpty) 'reason': reason.trim(),
      'via': 'mobile',
    });
    return ApprovalView.fromJson(body['approval'] as Map<String, dynamic>);
  }

  /// Approves with a signed step-up: a fresh server challenge, signed by the
  /// hardware key (which asks for biometrics) over this approval's action
  /// hash and the decision.
  Future<ApprovalView> approve(ApprovalView a, DeviceKey key) async {
    final ch = await _send('POST', _url('/api/stepup/challenge'), {'approval_id': a.id});
    if ((ch['action_hash'] as String?)?.toLowerCase() != a.actionHash.toLowerCase()) {
      throw ApiException(409, 'action-mismatch', 'The action changed since you opened it. Review it again.');
    }
    final msg = stepUpMessage(
      challengeId: ch['challenge_id'] as String,
      nonce: ch['nonce'] as String,
      approvalId: a.id,
      actionHash: a.actionHash,
      approve: true,
    );
    final sig = await key.sign(msg, reason: 'Approve ${a.tool}');
    final body = await _send('POST', _url('/api/approvals/${a.id}/decision'), {
      'approved': true,
      'action_hash': a.actionHash,
      'via': 'mobile',
      'stepup': {'challenge_id': ch['challenge_id'], 'signature': sig},
    });
    return ApprovalView.fromJson(body['approval'] as Map<String, dynamic>);
  }
}

// ---------------------------------------------------------------------------
// Everything the dashboard reads, for the phone. The server enforces every
// scope; a 403 here just means this phone's ceiling doesn't cover it.
// ---------------------------------------------------------------------------

DateTime _time(Object? v) {
  if (v is int) return DateTime.fromMillisecondsSinceEpoch(v);
  if (v is String) return DateTime.tryParse(v)?.toLocal() ?? DateTime.now();
  return DateTime.now();
}

double _num(Object? v) => v is num ? v.toDouble() : 0;

class Me {
  Me.fromJson(Map<String, dynamic> j)
    : principalId = j['principal_id'] as String? ?? '',
      kind = j['kind'] as String? ?? '',
      name = j['name'] as String? ?? '',
      scopes = [for (final s in (j['scopes'] as List? ?? const [])) '$s'];
  final String principalId, kind, name;
  final List<String> scopes;
  bool can(String scope) => scopes.contains(scope);
}

class SessionSummary {
  SessionSummary.fromJson(Map<String, dynamic> j)
    : id = j['session_id'] as String? ?? '',
      summary = j['summary'] as String? ?? '',
      updatedAt = _time(j['updated_at']);
  SessionSummary.local(this.id, this.summary) : updatedAt = DateTime.now();
  final String id, summary;
  final DateTime updatedAt;
  String get title => cleanTitle(summary).isEmpty ? id : cleanTitle(summary);
}

/// A chat title without the mode prefix or inline tool directives.
String cleanTitle(String s) {
  var t = s.replaceAll(RegExp(r'\[\[.*?\]\]', dotAll: true), ' ');
  // Summaries are cut short, which can leave a directive unclosed.
  final open = t.indexOf('[[');
  if (open >= 0) t = t.substring(0, open);
  t = t.trim();
  for (final p in const ['/agent ', '/team ', 'research ']) {
    if (t.toLowerCase().startsWith(p)) t = t.substring(p.length);
  }
  t = t.replaceAll(RegExp(r'\s+'), ' ').trim();
  return t.isEmpty ? t : t[0].toUpperCase() + t.substring(1);
}

class HistoryMessage {
  HistoryMessage.fromJson(Map<String, dynamic> j)
    : role = j['role'] as String? ?? 'assistant',
      content = j['content'] as String? ?? '',
      at = _time(j['timestamp']);
  final String role, content;
  final DateTime at;
}

class AttentionItem {
  AttentionItem.fromJson(Map<String, dynamic> j)
    : id = j['id'] as String? ?? '',
      kind = j['kind'] as String? ?? '',
      severity = j['severity'] as String? ?? 'info',
      title = j['title'] as String? ?? '',
      detail = j['detail'] as String? ?? '',
      href = j['href'] as String? ?? '',
      at = _time(j['at']),
      expiresAt = j['expires_at'] == null ? null : _time(j['expires_at']);
  final String id, kind, severity, title, detail, href;
  final DateTime at;
  final DateTime? expiresAt;

  /// The approval id when this item is an approval (href ending in the id).
  String? get approvalId {
    if (kind != 'approval') return null;
    final i = href.lastIndexOf('/');
    return i >= 0 && i < href.length - 1 ? href.substring(i + 1) : id;
  }
}

class StatusInfo {
  StatusInfo.fromJson(Map<String, dynamic> j)
    : version = j['version'] as String? ?? '',
      clusterName = j['cluster_name'] as String? ?? '',
      nodeId = j['node_id'] as String? ?? '',
      tlsProvider = j['tls_provider'] as String? ?? '',
      secretBackend = j['secret_backend'] as String? ?? '',
      workingDir = j['working_dir'] as String? ?? '',
      routes = (j['routes'] as num?)?.toInt() ?? 0,
      routeNames = [for (final r in (j['route_names'] as List? ?? const [])) '$r'],
      pluginCount = (j['plugin_count'] as num?)?.toInt() ?? 0,
      auditCount = (j['audit_entry_count'] as num?)?.toInt() ?? 0,
      policyDefaultAllow = j['policy_default'] as bool? ?? false;
  final String version, clusterName, nodeId, tlsProvider, secretBackend, workingDir;
  final int routes, pluginCount, auditCount;
  final List<String> routeNames;
  final bool policyDefaultAllow;
}

class CostInfo {
  CostInfo.fromJson(Map<String, dynamic> j)
    : provider = j['provider'] as String? ?? '',
      totalUsd = _num(j['total_usd']),
      requestsToday = (j['requests_today'] as num?)?.toInt() ?? 0,
      dailyBudget = _num(j['daily_budget']),
      remaining = _num(j['remaining_budget']),
      free = j['free'] as bool? ?? false,
      providers = ((j['providers'] as List?) ?? const [])
          .whereType<Map<String, dynamic>>()
          .map(ProviderHealth.fromJson)
          .toList();
  final String provider;
  final double totalUsd, dailyBudget, remaining;
  final int requestsToday;
  final bool free;
  /// Circuit breaker per AI provider (providers called since the server started).
  final List<ProviderHealth> providers;
  List<ProviderHealth> get paused => providers.where((p) => p.breaker == 'open').toList();
  double get used => dailyBudget <= 0 ? 0 : (totalUsd / dailyBudget).clamp(0, 1).toDouble();
}

/// One AI provider's circuit breaker: "closed", "open" (paused after
/// repeated failures; requests go to the next provider) or "half-open".
class ProviderHealth {
  ProviderHealth.fromJson(Map<String, dynamic> j)
    : name = j['name'] as String? ?? '',
      host = j['host'] as String? ?? '',
      breaker = j['breaker'] as String? ?? 'closed',
      failures = (j['consecutive_failures'] as num?)?.toInt() ?? 0,
      lastError = j['last_error'] as String? ?? '';
  final String name, host, breaker, lastError;
  final int failures;
}

class HealthCheck {
  HealthCheck.fromJson(Map<String, dynamic> j)
    : name = j['name'] as String? ?? '',
      healthy = j['healthy'] as bool? ?? false,
      latencyMs = _num(j['latency_ms']),
      failures = (j['consecutive_failures'] as num?)?.toInt() ?? 0,
      lastCheck = _time(j['last_check']);
  final String name;
  final bool healthy;
  final double latencyMs;
  final int failures;
  final DateTime lastCheck;
}

class HealingInfo {
  HealingInfo.fromJson(Map<String, dynamic> j)
    : healthy = j['healthy'] as bool? ?? true,
      checks = [for (final c in (j['checks'] as List? ?? const [])) HealthCheck.fromJson(c as Map<String, dynamic>)],
      sloAlerts = (j['slo_alerts'] as List? ?? const []).length,
      recoveries = ((j['recovery_stats'] as Map?)?['actions_executed'] as num?)?.toInt() ?? 0;
  final bool healthy;
  final List<HealthCheck> checks;
  final int sloAlerts, recoveries;
  int get failing => checks.where((c) => !c.healthy).length;
}

class DeviceInfo {
  DeviceInfo.fromJson(Map<String, dynamic> j)
    : id = j['id'] as String? ?? '',
      label = j['label'] as String? ?? '',
      createdAt = _time(j['created_at']),
      lastSeenAt = j['last_seen_at'] == null ? null : _time(j['last_seen_at']),
      revoked = j['revoked_at'] != null;
  final String id, label;
  final DateTime createdAt;
  final DateTime? lastSeenAt;
  final bool revoked;
}

class AgentInfo {
  AgentInfo.fromJson(Map<String, dynamic> j)
    : id = j['id'] as String? ?? '',
      name = j['name'] as String? ?? '',
      role = j['role'] as String? ?? '',
      description = j['description'] as String? ?? '',
      tools = [for (final t in (j['tools'] as List? ?? const [])) '$t'],
      profile = j['permission_profile'] as String? ?? '';
  final String id, name, role, description, profile;
  final List<String> tools;
}

/// A workspace skill (SKILL.md): knowledge for the agent, never a grant.
class SkillInfo {
  SkillInfo.fromJson(Map<String, dynamic> j)
    : name = j['name'] as String? ?? '',
      description = j['description'] as String? ?? '',
      scope = j['scope'] as String? ?? '',
      path = j['path'] as String? ?? '',
      hash = j['hash'] as String? ?? '',
      allowedTools = [for (final t in (j['allowed_tools'] as List? ?? const [])) '$t'],
      enabled = j['enabled'] as bool? ?? true,
      pinned = j['pinned'] as bool? ?? false,
      tampered = j['tampered'] as bool? ?? false;
  final String name, description, scope, path, hash;
  final List<String> allowedTools;
  final bool enabled, pinned, tampered;
}

/// Statuses of a run still in progress (Phase 3 state machine).
const liveRunStatuses = {'running', 'waiting_approval', 'verifying'};

/// A folder agent runs can work in.
class WorkspaceInfo {
  WorkspaceInfo.fromJson(Map<String, dynamic> j)
    : name = j['name'] as String? ?? '',
      path = j['path'] as String? ?? '',
      isDefault = j['default'] as bool? ?? false,
      exists = j['exists'] as bool? ?? true;
  final String name, path;
  final bool isDefault, exists;
}

/// The OS boundary agent commands run in on the server (Phase 4), as the
/// server reports it: what it enforces and what it doesn't.
class SandboxInfo {
  SandboxInfo.fromJson(Map<String, dynamic> j)
    : label = j['label'] as String? ?? 'Not sandboxed',
      adapter = j['adapter'] as String? ?? 'none',
      level = j['level'] as String? ?? 'none',
      platform = j['platform'] as String? ?? '',
      network = j['network'] as String? ?? '',
      reason = j['reason'] as String? ?? '',
      enforced = [for (final e in (j['enforced'] as List? ?? const [])) '$e'],
      notEnforced = [for (final e in (j['not_enforced'] as List? ?? const [])) '$e'];
  /// "Isolated (Linux)", "Contained (Windows)" or "Not sandboxed".
  final String label, adapter, platform, network, reason;
  /// "isolated", "contained" or "none".
  final String level;
  final List<String> enforced, notEnforced;

  /// One word for a badge.
  String get short => switch (level) { 'isolated' => 'Isolated', 'contained' => 'Contained', _ => 'Not sandboxed' };
}

/// An MCP connector, read-only on the phone (Phase 5).
class ConnectorInfo {
  ConnectorInfo.fromJson(Map<String, dynamic> j)
    : id = j['id'] as String? ?? '',
      name = j['name'] as String? ?? '',
      transport = j['transport'] as String? ?? '',
      enabled = j['enabled'] as bool? ?? false,
      state = (j['status'] as Map<String, dynamic>?)?['state'] as String? ?? 'disabled',
      error = (j['status'] as Map<String, dynamic>?)?['error'] as String? ?? '',
      breaker = ((j['status'] as Map<String, dynamic>?)?['guard'] as Map<String, dynamic>?)?['breaker'] as String? ?? 'closed',
      tools = [
        for (final t in ((j['status'] as Map<String, dynamic>?)?['tools'] as List? ?? const []))
          if ((t as Map<String, dynamic>)['available'] == true && t['policy'] != 'deny') '${t['full_name']}',
      ];
  final String id, name, transport, state, error;
  /// Circuit breaker: "closed", "open" (paused after failures) or "half-open".
  final String breaker;
  final bool enabled;
  /// Tools offered to agents.
  final List<String> tools;
}

/// One git checkpoint of a run (Phase 4).
class RunCheckpoint {
  RunCheckpoint.fromJson(Map<String, dynamic> j)
    : step = (j['step'] as num?)?.toInt() ?? 0,
      label = j['label'] as String? ?? '',
      files = [for (final f in (j['files'] as List? ?? const [])) '$f'];
  final int step;
  final String label;
  /// "M path", "A path" or "D path".
  final List<String> files;
}

/// Measured requests over a recent window (GET /api/routes): counts, and
/// the median and 95th-percentile response time. The times are null when
/// there were no requests to measure.
class TrafficInfo {
  TrafficInfo.fromJson(Map<String, dynamic> j)
    : windowSeconds = (j['window_seconds'] as num?)?.toInt() ?? 0,
      requests = (j['requests'] as num?)?.toInt() ?? 0,
      errors = (j['errors'] as num?)?.toInt() ?? 0,
      p50Ms = (j['p50_ms'] as num?)?.toDouble(),
      p95Ms = (j['p95_ms'] as num?)?.toDouble();
  final int windowSeconds, requests, errors;
  final double? p50Ms, p95Ms;

  /// Errors as a share of requests (0 when there were none).
  double get errorRate => requests == 0 ? 0 : errors / requests;

  static TrafficInfo? maybe(Object? j) => j is Map<String, dynamic> ? TrafficInfo.fromJson(j) : null;
}

/// "142 ms", "2.1 s".
String formatMs(double ms) => ms >= 1000 ? '${(ms / 1000).toStringAsFixed(ms >= 10000 ? 0 : 1)} s' : '${ms.round()} ms';

/// One proxy route's live health (GET /api/routes).
class RouteInfo {
  RouteInfo.fromJson(Map<String, dynamic> j)
    : name = j['name'] as String? ?? '',
      protocol = j['protocol'] as String? ?? '',
      listen = j['listen'] as String? ?? '',
      active = (j['active'] as num?)?.toInt() ?? 0,
      backends = [for (final b in (j['backends'] as List? ?? const [])) BackendInfo.fromJson(b as Map<String, dynamic>)],
      traffic = TrafficInfo.maybe(j['traffic']);
  final String name, protocol, listen;
  final int active;
  final List<BackendInfo> backends;

  /// Measured over the last few minutes (HTTP routes only).
  final TrafficInfo? traffic;

  /// Backends not serving normally (slow, ejected, half-open or down).
  List<BackendInfo> get unhealthy => backends.where((b) => b.state != 'healthy').toList();

  /// "healthy", "degraded" (some backends unhealthy) or "down" (none healthy).
  String get health {
    if (backends.isEmpty) return 'healthy';
    final bad = unhealthy.length;
    if (bad == 0) return 'healthy';
    return bad == backends.length ? 'down' : 'degraded';
  }
}

class BackendInfo {
  BackendInfo.fromJson(Map<String, dynamic> j)
    : addr = j['addr'] as String? ?? '',
      state = j['state'] as String? ?? 'healthy',
      failures = (j['consecutive_failures'] as num?)?.toInt() ?? 0,
      ejections = (j['ejections'] as num?)?.toInt() ?? 0,
      ejectedUntil = DateTime.tryParse(j['ejected_until'] as String? ?? '')?.toLocal(),
      lastError = j['last_error'] as String? ?? '',
      traffic = TrafficInfo.maybe(j['traffic']);
  final String addr, state, lastError;
  final TrafficInfo? traffic;
  final int failures, ejections;
  final DateTime? ejectedUntil;
}

/// One day of AI usage, as the server counted it.
class DayUsage {
  DayUsage.fromJson(Map<String, dynamic> j)
    : date = DateTime.tryParse(j['date'] as String? ?? '') ?? DateTime(1970),
      requests = (j['requests'] as num?)?.toInt() ?? 0,
      tokens = (j['tokens'] as num?)?.toInt() ?? 0,
      usd = (j['usd'] as num?)?.toDouble() ?? 0;
  final DateTime date;
  final int requests, tokens;
  final double usd;
}

class RunInfo {
  RunInfo.fromJson(Map<String, dynamic> j)
    : id = j['id'] as String? ?? '',
      sessionId = j['session_id'] as String? ?? '',
      status = j['status'] as String? ?? '',
      lastSeq = (j['last_seq'] as num?)?.toInt() ?? 0,
      startedAt = DateTime.tryParse(j['started_at'] as String? ?? '')?.toLocal(),
      title = j['title'] as String? ?? '';
  final String id, sessionId, status;

  /// What the run was asked to do (empty for runs from older servers).
  final String title;
  final int lastSeq;
  final DateTime? startedAt;
  bool get live => liveRunStatuses.contains(status);
}

/// One event from a run (milestone D's recorded event log).
class RunEvent {
  RunEvent(this.j);
  final Map<String, dynamic> j;
  String get type => j['type'] as String? ?? '';
  String get runId => j['run_id'] as String? ?? '';
  int get seq => (j['seq'] as num?)?.toInt() ?? 0;
  String get sessionId => j['session_id'] as String? ?? '';
  String get stepId => j['step_id'] as String? ?? '';
  String get tool => j['tool'] as String? ?? '';
  String get label => j['label'] as String? ?? '';
  String get status => j['status'] as String? ?? '';
  int get durationMs => (j['duration_ms'] as num?)?.toInt() ?? 0;
  String get output => j['output'] as String? ?? '';
  String get text => j['text'] as String? ?? '';
  String get decidedBy => j['decided_by'] as String? ?? '';
  String get decidedVia => j['decided_via'] as String? ?? '';
  String get skillHash => j['skill_hash'] as String? ?? '';
  /// browser_step: a JPEG screenshot as a data URL.
  String get image => j['image'] as String? ?? '';
  DateTime get at => _time(j['at']);

  /// The pending approval carried by approval_required / approval_decided.
  Map<String, dynamic>? get approval => j['approval'] as Map<String, dynamic>?;
  String get approvalId => approval?['action_id'] as String? ?? '';

  /// The approval as a full view (pending events carry action_id, not id).
  ApprovalView? get approvalView {
    final a = approval;
    if (a == null) return null;
    return ApprovalView.fromJson({...a, 'id': a['action_id'] ?? a['id'] ?? '', 'status': 'pending'});
  }
}

/// A live run: its id (from X-Gubern-Run-Id) and its events. After the stream
/// ends, [done] says whether the server sent its final `done` frame; false
/// means the connection dropped and the caller should resume with follow().
class RunStream {
  RunStream(this.runId, HttpClientResponse res) {
    events = _sse(res, this);
  }
  final String runId;
  late final Stream<RunEvent> events;
  bool done = false;
}

String _randomHex(int bytes) {
  final r = Random.secure();
  return [for (var i = 0; i < bytes; i++) r.nextInt(256).toRadixString(16).padLeft(2, '0')].join();
}

String newSessionId() => 's-${_randomHex(8)}';

/// Chat modes, the same prefixes the dashboard sends.
enum ChatMode {
  chat('Chat', '', 'Ask anything'),
  agent('Agent', '/agent ', 'Give an agent a task'),
  team('Team', '/team ', 'Hand a goal to the team'),
  research('Research', 'research ', 'Research a topic');

  const ChatMode(this.label, this.prefix, this.hint);
  final String label, prefix, hint;
}

extension GubernReads on GubernApi {
  Future<Map<String, dynamic>> _get(String path) => _send('GET', _url(path), null);

  Future<Me> me() async => Me.fromJson(await _get('/api/me'));

  Future<List<SessionSummary>> sessions() async {
    final b = await _get('/api/agents/history');
    final out = [for (final s in (b['sessions'] as List? ?? const [])) SessionSummary.fromJson(s as Map<String, dynamic>)];
    out.sort((a, b) => b.updatedAt.compareTo(a.updatedAt));
    return out;
  }

  Future<List<HistoryMessage>> history(String sessionId) async {
    final b = await _get('/api/agents/history/${Uri.encodeComponent(sessionId)}');
    return [for (final m in (b['messages'] as List? ?? const [])) HistoryMessage.fromJson(m as Map<String, dynamic>)];
  }

  Future<List<AttentionItem>> attention() async {
    final b = await _get('/api/attention');
    return [for (final i in (b['items'] as List? ?? const [])) AttentionItem.fromJson(i as Map<String, dynamic>)];
  }

  Future<List<RunEvent>> activity({String? sessionId, int limit = 60}) async {
    final q = sessionId == null ? '' : '&session_id=${Uri.encodeQueryComponent(sessionId)}';
    final b = await _get('/api/activity?limit=$limit$q');
    return [for (final e in (b['events'] as List? ?? const [])) RunEvent(e as Map<String, dynamic>)];
  }

  Future<StatusInfo> status() async => StatusInfo.fromJson(await _get('/api/status'));
  /// AI usage per day, oldest first (GET /api/ai/cost/history).
  Future<List<DayUsage>> usageHistory({int days = 7}) async {
    final b = await _get('/api/ai/cost/history?days=$days');
    return [for (final d in (b['days'] as List? ?? const [])) DayUsage.fromJson(d as Map<String, dynamic>)];
  }

  Future<List<RouteInfo>> routes() async {
    final b = await _get('/api/routes');
    return [for (final r in (b['routes'] as List? ?? const [])) RouteInfo.fromJson(r as Map<String, dynamic>)];
  }

  Future<CostInfo> cost() async => CostInfo.fromJson(await _get('/api/ai/cost'));
  Future<HealingInfo> healing() async => HealingInfo.fromJson(await _get('/api/healing/status'));

  /// Revokes a paired device (DELETE /api/devices/{id}).
  Future<void> revokeDevice(String id) async {
    await _send('DELETE', _url('/api/devices/${Uri.encodeComponent(id)}'), null);
  }

  Future<List<DeviceInfo>> devices() async {
    final b = await _get('/api/devices');
    return [for (final d in (b['devices'] as List? ?? const [])) DeviceInfo.fromJson(d as Map<String, dynamic>)];
  }

  Future<List<AgentInfo>> agents() async {
    final b = await _get('/api/agents/catalog');
    return [for (final a in (b['agents'] as List? ?? const [])) AgentInfo.fromJson(a as Map<String, dynamic>)];
  }

  Future<List<SkillInfo>> skills() async {
    final b = await _get('/api/skills');
    return [for (final s in (b['skills'] as List? ?? const [])) SkillInfo.fromJson(s as Map<String, dynamic>)];
  }

  Future<List<WorkspaceInfo>> workspaces() async {
    final b = await _get('/api/workspaces');
    return [for (final w in (b['workspaces'] as List? ?? const [])) WorkspaceInfo.fromJson(w as Map<String, dynamic>)];
  }

  Future<List<ConnectorInfo>> connectors() async {
    final b = await _get('/api/mcp/connectors');
    return [for (final c in (b['connectors'] as List? ?? const [])) ConnectorInfo.fromJson(c as Map<String, dynamic>)];
  }

  /// The sandbox commands run in, or null when the server doesn't say.
  Future<SandboxInfo?> sandbox() async {
    final s = (await _get('/api/workspaces'))['sandbox'];
    return s is Map<String, dynamic> ? SandboxInfo.fromJson(s) : null;
  }

  Future<List<RunCheckpoint>> runChanges(String runId) async {
    final b = await _get('/api/runs/${Uri.encodeComponent(runId)}/changes');
    return [for (final c in (b['checkpoints'] as List? ?? const [])) RunCheckpoint.fromJson(c as Map<String, dynamic>)];
  }

  Future<String> runDiff(String runId, int step) async =>
      (await _get('/api/runs/${Uri.encodeComponent(runId)}/changes/$step'))['diff'] as String? ?? '';

  /// Asks to restore the workspace to [step]; it happens once approved.
  Future<String> restoreRun(String runId, int step) async {
    final b = await _send('POST', _url('/api/runs/${Uri.encodeComponent(runId)}/restore'), {'step': step});
    return b['approval_id'] as String? ?? '';
  }

  Future<List<RunInfo>> runs({String? sessionId, int limit = 20}) async {
    final q = sessionId == null ? '' : '&session_id=${Uri.encodeQueryComponent(sessionId)}';
    final b = await _get('/api/runs?limit=$limit$q');
    return [for (final r in (b['runs'] as List? ?? const [])) RunInfo.fromJson(r as Map<String, dynamic>)];
  }

  Future<void> cancelRun(String runId) async {
    try {
      await _send('POST', _url('/api/runs/${Uri.encodeComponent(runId)}/cancel'), null);
    } on ApiException catch (e) {
      if (e.status != HttpStatus.conflict) rethrow; // already finished
    }
  }

  /// Starts a run and streams its events (SSE).
  /// [check], in Agent mode, is a command that must pass before the run
  /// counts as completed (sent as the request's declared check).
  /// [network] asks for the run's network ("on" or "off"); widening the
  /// server's default waits for an approval when the run starts.
  Future<RunStream> submit(String sessionId, String text, ChatMode mode, {String? check, String? workspace, String? network}) async {
    final req = await _streamRequest('POST', '/api/agents/submit?events=1');
    req.headers.set('Idempotency-Key', _randomHex(12));
    req.headers.contentType = ContentType.json;
    final c = check?.trim() ?? '';
    req.add(utf8.encode(jsonEncode({
      'message': mode.prefix + text,
      'session_id': sessionId,
      if ((mode == ChatMode.agent || mode == ChatMode.team) && c.isNotEmpty) 'check': c,
      if (workspace != null && workspace.isNotEmpty && workspace != 'default') 'workspace': workspace,
      if ((mode == ChatMode.agent || mode == ChatMode.team) && (network == 'on' || network == 'off')) 'network': network,
    })));
    final res = await req.close();
    await _checkStream(res);
    return RunStream(res.headers.value('X-Gubern-Run-Id') ?? '', res);
  }

  /// Resumes an interrupted /agent run from its last checkpoint, as a new
  /// run in the same session (Phase 3). Steps already done are not redone,
  /// and an action that may have run is never repeated.
  Future<RunStream> resumeRun(String runId) async {
    final req = await _streamRequest('POST', '/api/runs/${Uri.encodeComponent(runId)}/resume');
    final res = await req.close();
    await _checkStream(res);
    return RunStream(res.headers.value('X-Gubern-Run-Id') ?? '', res);
  }

  /// Re-attaches to a run after [lastSeq] (Last-Event-ID), e.g. after a drop.
  Future<RunStream> follow(String runId, int lastSeq) async {
    final req = await _streamRequest('GET', '/api/runs/${Uri.encodeComponent(runId)}/events');
    req.headers.set('Last-Event-ID', '$lastSeq');
    final res = await req.close();
    await _checkStream(res);
    return RunStream(runId, res);
  }

  Future<HttpClientRequest> _streamRequest(String method, String path) async {
    final c = creds;
    if (c == null) throw RevokedException();
    final req = await _client.openUrl(method, _url(path));
    req.headers
      ..set(HttpHeaders.authorizationHeader, 'Bearer ${c.secret}')
      ..set(HttpHeaders.acceptHeader, 'text/event-stream');
    return req;
  }

  Future<void> _checkStream(HttpClientResponse res) async {
    if (res.statusCode < 300) return;
    final text = await res.transform(utf8.decoder).join();
    if (res.statusCode == HttpStatus.unauthorized) {
      await store.wipe();
      creds = null;
      throw RevokedException();
    }
    var msg = 'Request failed (${res.statusCode})';
    final j = _tryJson(text);
    if (j != null && j['error'] is String) {
      msg = j['error'] as String;
    } else if (text.trim().isNotEmpty) {
      msg = text.trim();
    }
    throw ApiException(res.statusCode, j?['reason'] as String?, msg);
  }
}

/// Parses an SSE response into run events. A `done` frame ends the stream.
Stream<RunEvent> _sse(HttpClientResponse res, RunStream rs) async* {
  final lines = res.transform(utf8.decoder).transform(const LineSplitter());
  var event = 'message';
  final data = <String>[];
  await for (final line in lines) {
    if (line.isEmpty) {
      if (data.isNotEmpty) {
        final j = _tryJson(data.join('\n'));
        if (event == 'done') {
          rs.done = true;
          yield RunEvent({...?j, 'type': 'done'});
          return;
        }
        if (j != null) yield RunEvent(j);
      }
      event = 'message';
      data.clear();
    } else if (line.startsWith(':')) {
      // heartbeat
    } else if (line.startsWith('event:')) {
      event = line.substring(6).trim();
    } else if (line.startsWith('data:')) {
      data.add(line.substring(5).trimLeft());
    }
  }
}

Map<String, dynamic>? _tryJson(String s) {
  try {
    final j = jsonDecode(s);
    return j is Map<String, dynamic> ? j : null;
  } on FormatException {
    return null;
  }
}
