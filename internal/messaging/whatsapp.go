package messaging

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/sandeepbollavaram/vortex/internal/agents"
)

// WhatsAppConfig configures the WhatsApp Business (Meta Cloud API) bot. The
// phone-number ID and access token come from the environment, never config.
type WhatsAppConfig struct {
	PhoneNumberID string // from env GUBERN_WA_PHONE_ID
	AccessToken   string // from env GUBERN_WA_TOKEN
	VerifyToken   string // webhook GET verification (hub.verify_token)
	AppSecret     string // for X-Hub-Signature-256 HMAC verification
	// AllowedNumbers lists the sender WhatsApp IDs (phone numbers, digits only)
	// whose messages reach the agent. Empty means allow none, mirroring
	// Telegram: a valid Meta signature proves Meta delivered a message, not
	// that its sender may drive the agent.
	AllowedNumbers []string
	BaseURL        string // override Graph API base (tests)
	Client         *http.Client
}

// InboundEnabled reports whether the inbound webhook can authenticate
// requests. Without an app secret it cannot, so the caller must not mount it.
func (c WhatsAppConfig) InboundEnabled() bool { return c.AppSecret != "" }

// InboundEnabled reports whether this bot's inbound webhook can authenticate.
func (wb *WhatsAppBot) InboundEnabled() bool { return wb.cfg.InboundEnabled() }

// NormalizeWhatsAppNumber strips everything but digits, so "+1 (555) 010-0000"
// and "15550100000" compare equal to the wa_id Meta sends in webhooks.
func NormalizeWhatsAppNumber(s string) string {
	var b strings.Builder
	for _, r := range s {
		if r >= '0' && r <= '9' {
			b.WriteRune(r)
		}
	}
	return b.String()
}

// WhatsAppBot is a WhatsApp Cloud API client + webhook handler.
type WhatsAppBot struct {
	inflight sync.WaitGroup // webhook messages still being handled
	cfg      WhatsAppConfig
	baseURL  string
	client   *http.Client
	// approvals, when set, decides approval buttons and /approve commands.
	approvals *ChannelApprovals
	// ident links numbers to people (pairing) and refuses revoked ones.
	ident    ChannelIdentity
	pairings pairLimiter
}

// SetIdentity connects the bot to the identity store (milestone F).
func (wb *WhatsAppBot) SetIdentity(ci ChannelIdentity) { wb.ident = ci }

// NewWhatsAppBot constructs the bot. It requires PhoneNumberID and AccessToken.
func NewWhatsAppBot(cfg WhatsAppConfig) (*WhatsAppBot, error) {
	if cfg.PhoneNumberID == "" || cfg.AccessToken == "" {
		return nil, fmt.Errorf("messaging: whatsapp requires phone number id and access token")
	}
	base := cfg.BaseURL
	if base == "" {
		base = "https://graph.facebook.com/v18.0/" + cfg.PhoneNumberID
	}
	client := cfg.Client
	if client == nil {
		client = &http.Client{Timeout: 10 * time.Second}
	}
	return &WhatsAppBot{cfg: cfg, baseURL: base, client: client}, nil
}

// post issues an authenticated POST with a JSON body to the given path under
// the phone-number base URL.
func (wb *WhatsAppBot) post(ctx context.Context, path string, payload any) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, wb.baseURL+path, bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+wb.cfg.AccessToken)
	resp, err := wb.client.Do(req)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return nil, fmt.Errorf("messaging: whatsapp %s: status %d: %s", path, resp.StatusCode, data)
	}
	return data, nil
}

// SendText sends a plain text message to the recipient phone number.
func (wb *WhatsAppBot) SendText(ctx context.Context, to, text string) error {
	text = CardSafeReply(text, 4000) // a card verbatim or not at all (doc 38 §13.24 R17-4)
	_, err := wb.post(ctx, "/messages", map[string]any{
		"messaging_product": "whatsapp",
		"to":                to,
		"type":              "text",
		"text":              map[string]any{"body": text},
	})
	return err
}

// SendImage uploads imageData and sends it as an image message with a caption.
func (wb *WhatsAppBot) SendImage(ctx context.Context, to string, imageData []byte, caption string) error {
	mediaID, err := wb.uploadMedia(ctx, imageData)
	if err != nil {
		return err
	}
	_, err = wb.post(ctx, "/messages", map[string]any{
		"messaging_product": "whatsapp",
		"to":                to,
		"type":              "image",
		"image":             map[string]any{"id": mediaID, "caption": caption},
	})
	return err
}

