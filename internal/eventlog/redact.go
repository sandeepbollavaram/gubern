package eventlog

import (
	"regexp"
	"strings"
)

// Redacted replaces every secret the redactor finds.
const Redacted = "[REDACTED]"

// secretPatterns match credentials that must never be persisted or streamed.
// Each pattern's first capture group, when present, is kept (the key name in
// "password=..."), and the rest of the match is replaced.
// strongKeyNames are key names that always hold a secret, in config, env,
// JSON, YAML and code: password-like words, *_KEY credential names, and
// any name with a prefix before secret, token, auth, credentials, pass or
// pwd (JWT_SECRET, GITHUB_TOKEN, X-Auth-Token, DB_PASS, MYSQL_PWD), and
// camelCase names ending in one (accessToken, appSecret; R10-6).
const strongKeyNames = `(?:[a-z0-9_\-]*(?:password|passwd|passphrase|api[_\-]?key|access[_\-]?key|private[_\-]?key|client[_\-]?secret|app[_\-]?key|encryption[_\-]?key|signing[_\-]?key|client[_\-]?key|secret[_\-]?key)(?:[_\-]?(?:base|data))?|[a-z0-9][a-z0-9_\-]*[_\-](?:secret|token|auth|credentials?|pass|pwd)(?:[_\-]?key)?|(?-i:[a-z][a-zA-Z0-9]*(?:Token|Secret|Password|Passwd|Passphrase|Credentials?|Auth|ApiKey)))`

// weakKeyNames are bare words that name a secret only sometimes: "token:
// 1532 of 8192", "auth: required", "secret: none found" are ordinary text
// (eighth E3 review, R8-5). Their values are redacted only when they look
// like a secret (looksSecret).
const weakKeyNames = `(?:secret|token|auth|credentials?)`

// looksSecret reports whether v looks like a credential rather than a word
// or a number: at least 8 characters with a letter, and a digit unless it
// is long.
func looksSecret(v string) bool {
	v = strings.Trim(v, `"'\ `)
	if len(v) < 8 {
		return false
	}
	letter, digit := false, false
	for _, r := range v {
		switch {
		case r >= '0' && r <= '9':
			digit = true
		case r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z':
			letter = true
		}
	}
	return letter && (digit || len(v) >= 20)
}

// weakPatterns are the key=value forms for weakKeyNames; a match is
// redacted only when its value looksSecret.
var weakPatterns = []*regexp.Regexp{
	regexp.MustCompile(`(?i)\b(` + weakKeyNames + `(?:\\?["'])?\s*(?:=>|[:=])\s*\\?")[^"\\\n]+`),
	regexp.MustCompile(`(?i)\b(` + weakKeyNames + `(?:\\?["'])?\s*(?:=>|[:=])\s*')[^'\n]+`),
	regexp.MustCompile(`(?i)\b(` + weakKeyNames + `(?:\\?["'])?\s*(?:=>|[:=])[ \t]*)[^\s"'\\<|>][^\r\n"'\\<|>]{3,}`),
}

// weakUnquoted is the index in weakPatterns of the unquoted form, whose
// match runs to the end of the line and is judged by weakValueRedaction.
const weakUnquoted = 2

// weakValueRedaction decides how much of an unquoted value after a weak
// name (secret, token, auth, credentials) to hide: "all" (a passphrase
// written as plain words after secret or credentials), "word" (its first
// word looks like a credential: looksSecret, 12+ digits, or after secret
// or credentials 12+ letters or words joined by - or _), or "" (ordinary
// text: "token: 1532 of 8192", "auth: required", "secret: none found";
// ninth E3 review, R9-8). It is a heuristic: prose after "secret:" whose
// first word has 6+ letters reads like a passphrase and is hidden.
func weakValueRedaction(prefix, value string) string {
	name := strings.ToLower(prefix)
	strict := strings.Contains(name, "secret") || strings.Contains(name, "credential")
	words := strings.Fields(value)
	if len(words) == 0 {
		return ""
	}
	w := words[0]
	if strict && len(words) >= 3 && len(w) >= 6 && allLower(strings.Join(words, "")) {
		return "all"
	}
	switch {
	case looksSecret(w):
		return "word"
	case len(w) >= 12 && allDigits(w):
		return "word"
	case strict && len(w) >= 12 && (allLetters(w) || strings.ContainsAny(w, "-_")):
		return "word"
	}
	return ""
}

