package agentevents

// BrowserInfo is the browser-specific part of a browser_step event (doc 37
// §5): which session, which action, on what, and what happened. With the
// event's RunID, Tool and At it is the action's record.
type BrowserInfo struct {
	Session     string `json:"session"`
	ActionID    string `json:"action_id,omitempty"`
	Action      string `json:"action"`
	Actor       string `json:"actor,omitempty"`
	URL         string `json:"url,omitempty"`
	Origin      string `json:"origin,omitempty"`
	Target      string `json:"target,omitempty"`
	Coordinates bool   `json:"by_coordinates,omitempty"`
	Class       string `json:"class,omitempty"`    // observation, interaction, consequential
	Approval    string `json:"approval,omitempty"` // not-required, pending, approved
	Result      string `json:"result"`             // observed, previewed, executed, refused, stale, failed, closed
	NewOrigin   string `json:"new_origin,omitempty"`
	Transmits   bool   `json:"may_transmit,omitempty"`
	Detail      string `json:"detail,omitempty"`
}