// uploadMedia uploads bytes to the /media endpoint and returns the media ID.
func (wb *WhatsAppBot) uploadMedia(ctx context.Context, data []byte) (string, error) {
	// The Cloud API media upload is multipart; for our purposes (and to keep
	// the fake server simple) we post the bytes and read back the returned id.
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, wb.baseURL+"/media", bytes.NewReader(data))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+wb.cfg.AccessToken)
	req.Header.Set("Content-Type", "application/octet-stream")
	resp, err := wb.client.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode >= 300 {
		return "", fmt.Errorf("messaging: whatsapp media upload: status %d: %s", resp.StatusCode, body)
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return "", err
	}
	return out.ID, nil
}

// verifySignature validates the X-Hub-Signature-256 header (HMAC-SHA256 of the
// raw body keyed by the app secret). It fails closed: with no app secret
// nothing can be verified, so nothing is accepted. The webhook route is public
// (no API key) and feeds the agent runtime, so accepting unsigned requests
// would let anyone on the network drive the agent.
func (wb *WhatsAppBot) verifySignature(body []byte, header string) bool {
	if wb.cfg.AppSecret == "" {
		return false
	}
	const prefix = "sha256="
	if len(header) <= len(prefix) || header[:len(prefix)] != prefix {
		return false
	}
	mac := hmac.New(sha256.New, []byte(wb.cfg.AppSecret))
	mac.Write(body)
	want := hex.EncodeToString(mac.Sum(nil))
	got := header[len(prefix):]
	return hmac.Equal([]byte(want), []byte(got))
}

// whatsappInbound is the subset of the webhook POST payload we consume.
type whatsappInbound struct {
	Entry []struct {
		Changes []struct {
			Value struct {
				Messages []struct {
					From string `json:"from"`
					Text struct {
						Body string `json:"body"`
					} `json:"text"`
					// Interactive carries a button press (approval buttons).
					Interactive struct {
						ButtonReply struct {
							ID string `json:"id"`
						} `json:"button_reply"`
					} `json:"interactive"`
				} `json:"messages"`
			} `json:"value"`
		} `json:"changes"`
	} `json:"entry"`
}

// HandleWebhook returns the http.Handler for the WhatsApp webhook. GET performs
// Meta's verification handshake; POST verifies the HMAC signature, extracts
// inbound messages, submits them to the runtime, and replies.
func (wb *WhatsAppBot) HandleWebhook(runtime *agents.Runtime) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			wb.handleVerification(w, r)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if err != nil {
			http.Error(w, "read error", http.StatusBadRequest)
			return
		}
		if !wb.verifySignature(body, r.Header.Get("X-Hub-Signature-256")) {
			http.Error(w, "invalid signature", http.StatusUnauthorized)
			return
		}
		var in whatsappInbound
		if err := json.Unmarshal(body, &in); err != nil {
			http.Error(w, "bad payload", http.StatusBadRequest)
			return
		}
		// Answer the webhook first and handle the messages after, in order:
		// Meta re-delivers a slow webhook, which submitted long replies twice,
		// and an /agent run stops if its caller's connection drops.
		var msgs []whatsappMessageRef
		for _, e := range in.Entry {
			for _, c := range e.Changes {
				for _, m := range c.Value.Messages {
					msgs = append(msgs, whatsappMessageRef{from: m.From, text: m.Text.Body, button: m.Interactive.ButtonReply.ID})
				}
			}
		}
		if len(msgs) > 0 {
			ctx := context.WithoutCancel(r.Context())
			wb.inflight.Add(1)
			go func() {
				defer wb.inflight.Done()
				for _, m := range msgs {
					if m.button != "" {
						wb.handleButton(ctx, m.from, m.button)
						continue
					}
					wb.dispatch(ctx, runtime, m.from, m.text)
				}
			}()
		}
		w.WriteHeader(http.StatusOK)
	})
}

// handleVerification answers Meta's GET verification challenge. An empty
// configured token matches nothing (otherwise "hub.verify_token=" would pass),
// and the echoed challenge is served as plain text with sniffing disabled so a
// crafted challenge can't be rendered as HTML on the API origin.
func (wb *WhatsAppBot) handleVerification(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	want := wb.cfg.VerifyToken
	got := q.Get("hub.verify_token")
	if want != "" && q.Get("hub.mode") == "subscribe" &&
		subtle.ConstantTimeCompare([]byte(got), []byte(want)) == 1 {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.Header().Set("X-Content-Type-Options", "nosniff")
		_, _ = io.WriteString(w, q.Get("hub.challenge"))
		return
	}
	http.Error(w, "verification failed", http.StatusForbidden)
}

// senderAllowed reports whether from is on the allow-list (empty = none).
func (wb *WhatsAppBot) senderAllowed(from string) bool {
	from = NormalizeWhatsAppNumber(from)
	if from == "" {
		return false
	}
	// Revocation wins over the allow-list; a paired number is let in.
	if wb.ident.revoked("whatsapp", from) {
		return false
	}
	if wb.ident.linked("whatsapp", from) {
		return true
	}
	for _, n := range wb.cfg.AllowedNumbers {
		if NormalizeWhatsAppNumber(n) == from {
			return true
		}
	}
	return false
}

