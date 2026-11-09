package cmd

import (
	"context"
	"io"
	"log/slog"
	"strings"
	"testing"

	"github.com/sandeepbollavaram/vortex/internal/config"
)

// Cluster mode signs forwarded writes with the cluster secret, so it must not
// start without a valid one; single-node mode doesn't need it.
func TestBuildCluster_NeedsAValidSecret(t *testing.T) {
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	multi := &config.Config{}
	multi.Cluster.Name = "c"
	multi.Cluster.Nodes = []string{"10.0.0.1", "10.0.0.2"}

	for name, v := range map[string]string{
		"missing":   "",
		"not hex":   strings.Repeat("zz", 32),
		"too short": strings.Repeat("ab", 16),
	} {
		t.Setenv("GUBERN_CLUSTER_SECRET", v)
		if m, err := buildCluster(context.Background(), multi, log, nil); err == nil || m != nil {
			t.Errorf("%s secret: cluster started (err %v)", name, err)
		} else if !strings.Contains(err.Error(), "GUBERN_CLUSTER_SECRET") {
			t.Errorf("%s secret: error doesn't name the variable: %v", name, err)
		}
	}

	t.Setenv("GUBERN_CLUSTER_SECRET", "")
	single := &config.Config{}
	single.Cluster.Name = "c"
	if m, err := buildCluster(context.Background(), single, log, nil); err != nil || m != nil {
		t.Errorf("single node: manager %v, err %v; want neither", m, err)
	}
}