func allDigits(s string) bool {
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return s != ""
}

func allLetters(s string) bool {
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z') {
			return false
		}
	}
	return s != ""
}

func allLower(s string) bool {
	for _, r := range s {
		if r < 'a' || r > 'z' {
			return false
		}
	}
	return s != ""
}

// The strong key=value forms (R10-7): a double-quoted value runs to its
// real closing quote, escapes included ("C0rp\\Adm1n", "pa\"ss"); a
// single-quoted one to its quote; an unquoted one from a first character
// that isn't a quote to the end of the line (a passphrase with spaces, a
// value with a quote, backslash or | inside).
var (
	strongQuoted       = regexp.MustCompile(`(?i)\b(` + strongKeyNames + `(?:\\?["'])?\s*(?:=>|[:=])\s*\\?")(?:[^"\\\n]|\\.)+`)
	strongSingleQuoted = regexp.MustCompile(`(?i)\b(` + strongKeyNames + `(?:\\?["'])?\s*(?:=>|[:=])\s*')[^'\n]+`)
	strongUnquoted     = regexp.MustCompile(`(?i)\b(` + strongKeyNames + `(?:\\?["'])?\s*(?:=>|[:=])[ \t]*)[^\s"'][^\r\n]{3,}`)
)

// plainSetting reports whether value, after a strong name that ends in
// auth, token, pass or pwd, is an ordinary setting a person needs to see
// ("require_auth: false", "skip_auth=true", "max_token=4096") rather than
// a credential (tenth E3 review, R10-8).
func plainSetting(prefix, value string) bool {
	name := strings.ToLower(strings.TrimRight(prefix, " \t:=\"'\\>"))
	if !(strings.HasSuffix(name, "auth") || strings.HasSuffix(name, "token") || strings.HasSuffix(name, "pass") || strings.HasSuffix(name, "pwd")) {
		return false
	}
	v := strings.ToLower(strings.TrimSpace(strings.Trim(strings.TrimSpace(value), `"',;`)))
	switch v {
	case "true", "false", "on", "off", "yes", "no", "none", "null", "required", "optional", "enabled", "disabled":
		return true
	}
	return len(v) <= 6 && allDigits(v)
}

