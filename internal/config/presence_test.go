package config

import "testing"

// At-PC confirmation is off unless the owner turns it on, and its listener
// can only be IPv4 loopback.
func TestPresenceConfig(t *testing.T) {
	cfg, err := Load(writeConfig(t, validConfig))
	if err != nil {
		t.Fatal(err)
	}
	if p := cfg.Security.Presence; p.Enabled || p.Listen != "127.0.0.1:9091" || p.AllowBackupEligible {
		t.Fatalf("defaults = %+v", p)
	}
	cfg, err = Load(writeConfig(t, validConfig+"\nsecurity: presence: {enabled: true, listen: \"127.0.0.1:9191\"}\n"))
	if err != nil || !cfg.Security.Presence.Enabled || cfg.Security.Presence.Listen != "127.0.0.1:9191" {
		t.Fatalf("enabled = %+v %v", cfg.Security.Presence, err)
	}
	for _, bad := range []string{"0.0.0.0:9091", ":9091", "localhost:9091", "[::1]:9091", "192.168.1.5:9091", "127.0.0.10:9091"} {
		if _, err := Load(writeConfig(t, validConfig+"\nsecurity: presence: listen: \""+bad+"\"\n")); err == nil {
			t.Errorf("listen %q accepted", bad)
		}
	}
}