// dispatch submits text to the runtime and replies to the sender. Senders not
// on the allow-list are dropped without a reply, so the bot doesn't confirm it
// exists to strangers.
// whatsappMessageRef is one inbound message to dispatch.
type whatsappMessageRef struct{ from, text, button string }

// SetApprovals lets the bot decide approvals: button presses and
// "/approve <id>" / "/reject <id>" from an allowed sender become decisions by
// whatsapp:<number> through the shared approval service.
func (wb *WhatsAppBot) SetApprovals(c *ChannelApprovals) { wb.approvals = c }

// handleButton applies an approval button press from an allowed sender.
func (wb *WhatsAppBot) handleButton(ctx context.Context, from, id string) {
	if wb.approvals == nil || !wb.senderAllowed(from) {
		return
	}
	approvalID, approve, ok := parseDecision(id)
	if !ok {
		return
	}
	reply := wb.approvals.Decide(ctx, "whatsapp", NormalizeWhatsAppNumber(from), "", approvalID, approve)
	_ = wb.SendText(ctx, from, reply)
}

// approvalCommand handles "/approve [id]" and "/reject [id]"; ok is false for
// any other text.
func (wb *WhatsAppBot) approvalCommand(ctx context.Context, from, text string) (string, bool) {
	cmd, arg, _ := strings.Cut(strings.TrimSpace(text), " ")
	cmd = strings.ToLower(cmd)
	if cmd != "/approve" && cmd != "/reject" {
		return "", false
	}
	if wb.approvals == nil {
		return "Approvals are not available.", true
	}
	arg = strings.TrimSpace(arg)
	if arg != "" && !validApprovalID(arg) {
		return "Usage: " + cmd + " [approval id]", true
	}
	return wb.approvals.Decide(ctx, "whatsapp", NormalizeWhatsAppNumber(from), "whatsapp:"+from, arg, cmd == "/approve"), true
}

func (wb *WhatsAppBot) dispatch(ctx context.Context, runtime *agents.Runtime, from, text string) {
	if text == "" || from == "" {
		return
	}
	// "/pair <code>" works from any number: the code is the credential.
	if code, ok := pairCommand(text); ok {
		n := NormalizeWhatsAppNumber(from)
		if n != "" {
			_ = wb.SendText(ctx, from, handlePair(ctx, wb.ident, &wb.pairings, "whatsapp", n, code))
		}
		return
	}
	if runtime == nil || !wb.senderAllowed(from) {
		return
	}
	if reply, ok := wb.approvalCommand(ctx, from, text); ok {
		_ = wb.SendText(ctx, from, reply)
		return
	}
	ch, err := runtime.Submit(runtime.ChannelContextFor(ctx, "whatsapp", from), text, "whatsapp:"+from)
	if err != nil {
		_ = wb.SendText(ctx, from, "⚠️ "+err.Error())
		return
	}
	var resp string
	for chunk := range ch {
		resp += chunk
	}
	if resp != "" {
		_ = wb.SendText(ctx, from, resp)
	}
}

// WhatsAppCard is how WhatsApp shows card text for approval id: the
// verbatim body sent with buttons, or the notice sent instead, without.
func WhatsAppCard(text, id string) (body, notice string) {
	v, ok := Verbatim(text)
	switch {
	case !ok:
		return "", NotShownHere(id)
	case len(v) > 1000:
		return "", TooLongForChannel(id)
	}
	return v, ""
}

// SendApprovalRequest sends an interactive button message (Approve / Reject)
// for approval id; the buttons come back as "approve:<id>" / "reject:<id>".
func (wb *WhatsAppBot) SendApprovalRequest(ctx context.Context, to, description, id string) error {
	// WhatsApp caps an interactive body at 1024 characters.
	// A card is never cut (doc 38 §13.19 R12-1): too long for an
	// interactive body, it goes as plain text without buttons and points to
	// where it can be read whole.
	// Verbatim (a code block, where WhatsApp applies no formatting; doc 38
	// §13.20 R13-1), or without buttons.
	description, notice := WhatsAppCard(description, id)
	if notice != "" {
		return wb.SendText(ctx, to, notice)
	}
	_, err := wb.post(ctx, "/messages", map[string]any{
		"messaging_product": "whatsapp",
		"to":                to,
		"type":              "interactive",
		"interactive": map[string]any{
			"type": "button",
			"body": map[string]any{"text": description},
			"action": map[string]any{
				"buttons": []map[string]any{
					{"type": "reply", "reply": map[string]any{"id": "approve:" + id, "title": "Approve"}},
					{"type": "reply", "reply": map[string]any{"id": "reject:" + id, "title": "Reject"}},
				},
			},
		},
	})
	return err
}
