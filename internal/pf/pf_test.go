package pf

import (
	"context"
	"strings"
	"testing"

	"skybridge/internal/config"
)

type recordedCall struct {
	stdin string
	cmd   string
}

type fakePFRunner struct {
	calls []recordedCall
}

func (f *fakePFRunner) Run(_ context.Context, stdin, name string, args ...string) (string, error) {
	cmd := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, recordedCall{stdin: stdin, cmd: cmd})
	switch cmd {
	case "sysctl -n net.inet.ip.forwarding":
		return "0\n", nil
	case "pfctl -E":
		return "pf enabled\nToken : 123456789012345\n", nil
	default:
		return "", nil
	}
}

func TestRenderRulesNAT(t *testing.T) {
	rules, err := RenderRules(RuleSpec{
		Anchor:            "com.apple/skybridge",
		USBInterface:      "en7",
		UpstreamInterface: "en0",
		SubnetCIDR:        "10.188.0.0/24",
		HostIP:            "10.188.0.1",
		MinTTL:            65,
		Mode:              config.ModeNAT,
	})
	if err != nil {
		t.Fatalf("RenderRules failed: %v", err)
	}
	for _, want := range []string{
		"scrub in on en7 all min-ttl 65",
		"nat on en0 inet from 10.188.0.0/24 to any -> (en0)",
		"pass quick on en7 inet all keep state",
	} {
		if !strings.Contains(rules, want) {
			t.Fatalf("missing %q in rules:\n%s", want, rules)
		}
	}
}

func TestRenderRulesProxyOnly(t *testing.T) {
	rules, err := RenderRules(RuleSpec{
		Anchor:       "com.apple/skybridge",
		USBInterface: "en7",
		SubnetCIDR:   "10.188.0.0/24",
		HostIP:       "10.188.0.1",
		Mode:         config.ModeProxy,
	})
	if err != nil {
		t.Fatalf("RenderRules proxy failed: %v", err)
	}
	if strings.Contains(rules, "nat on") {
		t.Fatalf("proxy-only rules must not include nat:\n%s", rules)
	}
	if !strings.Contains(rules, "block drop in quick on en7 inet from 10.188.0.0/24 to any") {
		t.Fatalf("expected drop rule for non-local traffic:\n%s", rules)
	}
}

func TestRenderRulesTetheredScrubOnly(t *testing.T) {
	rules, err := RenderRules(RuleSpec{
		Anchor:            "com.apple/skybridge",
		UpstreamInterface: "en0",
		MinTTL:            65,
		TetheredScrubOnly: true,
	})
	if err != nil {
		t.Fatalf("RenderRules tethered scrub failed: %v", err)
	}
	if !strings.Contains(rules, "scrub out on en0 all min-ttl 64") {
		t.Fatalf("expected egress min-ttl 64 scrub rule:\n%s", rules)
	}
	if strings.Contains(rules, "nat on") {
		t.Fatalf("tethered scrub-only must not duplicate nat:\n%s", rules)
	}
}

func TestManagerApplyAndTeardown(t *testing.T) {
	fr := &fakePFRunner{}
	mgr := &Manager{Runner: fr, anchor: "com.apple/skybridge"}

	err := mgr.Apply(context.Background(), RuleSpec{
		USBInterface:      "en7",
		UpstreamInterface: "en0",
		SubnetCIDR:        "10.188.0.0/24",
		HostIP:            "10.188.0.1",
		MinTTL:            65,
		Mode:              config.ModeNAT,
	})
	if err != nil {
		t.Fatalf("Apply failed: %v", err)
	}
	if !mgr.Active() {
		t.Fatal("expected manager to be active")
	}

	if err := mgr.Teardown(context.Background()); err != nil {
		t.Fatalf("Teardown failed: %v", err)
	}
	if mgr.Active() {
		t.Fatal("expected manager to be inactive after teardown")
	}

	var cmds []string
	for _, c := range fr.calls {
		cmds = append(cmds, c.cmd)
	}
	joined := strings.Join(cmds, "\n")
	for _, want := range []string{
		"sysctl -w net.inet.ip.forwarding=1",
		"pfctl -E",
		"pfctl -a com.apple/skybridge -f -",
		"pfctl -a com.apple/skybridge -F all",
		"pfctl -X 123456789012345",
		"sysctl -w net.inet.ip.forwarding=0",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("expected command %q in sequence:\n%s", want, joined)
		}
	}
}
