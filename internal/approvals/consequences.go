package approvals

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
)

// Consequence is one thing an action will do that a person deciding it
// must know (R15, UX spec §4): a chip on the phone's summary screen and a
// plain sentence on Review. It is computed by the server from the tool and
// its arguments when the approval is created, never from the model's text,
// so a model can't add, soften or remove one.
type Consequence struct {
	Code     string `json:"code"`
	Label    string `json:"label"`
	Sentence string `json:"sentence"`
}

// Review reasons: the phone's slider stays disabled until Review has been
// opened (UX §4.1, decision D-UX1). A truncated target is the client's to
// add (only it knows what fits).
const (
	ReviewSeveralFiles = "changes-several-files"
	ReviewGrant        = "asks-for-grant"
)

// ConsequencesOf computes an action's consequences and the reasons Review
// must be opened before approving.
func ConsequencesOf(a Action) ([]Consequence, []string) {
	tool := strings.ToLower(a.Tool)
	var out []Consequence
	var review []string
	add := func(code, label, sentence string) {
		for _, c := range out {
			if c.Code == code {
				return
			}
		}
		out = append(out, Consequence{Code: code, Label: label, Sentence: sentence})
	}
	files := changedFiles(tool, a.Params)

	switch {
	case tool == "run_terminal" || tool == "run_command" || tool == "devops" || tool == "shell":
		add("runs-command", "Runs a command",
			"It runs a program. What the program does isn't limited to what its command line shows.")
	case tool == "node_run":
		machine, _ := a.Params["node"].(string)
		add("runs-command", "Runs a command",
			"It runs a program. What the program does isn't limited to what its command line shows.")
		add("other-machine", "Another machine", "It runs on the node "+strconv.Quote(machine)+", not on this computer.")
	case tool == "git_push" || tool == "push":
		add("leaves-machine", "Leaves this machine", "It sends commits to a remote repository.")
		add("uses-network", "Uses the network", "It connects to the remote over the network.")
	case tool == "git_commit":
		add("changes-repository", "Commits", "It records a commit in the repository (not pushed).")
	case tool == "delete_file" || tool == "delete":
		add("irreversible", "Irreversible", "It deletes files. Undo may not bring them back.")
	case tool == "network_access":
		add("uses-network", "Uses the network", "It lets the run's commands reach the network.")
		add("grant", "Grants access", "It widens what the run may do for the rest of the run.")
		review = append(review, ReviewGrant)
	case tool == "web_fetch" || tool == "http_get" || tool == "research" || tool == "run_pipeline" || tool == "browse" || strings.HasPrefix(tool, "browser_"):
		add("uses-network", "Uses the network", "It fetches from or acts on a site over the network.")
		if strings.HasPrefix(tool, "browser_") && tool != "browser_snapshot" && tool != "browser_inspect" && tool != "browser_close" {
			add("acts-on-site", "Acts on a website", "It clicks, types or navigates in a browser session, as you.")
		}
	case tool == "skill_install" || tool == "ollama_pull" || tool == "mcp_enable" || tool == "exe_upgrade" || strings.Contains(tool, "install"):
		add("installs-software", "Installs software", "It adds software that Gubern or its agents will run.")
		if tool == "ollama_pull" || tool == "skill_install" {
			add("uses-network", "Uses the network", "It downloads from the network.")
		}
		if tool == "mcp_enable" {
			add("third-party", "Third-party code", "It starts a connector whose code decides what its tools do.")
		}
	case tool == "ollama_remove":
		add("irreversible", "Irreversible", "It removes a local model; getting it back means downloading it again.")
	case tool == "config_change" || tool == "audit_key_rotate":
		add("changes-gubern", "Changes Gubern", "It changes Gubern's own configuration or keys, through the maintenance service.")
	case tool == "restore_checkpoint":
		add("replaces-files", "Replaces files", "It puts files back to an earlier checkpoint, replacing their current contents.")
	case strings.HasPrefix(tool, "mcp__") || strings.HasPrefix(tool, "mcp_"):
		add("third-party", "Third-party tool", "It runs a connector's tool; the connector's code decides what happens.")
	}
	if files > 0 {
		label := "Changes 1 file"
		if files > 1 {
			label = fmt.Sprintf("Changes %d files", files)
			review = append(review, ReviewSeveralFiles)
		}
		add("changes-files", label, "It writes, moves or patches files in the workspace.")
	}
	if tool == "move_file" || tool == "rename_file" {
		if ow, _ := a.Params["overwrite"].(bool); ow {
			add("irreversible", "Replaces a file", "It overwrites an existing file at the destination.")
		}
	}
	return out, review
}

// changedFiles counts the files a file tool changes (0 for other tools).
func changedFiles(tool string, params map[string]any) int {
	switch tool {
	case "write_file", "edit_file", "create_file", "undo", "undo_last":
		return 1
	case "move_file", "rename_file":
		return 2
	case "apply_patch":
		patch, _ := params["patch"].(string)
		n := 0
		for _, line := range strings.Split(patch, "\n") {
			if strings.HasPrefix(line, "+++ ") {
				n++
			}
		}
		if n == 0 {
			return 1
		}
		return n
	case "create_project":
		return 2 // a project is several files
	}
	return 0
}

// encodeConsequences is the stored form (one JSON column); "" for none.
func encodeConsequences(c []Consequence, review []string, node *NodeRef) string {
	if len(c) == 0 && len(review) == 0 && node == nil {
		return ""
	}
	b, err := json.Marshal(storedConsequences{C: c, R: review, N: node})
	if err != nil {
		return ""
	}
	return string(b)
}

// decodeConsequences reads the stored form; an approval from before R15 has
// none (an empty list, never nil, so clients see "[]").
func decodeConsequences(s string) ([]Consequence, []string, *NodeRef) {
	var st storedConsequences
	if s != "" {
		_ = json.Unmarshal([]byte(s), &st)
	}
	if st.C == nil {
		st.C = []Consequence{}
	}
	return st.C, st.R, st.N
}

// NodeRef names an execution node.
type NodeRef struct {
	Name string `json:"name"`
	ID   string `json:"id"`
}

// nodeOf is the node a node_run action runs on, from the parameters the tool
// bound to the call.
func nodeOf(a Action) *NodeRef {
	if a.Tool != "node_run" {
		return nil
	}
	name, _ := a.Params["node"].(string)
	id, _ := a.Params["node_id"].(string)
	return &NodeRef{Name: name, ID: id}
}

type storedConsequences struct {
	C []Consequence `json:"c"`
	R []string      `json:"r,omitempty"`
	N *NodeRef      `json:"n,omitempty"`
}