var secretPatterns = []*regexp.Regexp{
	// PEM private keys (whole block).
	regexp.MustCompile(`-----BEGIN [A-Z0-9 ]*PRIVATE KEY-----[\s\S]*?-----END [A-Z0-9 ]*PRIVATE KEY-----`),
	regexp.MustCompile(`-----BEGIN PGP PRIVATE KEY BLOCK-----[\s\S]*?-----END PGP PRIVATE KEY BLOCK-----`), // R6-7
	// Gubern API keys: <16 hex id>.<64 hex secret>.
	regexp.MustCompile(`\b[0-9a-f]{16}\.[0-9a-f]{64}\b`),
	// Provider keys and tokens with well-known prefixes.
	regexp.MustCompile(`\bsk-ant-[A-Za-z0-9_\-]{16,}`),
	regexp.MustCompile(`\bsk-(?:proj-)?[A-Za-z0-9_\-]{20,}`),
	regexp.MustCompile(`\bgh[pousr]_[A-Za-z0-9]{30,}`),
	regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]{30,}`),
	regexp.MustCompile(`\bxox[abposr]-[A-Za-z0-9\-]{10,}`),
	regexp.MustCompile(`\bAKIA[0-9A-Z]{16}\b`),
	regexp.MustCompile(`\bAIza[0-9A-Za-z_\-]{35}\b`),
	regexp.MustCompile(`\bglpat-[A-Za-z0-9_\-]{20,}`),
	// More vendors' documented shapes (E3 review F11).
	regexp.MustCompile(`\b(?:sk|rk)_(?:live|test)_[A-Za-z0-9]{16,}`),                              // Stripe secret and restricted keys
	regexp.MustCompile(`\bhf_[A-Za-z0-9]{30,}`),                                                   // Hugging Face
	regexp.MustCompile(`\bnpm_[A-Za-z0-9]{30,}`),                                                  // npm
	regexp.MustCompile(`https://hooks\.slack\.com/services/[A-Za-z0-9/_\-]+`),                     // Slack webhook
	regexp.MustCompile(`https://(?:discord|discordapp)\.com/api/webhooks/[0-9]+/[A-Za-z0-9_\-]+`), // Discord webhook
	regexp.MustCompile(`\b[MNO][A-Za-z0-9_\-]{23,27}\.[A-Za-z0-9_\-]{6}\.[A-Za-z0-9_\-]{27,}`),    // Discord bot token
	regexp.MustCompile(`(?i)(AccountKey=)[A-Za-z0-9+/=]{20,}`),                                    // Azure storage connection string
	regexp.MustCompile(`(\bbot|\b)[0-9]{8,10}:[0-9A-Za-z_\-]{35}\b`),                              // Telegram bot token, also inside its API URL (R4-8)
	regexp.MustCompile(`\bSG\.[A-Za-z0-9_\-]{22}\.[A-Za-z0-9_\-]{43}\b`),                          // SendGrid
	regexp.MustCompile(`\bdop_v1_[0-9a-f]{64}\b`),                                                 // DigitalOcean (E3 round 3, R3-10)
	regexp.MustCompile(`\blin_api_[A-Za-z0-9]{40}\b`),                                             // Linear
	regexp.MustCompile(`\bsbp_[0-9a-f]{40}\b`),                                                    // Supabase access token
	regexp.MustCompile(`([?&]sig=)[A-Za-z0-9%+/=]{16,}`),                                          // Azure SAS signature
	// E3 round 4, R4-7.
	regexp.MustCompile(`\bASIA[0-9A-Z]{16}\b`),                      // AWS temporary access key id
	regexp.MustCompile(`\bya29\.[0-9A-Za-z_\-]{20,}`),               // Google OAuth access token
	regexp.MustCompile(`\bGOCSPX-[0-9A-Za-z_\-]{20,}`),              // Google OAuth client secret
	regexp.MustCompile(`\bgsk_[0-9A-Za-z]{40,}`),                    // Groq
	regexp.MustCompile(`\bxai-[0-9A-Za-z]{40,}`),                    // xAI
	regexp.MustCompile(`\bshp(?:at|ca|pa|ss)_[0-9a-fA-F]{32}\b`),    // Shopify
	regexp.MustCompile(`\bpypi-AgEIcHlwaS5vcmc[0-9A-Za-z_\-]{20,}`), // PyPI upload token
	regexp.MustCompile(`\btskey-[0-9A-Za-z\-]{20,}`),                // Tailscale
	regexp.MustCompile(`\bkey-[0-9a-f]{32}\b`),                      // Mailgun
	regexp.MustCompile(`\bSK[0-9a-f]{32}\b`),                        // Twilio API key SID
	// Key material named as such ("master key: <hex>"). Bare hex is left
	// alone: events keep SHA-256 hashes on purpose (E3 round 2, R2-11).
	regexp.MustCompile(`(?i)\b((?:master|signing|hmac|session|audit|cluster)[ _\-]?(?:key|secret)\s*[:=]\s*)[0-9a-f]{32,}`),
	// JSON Web Tokens.
	regexp.MustCompile(`\beyJ[A-Za-z0-9_\-]{8,}\.eyJ[A-Za-z0-9_\-]{8,}\.[A-Za-z0-9_\-]{8,}`),
	// Authorization headers.
	regexp.MustCompile(`(?i)((?:\\?["'])?authorization(?:\\?["'])?\s*:\s*(?:\\?["'])?(?:bearer|basic|token|apikey|api-key|key)\s+)[^\s"'\\]+`), // also as JSON, escaped JSON or a dict (R4-7, R5-3, R6-7)
	regexp.MustCompile(`(?i)(x-api-key:\s*)[^\s"']+`),
	// Credentials in URLs: scheme://user:password@host.
	regexp.MustCompile(`([a-z][a-z0-9+.\-]*://[^\s:/@"']*:)[^\s@/"']+(@)`), // the user may be empty (redis://:pw@, R5-3)
	// key=value / key: value assignments of secret-named keys.
	// Secret-named keys (R6-7: names ending in _key or _key_base, APP_KEY,
	// ENCRYPTION_KEY, client-key-data, Pwd, auth, PHP's "=>"; R7-3: pass,
	// passphrase, credentials). A quoted value is redacted to its closing
	// quote, spaces and separators included; an unquoted one to the next
	// space or quote (separators included: "Xy;9#..." is one value).
	strongQuoted,
	strongSingleQuoted,
	// Unquoted: to the end of the line, so a passphrase with spaces is
	// hidden whole (R9-9).
	strongUnquoted,
	regexp.MustCompile(`(?i)(\\?["']pass\\?["']\s*(?:=>|:)\s*\\?["'])[^"'\\\n]+`), // "pass": "..." (JSON, dicts)
	regexp.MustCompile(`(?i)(;\s*pwd\s*=\s*)[^;\s"']+`),                           // Pwd= in a connection string, not $PWD
	// A YAML block scalar: the indented lines after "password: |".
	regexp.MustCompile(`(?i)\b(` + strongKeyNames + `\s*:\s*[|>][-+]?[ \t]*\r?\n)(?:[ \t]+[^\n]*(?:\n|$))+`),
	// CLI flags followed by a space (R7-3).
	regexp.MustCompile(`(?i)((?:^|\s)--(?:token|api-key|apikey|secret|password|passwd|pass|auth-token|access-token|client-secret)\s+)[^\s-]\S*`),
	regexp.MustCompile(`(\bdocker\s+login\b[^\n]*?\s-p\s+)\S+`),
	regexp.MustCompile(`(?i)(authorization:\s*digest\s+)[^\r\n]+`),                    // Digest: the whole value
	regexp.MustCompile(`\bwhsec_[A-Za-z0-9+/=]{20,}`),                                 // Stripe webhook secret
	regexp.MustCompile(`\bdapi[0-9a-f]{32}\b`),                                        // Databricks
	regexp.MustCompile(`\bATATT3[A-Za-z0-9_\-=]{20,}`),                                // Atlassian API token
	regexp.MustCompile(`\bsecret_[A-Za-z0-9]{40,}`),                                   // Notion
	regexp.MustCompile(`\bPMAK-[0-9a-f]{24}-[0-9a-f]{34}\b`),                          // Postman
	regexp.MustCompile(`(\b[A-Za-z][\w.\-]*:(?:\d{4,5}|\*):[\w\-*]+:[\w\-*.@]+:)\S+`), // a .pgpass line (R8-5: not timestamps or grep output)
	// R8-6: more vendor shapes, a bare Bearer token, PuTTY key blocks.
	regexp.MustCompile(`\bNRAK-[A-Z0-9]{27}\b`),                                                   // New Relic user key
	regexp.MustCompile(`\bglsa_[A-Za-z0-9_]{32,}`),                                                // Grafana service account
	regexp.MustCompile(`\bsk\.eyJ[A-Za-z0-9_\-]+\.[A-Za-z0-9_\-]+`),                               // Mapbox secret token
	regexp.MustCompile(`\bsq0csp-[A-Za-z0-9_\-]{30,}`),                                            // Square OAuth secret
	regexp.MustCompile(`\bdp\.(?:st|ct|sa|scim|audit)\.[A-Za-z0-9_.\-]{40,}`),                     // Doppler
	regexp.MustCompile(`\bpul-[0-9a-f]{40}\b`),                                                    // Pulumi
	regexp.MustCompile(`\b[A-Za-z0-9]{10,}\.atlasv1\.[A-Za-z0-9_\-]{40,}`),                        // Terraform Cloud
	regexp.MustCompile(`access_token\$production\$[0-9a-z]{16}\$[0-9a-f]{32}`),                    // Braintree
	regexp.MustCompile(`\bfm[12]_[A-Za-z0-9+/=_\-]{20,}`),                                         // Fly.io
	regexp.MustCompile(`(\bBearer\s+)[A-Za-z0-9._~+/\-]{20,}=*`),                                  // a Bearer token anywhere
	regexp.MustCompile(`(Private-Lines:\s*\d+\s*\r?\n)(?:[A-Za-z0-9+/=]{16,}\r?\n?)+`),            // PuTTY private key lines
	regexp.MustCompile(`(?i)(<(?:password|passwd|secret|token|apikey|api_key|privatekey)>)[^<]+`), // XML elements (Maven settings)
	regexp.MustCompile(`(?i)(\b(?:mysql|mysqldump|mysqladmin|mariadb)\b[^\n]*?\s-p)[^\s]+`),       // mysql -p<password>
	regexp.MustCompile(`(\bsshpass\s+-p\s*)\S+`),                                                  // sshpass -p
	regexp.MustCompile(`\bhv[sbr]\.[A-Za-z0-9_\-]{20,}`),                                          // Vault tokens
	regexp.MustCompile(`\bAGE-SECRET-KEY-1[0-9A-Z]{40,}`),                                         // age secret key
	regexp.MustCompile(`\bgl(?:rt|dt|ptt|ft|cbt|imt|oas|soat)-[A-Za-z0-9_\-]{20,}`),               // GitLab runner and other tokens
	// Fifth E3 review, R5-3: HTTP and CLI shapes.
	regexp.MustCompile(`(?i)((?:set-)?cookie:\s*)[^\r\n]+`),                                   // Cookie and Set-Cookie values
	regexp.MustCompile(`(?i)(\blogin\s+\S+\s+password\s+)\S+`),                                // a .netrc line
	regexp.MustCompile(`(?i)((?:^|\s)--pass(?:word|wd)?\s+)[^\s-]\S*`),                        // --password <value>
	regexp.MustCompile(`((?:^|\s)(?:-u|--user)\s+[^\s:]+:)\S+`),                               // curl -u user:password
	regexp.MustCompile(`\bxapp-[0-9A-Za-z\-]{20,}`),                                           // Slack app-level token
	regexp.MustCompile(`(?i)((?:password|passwd|secret|token|api_?key)%22%3A%22)[^%&\s]{4,}`), // URL-encoded JSON
}

