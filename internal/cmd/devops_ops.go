package cmd

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/sandeepbollavaram/vortex/internal/agents"
	"github.com/sandeepbollavaram/vortex/internal/devops"
)

// devopsOps implements agents.DevOpsOps over the DevOps agent (R3 G-1): the
// typed devops_* tools call the agent's operations directly instead of the
// keyword-matching Handle.
type devopsOps struct {
	agent *devops.DevOpsAgent
}

// devopsMutating names the operations that change the server.
var devopsMutating = map[string]bool{
	"devops_restart_service": true,
	"devops_install_package": true,
	"devops_add_nginx_site":  true,
	"devops_enable_ssl":      true,
	"devops_run_command":     true,
}

// errDevOpsNotApproved: a server-changing operation arrived without the
// decision point's approval. The typed path never falls back to another
// approval route.
var errDevOpsNotApproved = errors.New("devops: this operation changes the server and was not approved")

// DevOps runs one typed operation. A server-changing operation runs only
// when call.Approved is set (the decision point approved this exact call);
// it then carries that approval so the agent doesn't ask a second time.
func (d devopsOps) DevOps(ctx context.Context, call agents.DevOpsCall) (string, error) {
	if devopsMutating[call.Op] {
		if !call.Approved {
			return "", errDevOpsNotApproved
		}
		ctx = devops.WithPreApproval(ctx)
	}
	a := call.Args
	switch call.Op {
	case "devops_system_info":
		return d.agent.SystemInfoText(ctx)
	case "devops_list_containers":
		return d.agent.ContainersText(ctx)
	case "devops_container_logs":
		return d.agent.ContainerLogs(ctx, a["name"], logLines(a["lines"]))
	case "devops_restart_service":
		return d.agent.RestartService(ctx, a["service"], call.Emit)
	case "devops_install_package":
		return d.agent.InstallPackage(ctx, a["package"], call.Emit)
	case "devops_add_nginx_site":
		return d.agent.AddNginxSite(ctx, a["domain"], a["upstream"], call.Emit)
	case "devops_enable_ssl":
		return d.agent.EnableSSL(ctx, a["domain"], a["email"], call.Emit)
	case "devops_run_command":
		return d.agent.RunCommand(ctx, a["command"], call.Emit)
	default:
		return "", fmt.Errorf("devops: unknown operation %q", call.Op)
	}
}

// logLines parses the requested number of log lines: default 100, at most
// 1000, at least 1.
func logLines(s string) int {
	n, err := strconv.Atoi(s)
	switch {
	case err != nil || n <= 0:
		return 100
	case n > 1000:
		return 1000
	default:
		return n
	}
}
