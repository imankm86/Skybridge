package sysproxy

import (
	"context"
	"strings"
	"testing"
)

type fakeCall struct {
	cmd   string
	stdin string
}

type fakeRunner struct {
	calls   []fakeCall
	outputs map[string]string
}

func (f *fakeRunner) Run(_ context.Context, stdin, name string, args ...string) (string, error) {
	cmd := name + " " + strings.Join(args, " ")
	f.calls = append(f.calls, fakeCall{cmd: cmd, stdin: stdin})
	return f.outputs[cmd], nil
}

func TestSysProxyApplyAndRestore(t *testing.T) {
	fr := &fakeRunner{
		outputs: map[string]string{
			"networksetup -listallnetworkservices":  "An asterisk (*) denotes that a network service is disabled.\nWi-Fi\n*Disabled Port\n",
			"networksetup -getwebproxy Wi-Fi":       "Enabled: No\nServer: \nPort: 0\n",
			"networksetup -getsecurewebproxy Wi-Fi": "Enabled: Yes\nServer: corp.local\nPort: 3128\n",
			"networksetup -getsocksfirewallproxy Wi-Fi": "Enabled: No\nServer: \nPort: 0\n",
			"scutil --proxy": "<dictionary> {\n  FTPPassive : 1\n}\n",
		},
	}

	mgr := &Manager{Runner: fr}
	ctx := context.Background()

	if err := mgr.Apply(ctx, "127.0.0.1", 10888); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !mgr.Active() || !mgr.scutilApplied {
		t.Fatalf("expected active + scutil fallback when global proxy absent")
	}

	if err := mgr.Restore(ctx); err != nil {
		t.Fatalf("Restore: %v", err)
	}
	if mgr.Active() {
		t.Fatal("expected inactive after restore")
	}

	var cmds []string
	for _, c := range fr.calls {
		cmds = append(cmds, c.cmd)
	}
	joined := strings.Join(cmds, "\n")
	for _, want := range []string{
		"networksetup -setwebproxy Wi-Fi 127.0.0.1 10888",
		"networksetup -setsecurewebproxy Wi-Fi 127.0.0.1 10888",
		"networksetup -setsocksfirewallproxy Wi-Fi 127.0.0.1 10888",
		"networksetup -setwebproxystate Wi-Fi off",
		"networksetup -setsecurewebproxy Wi-Fi corp.local 3128",
		"networksetup -setsecurewebproxystate Wi-Fi on",
		"networksetup -setsocksfirewallproxystate Wi-Fi off",
	} {
		if !strings.Contains(joined, want) {
			t.Fatalf("missing expected command %q in:\n%s", want, joined)
		}
	}
}
