package config

import "testing"

// agents.legacy_dispatch (R3 G-5) defaults to false, the one engine, and
// can be turned on as a temporary compatibility setting.
func TestAgentsLegacyDispatch(t *testing.T) {
	cfg, err := Load(writeConfig(t, validConfig))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agents.Legacy() {
		t.Fatal("legacy_dispatch should default to false (G-5)")
	}
	on, err := Load(writeConfig(t, validConfig+"\nagents: legacy_dispatch: true\n"))
	if err != nil {
		t.Fatal(err)
	}
	if !on.Agents.Legacy() {
		t.Fatal("legacy_dispatch: true was ignored")
	}
	if (Agents{}).Legacy() {
		t.Fatal("a Go-built config (nil) must mean the default, false")
	}
}

// agents.default_mode (decision D17): Assist, autonomy level L1, unless set;
// only the three modes are accepted.
func TestAgentsDefaultMode(t *testing.T) {
	cfg, err := Load(writeConfig(t, validConfig))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agents.DefaultMode != "assist" {
		t.Fatalf("default_mode default = %q, want assist (D17)", cfg.Agents.DefaultMode)
	}
	a, err := Load(writeConfig(t, validConfig+"\nagents: default_mode: \"operate\"\n"))
	if err != nil || a.Agents.DefaultMode != "operate" {
		t.Fatalf("operate = %q %v", a.Agents.DefaultMode, err)
	}
	if _, err := Load(writeConfig(t, validConfig+"\nagents: default_mode: \"admin\"\n")); err == nil {
		t.Fatal("an unknown mode was accepted")
	}
}

// agents.channel_mode and channel_modes (decision D17): channel messages run
// in Assist unless configured, per channel if needed; unknown channels and
// modes are refused.
func TestAgentsChannelModes(t *testing.T) {
	cfg, err := Load(writeConfig(t, validConfig))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agents.ChannelMode != "assist" || len(cfg.Agents.ChannelModes) != 0 {
		t.Fatalf("defaults = %q %v, want assist and no overrides", cfg.Agents.ChannelMode, cfg.Agents.ChannelModes)
	}
	a, err := Load(writeConfig(t, validConfig+"\nagents: channel_modes: telegram: \"operate\"\n"))
	if err != nil || a.Agents.ChannelModes["telegram"] != "operate" || a.Agents.ChannelMode != "assist" {
		t.Fatalf("override = %v %q %v", a.Agents.ChannelModes, a.Agents.ChannelMode, err)
	}
	for _, bad := range []string{
		"\nagents: channel_mode: \"root\"\n",
		"\nagents: channel_modes: telegarm: \"operate\"\n",
		"\nagents: channel_modes: slack: \"admin\"\n",
	} {
		if _, err := Load(writeConfig(t, validConfig+bad)); err == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

// Owner decision Q-4: the canonical autonomy-level fields win over the mode
// aliases; only L1 and L2 are accepted.
func TestAgentsAutonomyLevels(t *testing.T) {
	cfg, err := Load(writeConfig(t, validConfig+"\nagents: { default_autonomy_level: \"L2\", channel_autonomy_level: \"L1\", channel_mode: \"operate\" }\n"))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agents.EffectiveDefaultMode() != "operate" || cfg.Agents.EffectiveChannelMode() != "assist" {
		t.Fatalf("effective = %q %q", cfg.Agents.EffectiveDefaultMode(), cfg.Agents.EffectiveChannelMode())
	}
	plain, _ := Load(writeConfig(t, validConfig))
	if plain.Agents.EffectiveDefaultMode() != "assist" || plain.Agents.EffectiveChannelMode() != "assist" {
		t.Fatal("without levels the mode defaults (assist, D17) must apply")
	}
	for _, bad := range []string{"L0", "L3", "L4", "L9"} {
		if _, err := Load(writeConfig(t, validConfig+"\nagents: default_autonomy_level: \""+bad+"\"\n")); err == nil {
			t.Errorf("accepted default_autonomy_level %s", bad)
		}
	}
}