// Redact returns s with every recognised secret replaced by [REDACTED].
func Redact(s string) string {
	if s == "" {
		return s
	}
	for _, re := range secretPatterns {
		if !re.MatchString(s) {
			continue
		}
		s = re.ReplaceAllStringFunc(s, func(m string) string {
			sub := re.FindStringSubmatch(m)
			if (re == strongQuoted || re == strongSingleQuoted || re == strongUnquoted) && plainSetting(sub[1], m[len(sub[1]):]) {
				return m // a setting, not a credential (R10-8)
			}
			switch len(sub) {
			case 3: // prefix + secret + suffix (URL credentials)
				return sub[1] + Redacted + sub[2]
			case 2: // keep the key name / header prefix
				return sub[1] + Redacted
			default:
				return Redacted
			}
		})
	}
	for i, re := range weakPatterns {
		if !re.MatchString(s) {
			continue
		}
		s = re.ReplaceAllStringFunc(s, func(m string) string {
			sub := re.FindStringSubmatch(m)
			v := m[len(sub[1]):]
			if strings.HasPrefix(v, Redacted) {
				return m
			}
			if i != weakUnquoted {
				if !looksSecret(v) {
					return m // a word, a count, a setting: not a secret
				}
				return sub[1] + Redacted
			}
			switch weakValueRedaction(sub[1], v) {
			case "all":
				return sub[1] + Redacted
			case "word":
				first := strings.Fields(v)[0]
				return sub[1] + Redacted + v[strings.Index(v, first)+len(first):]
			}
			return m
		})
	}
	return s
}

// ContainsSecret reports whether Redact would change s.
func ContainsSecret(s string) bool { return Redact(s) != s }

// redactAll applies Redact to every string in fields.
func redactAll(fields ...*string) {
	for _, f := range fields {
		if f != nil && *f != "" && strings.TrimSpace(*f) != "" {
			*f = Redact(*f)
		}
	}
}
