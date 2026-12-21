package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"testing/synctest"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"tailscale.com/client/local"
	"tailscale.com/health"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/prober"
	"tailscale.com/tsconst"
	"tailscale.com/tstest"
	"tailscale.com/tstime"
	"tailscale.com/types/views"
)

func TestBindChecksTLS(t *testing.T) {
	t.Parallel()
	clk := tstest.NewClock(tstest.ClockOpts{
		Start:            time.Time{},
		Step:             0,
		TimerChannelSize: 0,
		FollowRealTime:   false,
	})
	resolver := newTSResolver(clk, nil, func(context.Context) (*ipnstate.Status, error) {
		return &ipnstate.Status{}, nil
	})
	wired := &app{
		cfg: nil, env: nil, log: nil, clock: clk, pub: nil, stdout: nil,
		socket: "", listen: "", ui: false, once: false,
		dynamic: nil, uiRoutes: nil, silences: nil, degrade: nil, registry: nil,
		resolver: resolver, presence: nil, class: nil, learner: nil,
		alerts: nil, notify: nil, metrics: nil,
		collector: CollectorInfo{Name: "", TailscaleIP: ""},
		watch:     nil, probeMu: sync.Mutex{}, probes: nil,
	}
	target := &Target{
		Dynamic: false, Name: "nas", Addr: "nas", Checks: []check{
			tlsCheck{port: 443, window: 0, windowRaw: "", severity: "", clock: nil, resolver: nil, roots: nil},
			tspingCheck{resolver: nil},
			keyExpiryCheck{window: 0, windowRaw: "", severity: "", clock: nil, resolver: nil},
		},
		Site: "", Severity: "", Parent: "", InsecureTLS: false, HTTPHeaders: nil,
		Interval: 0, Timeout: 0, FailThreshold: 0, RecoverThreshold: 0,
		FlapLimit: 0, FlapWindow: 0, Network: "", Implicit: false,
		StableID: "", NodeID: 0, Route: "",
	}
	wired.bindChecks(target)
	got := target.Checks[0].(tlsCheck)
	if got.clock != clk || got.resolver != resolver {
		t.Fatalf("clock %v resolver %v", got.clock != nil, got.resolver != nil)
	}
	if target.Checks[1].(tspingCheck).resolver != resolver {
		t.Fatal("tsping resolver was not set")
	}
	gotKey := target.Checks[2].(keyExpiryCheck)
	if gotKey.clock != clk || gotKey.resolver != resolver {
		t.Fatalf("key-expiry clock %v resolver %v", gotKey.clock != nil, gotKey.resolver != nil)
	}

	local := &app{
		cfg: nil, env: nil, log: nil, clock: clk, pub: nil, stdout: nil,
		socket: "", listen: "", ui: false, once: false,
		dynamic: nil, uiRoutes: nil, silences: nil, degrade: nil, registry: nil,
		resolver: nil, presence: nil, class: nil, learner: nil,
		alerts: nil, notify: nil, metrics: nil,
		collector: CollectorInfo{Name: "", TailscaleIP: ""},
		watch:     nil, probeMu: sync.Mutex{}, probes: nil,
	}
	bare := &Target{
		Dynamic: false,
		Name:    "web",
		Addr:    "web.example",
		Checks: []check{
			tlsCheck{port: 443, window: 0, windowRaw: "", severity: "", clock: nil, resolver: nil, roots: nil},
		},
		Site:             "",
		Severity:         "",
		Parent:           "",
		InsecureTLS:      false,
		HTTPHeaders:      nil,
		Interval:         0,
		Timeout:          0,
		FailThreshold:    0,
		RecoverThreshold: 0,
		FlapLimit:        0,
		FlapWindow:       0,
		Network:          "",
		Implicit:         false,
		StableID:         "",
		NodeID:           0,
		Route:            "",
	}
	local.bindChecks(bare)
	unwired := bare.Checks[0].(tlsCheck)
	if unwired.clock != clk || unwired.resolver != nil {
		t.Fatalf("local clock %v resolver %v", unwired.clock != nil, unwired.resolver != nil)
	}
}

func TestBoundTLSCheckUsesAppClock(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clk := tstest.NewClock(tstest.ClockOpts{
		Start:            start,
		Step:             0,
		TimerChannelSize: 0,
		FollowRealTime:   false,
	})
	ca := newTestCA(t, start.Add(-48*time.Hour), start.Add(365*24*time.Hour))
	env := startTLS(t, ca.leaf(t, "web.example.ts.net", start.Add(-time.Hour), start.Add(6*24*time.Hour)))
	local := &app{
		cfg: nil, env: nil, log: nil, clock: clk, pub: nil, stdout: nil,
		socket: "", listen: "", ui: false, once: false,
		dynamic: nil, uiRoutes: nil, silences: nil, degrade: nil, registry: nil,
		resolver: nil, presence: nil, class: nil, learner: nil,
		alerts: nil, notify: nil, metrics: nil,
		collector: CollectorInfo{Name: "", TailscaleIP: ""},
		watch:     nil, probeMu: sync.Mutex{}, probes: nil,
	}
	target := tlsTarget("web.example.ts.net", false)
	target.Checks = []check{mustCheck(t, "tls:443")}
	local.bindChecks(target)
	bound := target.Checks[0].(tlsCheck)
	bound.roots = ca.pool
	_, err := bound.Run(context.Background(), env, target)
	if err == nil || !strings.Contains(err.Error(), "certificate expires") {
		t.Fatalf("err %v, want certificate expires", err)
	}
}

func TestVersionAndCheckConfig(t *testing.T) {
	t.Parallel()
	var stdout, stderr bytes.Buffer
	if code := run([]string{"--version"}, &stdout, &stderr); code != 0 {
		t.Fatalf("code %d stderr %s", code, stderr.String())
	}
	if strings.TrimSpace(stdout.String()) == "" {
		t.Fatal("empty version")
	}

	dir := t.TempDir()
	ok := filepath.Join(dir, "ok.yaml")
	if err := os.WriteFile(ok, []byte("targets: [{name: a, addr: 10.0.0.1, checks: [icmp]}]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"check-config", "--config", ok}, &stdout, &stderr); code != 0 {
		t.Fatalf("code %d stderr %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "a interval=30s timeout=5s") ||
		!strings.Contains(stdout.String(), "checks=icmp") ||
		!strings.Contains(stdout.String(), "route=none sinks=none") {
		t.Fatalf("stdout %s", stdout.String())
	}

	bad := filepath.Join(dir, "bad.yaml")
	if err := os.WriteFile(bad, []byte("targets: [{name: a, checks: [icmp]}]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run([]string{"check-config", "--config", bad}, &stdout, &stderr); code != 1 {
		t.Fatalf("code %d stderr %s", code, stderr.String())
	}
}

func TestCheckConfigPrintsRoutes(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "routes.yaml")
	body := []byte(`
sinks:
  - {name: db-hook, type: webhook, url_env: U}
  - {name: ops-slack, type: slack, url_env: S}
routes:
  - {name: db-team, sinks: [db-hook]}
targets:
  - {name: pg-primary, addr: 10.0.0.1, checks: [icmp], route: db-team}
  - {name: nyc-printer, addr: 10.0.0.2, checks: [icmp], severity: warn}
`)
	if err := os.WriteFile(path, body, 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"check-config", "--config", path}, &stdout, &stderr); code != 0 {
		t.Fatalf("code %d stderr %s", code, stderr.String())
	}
	out := stdout.String()
	for _, want := range []string{
		"route db-team severity=page sinks=db-hook",
		"pg-primary interval=30s timeout=5s network=tailnet checks=icmp route=db-team sinks=db-hook",
		"nyc-printer interval=30s timeout=5s network=tailnet checks=icmp route=none sinks=db-hook,ops-slack",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
}

//nolint:paralleltest // run installs a process-wide default logger.
func TestMissingConfigDoesNotDial(t *testing.T) {
	previousLogger := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previousLogger) })
	sock := filepath.Join(t.TempDir(), "tailscaled.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	accepted := make(chan struct{}, 1)
	go func() {
		c, acceptErr := ln.Accept()
		if acceptErr == nil {
			accepted <- struct{}{}
			_ = c.Close()
		}
	}()
	var stderr bytes.Buffer
	missing := filepath.Join(t.TempDir(), "nope.yaml")
	code := run([]string{"--config", missing, "--socket", sock}, &bytes.Buffer{}, &stderr)
	if code == 0 || !strings.Contains(stderr.String(), missing) {
		t.Fatalf("code %d stderr %s", code, stderr.String())
	}
	select {
	case <-accepted:
		t.Fatal("dialed tailscaled before reporting the missing config")
	case <-time.After(200 * time.Millisecond):
	}
}

//nolint:gocognit // Independent preflight scenarios keep their assertions next to the inputs.
func TestPreflight(t *testing.T) {
	t.Parallel()
	running := func() *ipnstate.Status {
		tags := views.SliceOf([]string{"tag:monitor"})
		return &ipnstate.Status{
			BackendState: ipn.Running.String(),
			TUN:          true,
			TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.8")},
			Self: &ipnstate.PeerStatus{
				HostName: "monitor",
				Tags:     &tags,
			},
		}
	}
	subnet := []Target{
		{Dynamic: false, Name: "sw", Addr: "10.20.0.1", Network: NetworkTailnet, Checks: []check{icmpCheck{}},
			Site:             "",
			Severity:         "",
			Parent:           "",
			InsecureTLS:      false,
			HTTPHeaders:      nil,
			Interval:         0,
			Timeout:          0,
			FailThreshold:    0,
			RecoverThreshold: 0,
			FlapLimit:        0,
			FlapWindow:       0,
			Implicit:         false,
			StableID:         "",
			NodeID:           0,
			Route:            "",
		},
	}
	loop := []Target{
		{Dynamic: false, Name: "lo", Addr: "127.0.0.1", Network: NetworkTailnet, Checks: []check{tcpCheck{port: 9}},
			Site:             "",
			Severity:         "",
			Parent:           "",
			InsecureTLS:      false,
			HTTPHeaders:      nil,
			Interval:         0,
			Timeout:          0,
			FailThreshold:    0,
			RecoverThreshold: 0,
			FlapLimit:        0,
			FlapWindow:       0,
			Implicit:         false,
			StableID:         "",
			NodeID:           0,
			Route:            "",
		},
	}

	t.Run("needs login", func(t *testing.T) {
		t.Parallel()
		_, err := evaluatePreflight(
			preflightInput{Status: &ipnstate.Status{BackendState: ipn.NeedsLogin.String()}, Socket: "/run/ts.sock",
				Prefs:   nil,
				Targets: nil,
				GOOS:    "",
			},
		)
		if err == nil || !strings.Contains(err.Error(), "tailscale up") ||
			!strings.Contains(err.Error(), "NeedsLogin") {
			t.Fatal(err)
		}
	})
	t.Run("unreachable", func(t *testing.T) {
		t.Parallel()
		_, err := evaluatePreflight(preflightInput{Socket: "/run/ts.sock",
			Status:  nil,
			Prefs:   nil,
			Targets: nil,
			GOOS:    "",
		})
		if err == nil || !strings.Contains(err.Error(), "not reachable") ||
			!strings.Contains(err.Error(), "/run/ts.sock") {
			t.Fatal(err)
		}
	})
	t.Run("userspace", func(t *testing.T) {
		t.Parallel()
		st := running()
		st.TUN = false
		_, err := evaluatePreflight(preflightInput{Status: st, GOOS: "linux",
			Prefs:   nil,
			Targets: nil,
			Socket:  "",
		})
		if err == nil || !strings.Contains(err.Error(), "userspace") {
			t.Fatal(err)
		}
	})
	t.Run("accept routes", func(t *testing.T) {
		t.Parallel()
		_, err := evaluatePreflight(preflightInput{
			Status: running(),
			Prefs: &ipn.Prefs{RouteAll: false,
				ControlURL:             "",
				Tailnet:                "",
				ExitNodeID:             "",
				ExitNodeIP:             netip.Addr{},
				AutoExitNode:           "",
				InternalExitNodePrior:  "",
				ExitNodeAllowLANAccess: false,
				CorpDNS:                false,
				RunSSH:                 false,
				RunWebClient:           false,
				WantRunning:            false,
				LoggedOut:              false,
				ShieldsUp:              false,
				AdvertiseTags:          nil,
				Hostname:               "",
				NotepadURLs:            false,
				ForceDaemon:            false,
				Egg:                    false,
				AdvertiseRoutes:        nil,
				AdvertiseServices:      nil,
				Sync:                   "",
				NoSNAT:                 false,
				NoStatefulFiltering:    "",
				NetfilterMode:          0,
				OperatorUser:           "",
				ProfileName:            "",
				AutoUpdate: ipn.AutoUpdatePrefs{
					Check: false,
					Apply: "",
				},
				AppConnector: ipn.AppConnectorPrefs{
					Advertise: false,
				},
				PostureChecking:            false,
				NetfilterKind:              "",
				RemoteConfig:               false,
				DriveShares:                nil,
				RelayServerPort:            nil,
				RelayServerStaticEndpoints: nil,
				Persist:                    nil,
			},
			Targets: subnet,
			GOOS:    "linux",

			Socket: "",
		})
		if err == nil || !strings.Contains(err.Error(), "tailscale set --accept-routes") {
			t.Fatal(err)
		}
	})
	t.Run("routes accepted", func(t *testing.T) {
		t.Parallel()
		res, err := evaluatePreflight(preflightInput{
			Status: running(),
			Prefs: &ipn.Prefs{RouteAll: true,
				ControlURL:             "",
				Tailnet:                "",
				ExitNodeID:             "",
				ExitNodeIP:             netip.Addr{},
				AutoExitNode:           "",
				InternalExitNodePrior:  "",
				ExitNodeAllowLANAccess: false,
				CorpDNS:                false,
				RunSSH:                 false,
				RunWebClient:           false,
				WantRunning:            false,
				LoggedOut:              false,
				ShieldsUp:              false,
				AdvertiseTags:          nil,
				Hostname:               "",
				NotepadURLs:            false,
				ForceDaemon:            false,
				Egg:                    false,
				AdvertiseRoutes:        nil,
				AdvertiseServices:      nil,
				Sync:                   "",
				NoSNAT:                 false,
				NoStatefulFiltering:    "",
				NetfilterMode:          0,
				OperatorUser:           "",
				ProfileName:            "",
				AutoUpdate: ipn.AutoUpdatePrefs{
					Check: false,
					Apply: "",
				},
				AppConnector: ipn.AppConnectorPrefs{
					Advertise: false,
				},
				PostureChecking:            false,
				NetfilterKind:              "",
				RemoteConfig:               false,
				DriveShares:                nil,
				RelayServerPort:            nil,
				RelayServerStaticEndpoints: nil,
				Persist:                    nil,
			},
			Targets: subnet,
			GOOS:    "linux",

			Socket: "",
		})
		if err != nil {
			t.Fatal(err)
		}
		if res.Hostname != "monitor" || len(res.IPs) != 1 ||
			!strings.Contains(strings.Join(res.Tags, ","), "tag:monitor") {
			t.Fatalf("identity %+v", res)
		}
	})
	t.Run("loopback does not need routes", func(t *testing.T) {
		t.Parallel()
		if _, err := evaluatePreflight(preflightInput{Status: running(), Targets: loop, GOOS: "linux",
			Prefs:  nil,
			Socket: "",
		}); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("exit node", func(t *testing.T) {
		t.Parallel()
		st := running()
		st.ExitNodeStatus = &ipnstate.ExitNodeStatus{ID: "exit",
			Online:       false,
			TailscaleIPs: nil,
		}
		res, err := evaluatePreflight(preflightInput{Status: st, GOOS: "linux",
			Prefs:   nil,
			Targets: nil,
			Socket:  "",
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "exit node") {
			t.Fatalf("warnings %v", res.Warnings)
		}
	})
	t.Run("missing tag", func(t *testing.T) {
		t.Parallel()
		st := running()
		st.Self.Tags = nil
		res, err := evaluatePreflight(preflightInput{Status: st, GOOS: "linux", Targets: loop,
			Prefs:  nil,
			Socket: "",
		})
		if err != nil {
			t.Fatal(err)
		}
		if len(res.Warnings) != 1 || !strings.Contains(res.Warnings[0], "tag:monitor") {
			t.Fatalf("warnings %v", res.Warnings)
		}
	})
}

//nolint:gocognit // End-to-end command scenarios share listener and config setup.
func TestCommandIntegration(t *testing.T) {
	t.Parallel()
	bin := buildTailWatch(t)
	sock, closeAPI := fakeTailscaled(t, runningStatus(), &ipn.Prefs{RouteAll: true,
		ControlURL:             "",
		Tailnet:                "",
		ExitNodeID:             "",
		ExitNodeIP:             netip.Addr{},
		AutoExitNode:           "",
		InternalExitNodePrior:  "",
		ExitNodeAllowLANAccess: false,
		CorpDNS:                false,
		RunSSH:                 false,
		RunWebClient:           false,
		WantRunning:            false,
		LoggedOut:              false,
		ShieldsUp:              false,
		AdvertiseTags:          nil,
		Hostname:               "",
		NotepadURLs:            false,
		ForceDaemon:            false,
		Egg:                    false,
		AdvertiseRoutes:        nil,
		AdvertiseServices:      nil,
		Sync:                   "",
		NoSNAT:                 false,
		NoStatefulFiltering:    "",
		NetfilterMode:          0,
		OperatorUser:           "",
		ProfileName:            "",
		AutoUpdate: ipn.AutoUpdatePrefs{
			Check: false,
			Apply: "",
		},
		AppConnector: ipn.AppConnectorPrefs{
			Advertise: false,
		},
		PostureChecking:            false,
		NetfilterKind:              "",
		RemoteConfig:               false,
		DriveShares:                nil,
		RelayServerPort:            nil,
		RelayServerStaticEndpoints: nil,
		Persist:                    nil,
	})
	t.Cleanup(closeAPI)

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			_ = c.Close()
		}
	}()
	openPort := ln.Addr().(*net.TCPAddr).Port
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := closed.Addr().(*net.TCPAddr).Port
	_ = closed.Close()

	passPath := writeCfg(t, fmt.Sprintf(`
targets:
  - name: loop
    addr: 127.0.0.1
    interval: 200ms
    timeout: 100ms
    checks: ["tcp:%d"]
`, openPort))
	failPath := writeCfg(t, fmt.Sprintf(`
targets:
  - name: loop
    addr: 127.0.0.1
    interval: 200ms
    timeout: 100ms
    checks: ["tcp:%d"]
`, closedPort))

	t.Run("once pass", func(t *testing.T) {
		t.Parallel()
		out, errOut, code := runBin(t, bin, nil, "--once", "--config", passPath, "--socket", sock)
		if code != 0 {
			t.Fatalf("code %d\nstdout %s\nstderr %s", code, out, errOut)
		}
		if !strings.Contains(out, "loop tcp:") || !strings.Contains(out, " ok ") {
			t.Fatalf("stdout %s", out)
		}
	})
	t.Run("once fail", func(t *testing.T) {
		t.Parallel()
		out, errOut, code := runBin(t, bin, nil, "--once", "--config", failPath, "--socket", sock)
		if code != 1 {
			t.Fatalf("code %d\nstdout %s\nstderr %s", code, out, errOut)
		}
		if !strings.Contains(out, "fail") || !strings.Contains(out, "connection refused") {
			t.Fatalf("stdout %s", out)
		}
	})
	t.Run("debug logs", func(t *testing.T) {
		t.Parallel()
		_, errOut, code := runBin(
			t,
			bin,
			[]string{"TAIL_WATCH_LOG_LEVEL=debug"},
			"--once",
			"--config",
			passPath,
			"--socket",
			sock,
		)
		if code != 0 {
			t.Fatalf("code %d stderr %s", code, errOut)
		}
		if !strings.Contains(errOut, `"level":"DEBUG"`) || !strings.Contains(errOut, "loop") {
			t.Fatalf("stderr %s", errOut)
		}
	})

	httpPort := freePort(t)
	httpPath := writeCfg(t, fmt.Sprintf(`
collector:
  listen: 127.0.0.1:%d
targets:
  - name: loop
    addr: 127.0.0.1
    site: lab
    interval: 30s
    timeout: 5s
    checks: ["tcp:%d"]
`, httpPort, openPort))
	cmd := exec.CommandContext(t.Context(), bin, "--config", httpPath, "--socket", sock)
	cmd.Env = os.Environ()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if startErr := cmd.Start(); startErr != nil {
		t.Fatal(startErr)
	}
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}()
	base := fmt.Sprintf("http://127.0.0.1:%d", httpPort)
	waitHTTP(t, base+"/healthz")
	health := httpGet(t, base+"/healthz")
	if strings.TrimSpace(health) != "ok" {
		t.Fatalf("health %q", health)
	}
	metrics := httpGet(t, base+"/metrics")
	if !strings.Contains(metrics, "tailwatch_") || !strings.Contains(metrics, `target="loop"`) ||
		!strings.Contains(metrics, `site="lab"`) ||
		!strings.Contains(metrics, `class="tcp"`) {
		t.Fatalf("metrics %s", metrics)
	}
	status := httpGet(t, base+"/")
	if !strings.Contains(status, "loop") {
		t.Fatalf("status page missing target: %s", status[:min(200, len(status))])
	}

	if signalErr := cmd.Process.Signal(syscall.SIGTERM); signalErr != nil {
		t.Fatal(signalErr)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case waitErr := <-done:
		if waitErr != nil {
			t.Fatalf("SIGTERM exit %v stderr %s", waitErr, stderr.String())
		}
	case <-time.After(10 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("process did not exit after SIGTERM")
	}
}

func TestSIGTERM(t *testing.T) {
	t.Parallel()
	bin := buildTailWatch(t)
	sock, closeAPI := fakeTailscaled(t, runningStatus(), &ipn.Prefs{RouteAll: true,
		ControlURL:             "",
		Tailnet:                "",
		ExitNodeID:             "",
		ExitNodeIP:             netip.Addr{},
		AutoExitNode:           "",
		InternalExitNodePrior:  "",
		ExitNodeAllowLANAccess: false,
		CorpDNS:                false,
		RunSSH:                 false,
		RunWebClient:           false,
		WantRunning:            false,
		LoggedOut:              false,
		ShieldsUp:              false,
		AdvertiseTags:          nil,
		Hostname:               "",
		NotepadURLs:            false,
		ForceDaemon:            false,
		Egg:                    false,
		AdvertiseRoutes:        nil,
		AdvertiseServices:      nil,
		Sync:                   "",
		NoSNAT:                 false,
		NoStatefulFiltering:    "",
		NetfilterMode:          0,
		OperatorUser:           "",
		ProfileName:            "",
		AutoUpdate: ipn.AutoUpdatePrefs{
			Check: false,
			Apply: "",
		},
		AppConnector: ipn.AppConnectorPrefs{
			Advertise: false,
		},
		PostureChecking:            false,
		NetfilterKind:              "",
		RemoteConfig:               false,
		DriveShares:                nil,
		RelayServerPort:            nil,
		RelayServerStaticEndpoints: nil,
		Persist:                    nil,
	})
	t.Cleanup(closeAPI)
	port := freePort(t)
	path := writeCfg(t, fmt.Sprintf(`
collector:
  listen: 127.0.0.1:%d
targets:
  - name: loop
    addr: 127.0.0.1
    interval: 30s
    timeout: 1s
    checks: ["tcp:9"]
`, port))
	cmd := exec.Command(bin, "--config", path, "--socket", sock)
	cmd.Env = os.Environ()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if startErr := cmd.Start(); startErr != nil {
		t.Fatal(startErr)
	}
	waitHTTP(t, fmt.Sprintf("http://127.0.0.1:%d/healthz", port))
	if signalErr := cmd.Process.Signal(syscall.SIGTERM); signalErr != nil {
		t.Fatal(signalErr)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("exit %v stderr %s", err, stderr.String())
		}
	case <-time.After(8 * time.Second):
		_ = cmd.Process.Kill()
		t.Fatal("SIGTERM did not exit 0")
	}
}

// countingLocalEnv counts LocalClient lookups so a local-only run can prove
// it never reaches for the LocalAPI.
type countingLocalEnv struct {
	netEnv

	calls *atomic.Int32
}

func (e countingLocalEnv) LocalClient() *local.Client {
	e.calls.Add(1)
	return e.netEnv.LocalClient()
}

//nolint:paralleltest // localOnlyIdentity reads the process hostname and runOnce installs signal handlers.
func TestLocalOnlyRuntime(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "ok\n")
	}))
	t.Cleanup(srv.Close)
	port := srv.Listener.Addr().(*net.TCPAddr).Port
	cfg, err := parseConfig([]byte(fmt.Sprintf(`
collector: {local_only: true}
targets:
  - {name: web, addr: 127.0.0.1, interval: 1s, timeout: 500ms, checks: ['tcp:%d']}
`, port)))
	if err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	missing := filepath.Join(t.TempDir(), "tailscaled.sock")
	var stdout bytes.Buffer
	a := &app{
		cfg:    cfg,
		env:    countingLocalEnv{netEnv: newKernelEnv(missing), calls: &calls},
		log:    slog.New(slog.DiscardHandler),
		clock:  tstime.StdClock{},
		pub:    newPublisher(),
		stdout: &stdout,
		socket: missing,
		listen: "127.0.0.1:0",
		ui:     false,
		once:   false,

		dynamic:  nil,
		uiRoutes: nil,
		silences: nil,
		degrade:  nil,
		registry: nil,
		resolver: nil,
		presence: nil,
		class:    nil,
		learner:  nil,
		alerts:   nil,
		notify:   nil,
		metrics:  nil,
		watch:    nil,
		probeMu:  sync.Mutex{},
		probes:   nil,

		collector: CollectorInfo{Name: "", TailscaleIP: ""},
	}
	a.localOnlyIdentity()
	host, hostErr := os.Hostname()
	if hostErr != nil {
		t.Fatal(hostErr)
	}
	if a.collector.Name != host || a.collector.TailscaleIP != "" {
		t.Fatalf("identity %+v, want hostname %q and no Tailscale IP", a.collector, host)
	}
	if code := a.runOnce(); code != 0 {
		t.Fatalf("runOnce code %d stdout %s", code, stdout.String())
	}
	if !strings.Contains(stdout.String(), "web tcp:") || !strings.Contains(stdout.String(), " ok ") {
		t.Fatalf("stdout %s", stdout.String())
	}
	if got := calls.Load(); got != 0 {
		t.Fatalf("LocalAPI client requested %d times in local-only mode", got)
	}
}

func TestLocalOnlySkipsCollectorHealth(t *testing.T) {
	t.Parallel()
	var cfg Config
	cfg.Collector.LocalOnly = true
	cfg.Targets = []Target{*alertTarget("disk", "tcp:9")}
	reg := prometheus.NewRegistry()
	called := make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	a := healthWatchApp(t, &cfg, reg, false, func(context.Context, ipn.NotifyWatchOpt) (ipnWatch, error) {
		select {
		case called <- struct{}{}:
		default:
		}
		return nil, errors.New("no bus")
	})
	runtime := a.startCollectors(ctx, nil)
	t.Cleanup(func() {
		cancel()
		runtime.pool.shutdown()
	})
	select {
	case <-called:
		t.Fatal("local-only mode subscribed to the IPN bus")
	case <-time.After(200 * time.Millisecond):
	}
	if registryHas(t, reg, "tailwatch_collector_impaired") {
		t.Fatal("local-only mode registered tailwatch_collector_impaired")
	}
}

func TestOnceSkipsCollectorHealth(t *testing.T) {
	t.Parallel()
	var cfg Config
	cfg.Targets = []Target{*alertTarget("nas", "icmp")}
	reg := prometheus.NewRegistry()
	var mu sync.Mutex
	var masks []ipn.NotifyWatchOpt
	ctx, cancel := context.WithCancel(context.Background())
	a := healthWatchApp(t, &cfg, reg, true, func(ctx context.Context, mask ipn.NotifyWatchOpt) (ipnWatch, error) {
		mu.Lock()
		masks = append(masks, mask)
		mu.Unlock()
		return runningBus(ctx, mask)
	})
	runtime := a.startCollectors(ctx, nil)
	t.Cleanup(func() {
		cancel()
		runtime.pool.shutdown()
	})
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		n := len(masks)
		mu.Unlock()
		if n > 0 || time.Now().After(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	time.Sleep(50 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(masks) == 0 {
		t.Fatal("presence did not subscribe")
	}
	for _, mask := range masks {
		stateBit, healthBit := healthWatchBits(mask)
		if stateBit && healthBit {
			t.Fatalf("collector health subscribed with mask %v", mask)
		}
	}
	if registryHas(t, reg, "tailwatch_collector_impaired") {
		t.Fatal("--once registered tailwatch_collector_impaired")
	}
}

func TestEnabledCollectorHealthWatch(t *testing.T) {
	t.Parallel()
	var cfg Config
	cfg.Targets = []Target{*alertTarget("nas", "icmp")}
	reg := prometheus.NewRegistry()
	var mu sync.Mutex
	var masks []ipn.NotifyWatchOpt
	ctx, cancel := context.WithCancel(context.Background())
	a := healthWatchApp(t, &cfg, reg, false, func(ctx context.Context, mask ipn.NotifyWatchOpt) (ipnWatch, error) {
		mu.Lock()
		masks = append(masks, mask)
		mu.Unlock()
		stateBit, healthBit := healthWatchBits(mask)
		if stateBit && healthBit {
			return impairingBus(ctx)
		}
		return runningBus(ctx, mask)
	})
	runtime := a.startCollectors(ctx, nil)
	t.Cleanup(func() {
		cancel()
		runtime.pool.shutdown()
	})

	deadline := time.Now().Add(2 * time.Second)
	var (
		value      float64
		registered bool
		state      State
	)
	for {
		value, registered = gaugeValue(t, reg, "tailwatch_collector_impaired")
		state = gotState(a.alerts, "nas")
		if registered && value == 1 && state == StateSuppressed {
			break
		}
		if !time.Now().Before(deadline) {
			break
		}
		time.Sleep(time.Millisecond)
	}
	mu.Lock()
	gotMasks := append([]ipn.NotifyWatchOpt(nil), masks...)
	mu.Unlock()
	sawHealthWatch := false
	for _, mask := range gotMasks {
		stateBit, healthBit := healthWatchBits(mask)
		if stateBit && healthBit {
			sawHealthWatch = true
			break
		}
	}
	if !sawHealthWatch {
		t.Errorf("no subscription set both NotifyInitialState and NotifyInitialHealthState in %v", gotMasks)
	}
	if !registered || value != 1 {
		t.Errorf("tailwatch_collector_impaired registered=%v value=%v", registered, value)
	}
	if state != StateSuppressed {
		t.Errorf("nas %s, want SUPPRESSED", state)
	}
}

// TestHealthKnownBeforeTailnetProbe is the boot where tailscaled is already
// Running and reporting network-status. The first health message is held
// until the tailnet check has failed, so a fail_threshold of 1 cannot win
// the race by accident.
func TestHealthKnownBeforeTailnetProbe(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		failed := make(chan struct{})
		release := make(chan struct{})
		sink := &transitionSink{mu: sync.Mutex{}, got: nil}
		chk := &startupFailCheck{
			label: "tcp:9", failed: failed, once: sync.Once{}, app: nil, sink: sink,
		}
		target := alertTarget("nas", "icmp")
		target.Addr = "100.64.0.8"
		target.FailThreshold = 1
		target.Interval = time.Hour
		target.Checks = []check{chk}
		var cfg Config
		cfg.Targets = []Target{*target}
		reg := prometheus.NewRegistry()
		ctx, cancel := context.WithCancel(context.Background())
		a := healthWatchApp(t, &cfg, reg, false, healthAfter(release))
		chk.app = a
		p := prober.New().WithSpread(false).WithMetricNamespace("tailwatch")
		done := make(chan *runtimeRegistry, 1)
		go func() { done <- a.startCollectors(ctx, p) }()
		t.Cleanup(func() {
			cancel()
			stopRuntime(<-done)
		})

		synctest.Wait()
		deliveredAfterFailure := signaled(failed)
		close(release)
		synctest.Wait()

		var downs []Transition
		for _, tr := range sink.snapshot() {
			if tr.Target.Name == "nas" && tr.To == StateDown {
				downs = append(downs, tr)
			}
		}
		if len(downs) != 0 {
			t.Fatalf("nas emitted DOWN (health after failure: %v): %+v", deliveredAfterFailure, downs)
		}
		if got := gotState(a.alerts, "nas"); got != StateSuppressed {
			t.Fatalf("nas %s, want SUPPRESSED", got)
		}
	})
}

// TestHealthConnectErrorReleasesTailnetProbes is a startup whose health
// subscription fails immediately. The connection error marks the collector
// unreachable, so tailnet probes start under suppression without waiting out
// selfHealthStartWait.
func TestHealthConnectErrorReleasesTailnetProbes(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ran := make(chan struct{})
		sink := &transitionSink{mu: sync.Mutex{}, got: nil}
		chk := &startupFailCheck{
			label: "tcp:9", failed: ran, once: sync.Once{}, app: nil, sink: sink,
		}
		target := alertTarget("nas", "icmp")
		target.Addr = "100.64.0.8"
		target.FailThreshold = 1
		target.Interval = time.Hour
		target.Checks = []check{chk}
		var cfg Config
		cfg.Targets = []Target{*target}
		ctx, cancel := context.WithCancel(context.Background())
		a := healthWatchApp(t, &cfg, prometheus.NewRegistry(), false, errorHealthBus)
		chk.app = a
		p := prober.New().WithSpread(false).WithMetricNamespace("tailwatch")
		done := make(chan *runtimeRegistry, 1)
		go func() { done <- a.startCollectors(ctx, p) }()
		t.Cleanup(func() {
			cancel()
			stopRuntime(<-done)
		})

		synctest.Wait()
		select {
		case <-ran:
		default:
			t.Fatal("tailnet check did not run after the health watch failed to connect")
		}
		var downs []Transition
		for _, tr := range sink.snapshot() {
			if tr.Target.Name == "nas" && tr.To == StateDown {
				downs = append(downs, tr)
			}
		}
		if len(downs) != 0 {
			t.Fatalf("nas emitted DOWN: %+v", downs)
		}
		if got := gotState(a.alerts, "nas"); got != StateSuppressed {
			t.Fatalf("nas %s, want SUPPRESSED", got)
		}
	})
}

func TestLocalProbeDoesNotWaitForHealth(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ran := make(chan struct{})
		release := make(chan struct{})
		chk := &startupFailCheck{
			label: "tcp:9", failed: ran, once: sync.Once{}, app: nil, sink: nil,
		}
		target := alertTarget("disk", "tcp:9")
		target.Addr = "127.0.0.1"
		target.Network = NetworkLocal
		target.Interval = time.Hour
		target.Checks = []check{chk}
		var cfg Config
		cfg.Targets = []Target{*target}
		ctx, cancel := context.WithCancel(context.Background())
		a := healthWatchApp(t, &cfg, prometheus.NewRegistry(), false, healthAfter(release))
		chk.app = a
		p := prober.New().WithSpread(false).WithMetricNamespace("tailwatch")
		done := make(chan *runtimeRegistry, 1)
		go func() { done <- a.startCollectors(ctx, p) }()
		t.Cleanup(func() {
			cancel()
			stopRuntime(<-done)
		})

		synctest.Wait()
		select {
		case <-ran:
		default:
			t.Fatal("local check did not run before the health watch sent a message")
		}
	})
}

func TestHealthStartWaitGivesUp(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		ran := make(chan struct{})
		chk := &startupFailCheck{
			label: "tcp:9", failed: ran, once: sync.Once{}, app: nil, sink: nil,
		}
		target := alertTarget("nas", "icmp")
		target.Addr = "100.64.0.8"
		target.FailThreshold = 1
		target.Interval = time.Hour
		target.Checks = []check{chk}
		var cfg Config
		cfg.Targets = []Target{*target}
		ctx, cancel := context.WithCancel(context.Background())
		a := healthWatchApp(t, &cfg, prometheus.NewRegistry(), false, silentHealthBus)
		chk.app = a
		p := prober.New().WithSpread(false).WithMetricNamespace("tailwatch")
		done := make(chan *runtimeRegistry, 1)
		go func() { done <- a.startCollectors(ctx, p) }()
		t.Cleanup(func() {
			cancel()
			stopRuntime(<-done)
		})

		synctest.Wait()
		time.Sleep(selfHealthStartWait - time.Nanosecond)
		synctest.Wait()
		select {
		case <-ran:
			t.Fatal("tailnet check ran before the health wait elapsed")
		default:
		}
		time.Sleep(time.Nanosecond)
		synctest.Wait()
		select {
		case <-ran:
		default:
			t.Fatal("tailnet check did not run when the health wait elapsed")
		}
	})
}

func TestStartCollectorsRestoresImpairmentBeforeProbes(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 4, 2, 10, 0, 0, 0, time.UTC)
	dir := t.TempDir()
	clock := newRestartClock(start)
	first := newRestartRig(t, dir, clock)
	first.start()
	first.nextNote(healthNotify(ipn.Stopped))
	first.advance(impairedEventDelay)
	waitEvents(t, first.sink(), 1)
	first.stop()

	second := newHarness(t, harnessOpts{
		sinks: []SinkConfig{restartSink()}, stateDir: dir, tags: nil, intake: 0, scripts: nil, clock: nil,
	})
	target := alertTarget("nas", "icmp")
	target.Addr = "100.64.0.8"
	var cfg Config
	cfg.Targets = []Target{*target}
	metrics := prometheus.NewRegistry()
	ctx, cancel := context.WithCancel(context.Background())
	a := healthWatchApp(t, &cfg, metrics, false, silentHealthBus)
	a.notify = second.n
	done := make(chan *runtimeRegistry, 1)
	go func() { done <- a.startCollectors(ctx, nil) }()
	t.Cleanup(func() {
		cancel()
		stopRuntime(<-done)
		second.n.Stop()
	})

	deadline := time.Now().Add(time.Second)
	var impaired, targetState float64
	var impairedOK, stateOK bool
	for time.Now().Before(deadline) {
		impaired, impairedOK = gaugeValue(t, metrics, "tailwatch_collector_impaired")
		targetState, stateOK = gaugeValue(t, metrics, "tailwatch_target_state")
		if impairedOK && impaired == 1 && stateOK && targetState == float64(StateSuppressed) {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("impaired registered=%v value=%v target_state registered=%v value=%v, want 1 and %s with the bus silent",
		impairedOK, impaired, stateOK, targetState, StateSuppressed)
}

// signaled reports whether ch can be received from without blocking.
func signaled(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// startupFailCheck fails every run and closes failed on the first call.
type startupFailCheck struct {
	label  string
	failed chan struct{}
	once   sync.Once
	app    *app
	sink   *transitionSink
}

func (c *startupFailCheck) String() string { return c.label }
func (c *startupFailCheck) Kind() string   { return checkTCP }

func (c *startupFailCheck) Run(context.Context, netEnv, *Target) (Result, error) {
	if c.app != nil && c.app.alerts != nil && c.sink != nil {
		c.app.alerts.addConsumer(c.sink)
	}
	err := errors.New("down")
	c.once.Do(func() { close(c.failed) })
	return Result{
		Target: nil, Check: c.label, Kind: c.Kind(), Start: time.Time{},
		Generation: 0, Latency: 0, Err: err, Ping: nil,
	}, err
}

// transitionSink records alert transitions. It is added from the check so it
// is registered before that check's result is published.
type transitionSink struct {
	mu  sync.Mutex
	got []Transition
}

func (s *transitionSink) ObserveTransition(tr Transition) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.got = append(s.got, tr)
}

func (s *transitionSink) snapshot() []Transition {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Transition(nil), s.got...)
}

// healthAfter delivers Running with network-status on the health watch once
// release is closed. Other subscriptions see a running bus.
func healthAfter(release <-chan struct{}) func(context.Context, ipn.NotifyWatchOpt) (ipnWatch, error) {
	return func(watchCtx context.Context, mask ipn.NotifyWatchOpt) (ipnWatch, error) {
		stateBit, healthBit := healthWatchBits(mask)
		if !stateBit || !healthBit {
			return runningBus(watchCtx, mask)
		}
		ch := make(chan watchResult, 1)
		go func() {
			select {
			case <-watchCtx.Done():
				ch <- watchResult{n: ipn.Notify{}, err: watchCtx.Err()}
			case <-release:
				ch <- watchResult{
					n:   healthNotify(ipn.Running, tsconst.HealthWarnableNetworkStatus),
					err: nil,
				}
				<-watchCtx.Done()
				ch <- watchResult{n: ipn.Notify{}, err: watchCtx.Err()}
			}
		}()
		return &ctlWatch{ch: ch}, nil
	}
}

// errorHealthBus fails the health subscription immediately. Other
// subscriptions see a running bus.
func errorHealthBus(ctx context.Context, mask ipn.NotifyWatchOpt) (ipnWatch, error) {
	stateBit, healthBit := healthWatchBits(mask)
	if !stateBit || !healthBit {
		return runningBus(ctx, mask)
	}
	return nil, errors.New("health bus connect")
}

// silentHealthBus never delivers a health snapshot. The watch stays open
// until the context ends. Other subscriptions see a running bus.
func silentHealthBus(ctx context.Context, mask ipn.NotifyWatchOpt) (ipnWatch, error) {
	stateBit, healthBit := healthWatchBits(mask)
	if !stateBit || !healthBit {
		return runningBus(ctx, mask)
	}
	ch := make(chan watchResult, 1)
	go func() {
		<-ctx.Done()
		ch <- watchResult{n: ipn.Notify{}, err: ctx.Err()}
	}()
	return &ctlWatch{ch: ch}, nil
}

func stopRuntime(reg *runtimeRegistry) {
	if reg == nil {
		return
	}
	reg.mu.Lock()
	var stops []func() error
	for _, group := range reg.probes {
		stops = append(stops, group...)
	}
	reg.mu.Unlock()
	for _, stop := range stops {
		_ = stop()
	}
	reg.pool.shutdown()
}

// healthWatchBits reports the two IPN bus bits the collector health watch
// must request. Callers compare these literals rather than selfHealthWatchMask.
func healthWatchBits(mask ipn.NotifyWatchOpt) (bool, bool) {
	return mask&ipn.NotifyInitialState != 0, mask&ipn.NotifyInitialHealthState != 0
}

func impairingBus(ctx context.Context) (ipnWatch, error) {
	stopped := ipn.Stopped
	ch := make(chan watchResult, 1)
	ch <- watchResult{
		n: ipn.Notify{
			State:  &stopped,
			Health: &health.State{Warnings: nil},
		},
		err: nil,
	}
	go func() {
		<-ctx.Done()
		ch <- watchResult{n: ipn.Notify{}, err: ctx.Err()}
	}()
	return &ctlWatch{ch: ch}, nil
}

func gaugeValue(t *testing.T, reg *prometheus.Registry, name string) (float64, bool) {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() != name {
			continue
		}
		for _, metric := range family.GetMetric() {
			if g := metric.GetGauge(); g != nil {
				return g.GetValue(), true
			}
		}
		return 0, true
	}
	return 0, false
}

func healthWatchApp(
	t *testing.T,
	cfg *Config,
	reg *prometheus.Registry,
	once bool,
	watch func(context.Context, ipn.NotifyWatchOpt) (ipnWatch, error),
) *app {
	t.Helper()
	return &app{
		cfg:      cfg,
		env:      new(fakeEnv),
		log:      slog.New(slog.DiscardHandler),
		clock:    tstime.StdClock{},
		pub:      newPublisher(),
		stdout:   nil,
		socket:   "",
		listen:   "",
		ui:       false,
		once:     once,
		dynamic:  nil,
		silences: nil,
		degrade:  nil,
		uiRoutes: nil,
		registry: nil,
		resolver: nil,
		presence: nil,
		class:    nil,
		learner:  nil,
		alerts:   nil,
		notify:   nil,
		metrics:  reg,
		collector: CollectorInfo{
			Name:        "",
			TailscaleIP: "",
		},
		watch:   watch,
		probeMu: sync.Mutex{},
		probes:  nil,
	}
}

func registryHas(t *testing.T, reg *prometheus.Registry, name string) bool {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, family := range families {
		if family.GetName() == name {
			return true
		}
	}
	return false
}

//nolint:gocognit // Independent CLI scenarios keep their setup next to the assertions.
func TestLocalOnlyCLI(t *testing.T) {
	t.Parallel()
	bin := buildTailWatch(t)
	missing := filepath.Join(t.TempDir(), "tailscaled.sock")

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ln.Close() })
	go func() {
		for {
			c, acceptErr := ln.Accept()
			if acceptErr != nil {
				return
			}
			_ = c.Close()
		}
	}()
	openPort := ln.Addr().(*net.TCPAddr).Port
	closed, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	closedPort := closed.Addr().(*net.TCPAddr).Port
	_ = closed.Close()

	localCfg := func(port int) string {
		return writeCfg(t, fmt.Sprintf(`
collector: {local_only: true}
targets:
  - name: loop
    addr: 127.0.0.1
    interval: 200ms
    timeout: 100ms
    checks: ["tcp:%d"]
`, port))
	}

	t.Run("check-config rejects tsping", func(t *testing.T) {
		t.Parallel()
		path := writeCfg(t, `
collector: {local_only: true}
targets:
  - {name: nas, addr: 100.64.0.1, checks: [tsping]}
`)
		_, errOut, code := runBin(t, bin, nil, "check-config", "--config", path)
		if code != 1 || !strings.Contains(errOut, "tsping is not valid in local-only mode") {
			t.Fatalf("code %d stderr %s", code, errOut)
		}
	})
	t.Run("ui flag rejected", func(t *testing.T) {
		t.Parallel()
		path := writeCfg(t, fmt.Sprintf(`
collector: {local_only: true, state_dir: %s}
targets:
  - {name: loop, addr: 127.0.0.1, checks: ["tcp:%d"]}
`, t.TempDir(), openPort))
		_, errOut, code := runBin(t, bin, nil, "--config", path, "--ui")
		if code != 1 || !strings.Contains(errOut, "the UI is unavailable in local-only mode") {
			t.Fatalf("code %d stderr %s", code, errOut)
		}
	})
	t.Run("once pass without tailscaled", func(t *testing.T) {
		t.Parallel()
		out, errOut, code := runBin(t, bin, nil, "--once", "--config", localCfg(openPort), "--socket", missing)
		if code != 0 {
			t.Fatalf("code %d\nstdout %s\nstderr %s", code, out, errOut)
		}
		if !strings.Contains(out, "loop tcp:") || !strings.Contains(out, " ok ") {
			t.Fatalf("stdout %s", out)
		}
	})
	t.Run("once fail without tailscaled", func(t *testing.T) {
		t.Parallel()
		out, errOut, code := runBin(t, bin, nil, "--once", "--config", localCfg(closedPort), "--socket", missing)
		if code != 1 {
			t.Fatalf("code %d\nstdout %s\nstderr %s", code, out, errOut)
		}
		if !strings.Contains(out, "fail") || !strings.Contains(out, "connection refused") {
			t.Fatalf("stdout %s", out)
		}
	})
	t.Run("server schedules checks without tailscaled", func(t *testing.T) {
		t.Parallel()
		listen := freePort(t)
		cmd := exec.Command(bin, "--config", localCfg(openPort), "--socket", missing,
			"--listen", fmt.Sprintf("127.0.0.1:%d", listen))
		var stderr syncBuffer
		cmd.Stderr = &stderr
		if startErr := cmd.Start(); startErr != nil {
			t.Fatal(startErr)
		}
		t.Cleanup(func() { _ = cmd.Process.Kill(); _ = cmd.Wait() })
		metrics := fmt.Sprintf("http://127.0.0.1:%d/metrics", listen)
		deadline := time.Now().Add(10 * time.Second)
		for !strings.Contains(httpBody(metrics), `tailwatch_target_state{target="loop"} 1`) {
			if time.Now().After(deadline) {
				t.Fatalf("loop never reached up\nmetrics %s\nstderr %s", httpBody(metrics), stderr.String())
			}
			time.Sleep(100 * time.Millisecond)
		}
		host, hostErr := os.Hostname()
		if hostErr != nil {
			t.Fatal(hostErr)
		}
		want := fmt.Sprintf(`"msg":"collector identity","hostname":%q,"local_only":true`, host)
		if !strings.Contains(stderr.String(), want) {
			t.Fatalf("stderr lacks %s\n%s", want, stderr.String())
		}
		if signalErr := cmd.Process.Signal(syscall.SIGTERM); signalErr != nil {
			t.Fatal(signalErr)
		}
		if waitErr := cmd.Wait(); waitErr != nil {
			t.Fatalf("exit %v\nstderr %s", waitErr, stderr.String())
		}
	})
}

// syncBuffer is a [bytes.Buffer] safe to read while a child process writes it.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func httpBody(url string) string {
	resp, err := http.Get(url)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

func runningStatus() *ipnstate.Status {
	tags := views.SliceOf([]string{"tag:monitor"})
	return &ipnstate.Status{
		BackendState: ipn.Running.String(),
		TUN:          true,
		TailscaleIPs: []netip.Addr{netip.MustParseAddr("100.64.0.8")},
		Self: &ipnstate.PeerStatus{
			HostName: "monitor",
			DNSName:  "monitor.example.ts.net.",
			Tags:     &tags,
		},
	}
}

func fakeTailscaled(t *testing.T, st *ipnstate.Status, prefs *ipn.Prefs) (string, func()) {
	t.Helper()
	statusBody, err := json.Marshal(st)
	if err != nil {
		t.Fatal(err)
	}
	prefsBody, err := json.Marshal(prefs)
	if err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(t.TempDir(), "tailscaled.sock")
	ln, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasPrefix(r.URL.Path, "/localapi/v0/status"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(statusBody)
		case r.URL.Path == "/localapi/v0/prefs":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write(prefsBody)
		case strings.HasPrefix(r.URL.Path, "/localapi/v0/watch-ipn-bus"):
			serveRunningBus(w, r)
		default:
			http.NotFound(w, r)
		}
	})}
	go func() { _ = srv.Serve(ln) }()
	return sock, func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		_ = srv.Shutdown(ctx)
	}
}

func serveRunningBus(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "not a flusher", http.StatusInternalServerError)
		return
	}
	running := ipn.Running
	w.Header().Set("Content-Type", "application/json")
	err := json.NewEncoder(w).Encode(&ipn.Notify{
		State:  &running,
		Health: &health.State{Warnings: nil},
	})
	if err != nil {
		return
	}
	flusher.Flush()
	<-r.Context().Done()
}

func writeCfg(t *testing.T, src string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "tail-watch.yaml")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	return path
}

func buildTailWatch(t *testing.T) string {
	t.Helper()
	binPath := filepath.Join(t.TempDir(), "tail-watch")
	cmd := exec.Command("go", "build", "-o", binPath, ".")
	cmd.Dir = packageDir(t)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	return binPath
}

func packageDir(t *testing.T) string {
	t.Helper()
	_, file, _, ok := runtime.Caller(0)
	if !ok {
		t.Fatal("caller")
	}
	return filepath.Dir(file)
}

func repoRoot(t *testing.T) string {
	t.Helper()
	return filepath.Dir(filepath.Dir(packageDir(t)))
}

func runBin(t *testing.T, bin string, extraEnv []string, args ...string) (string, string, int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = append(os.Environ(), extraEnv...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	code := 0
	if err != nil {
		if ee, ok := errors.AsType[*exec.ExitError](err); ok {
			code = ee.ExitCode()
		} else {
			t.Fatalf("run: %v\nstderr %s", err, stderr.String())
		}
	}
	return stdout.String(), stderr.String(), code
}

func freePort(t *testing.T) int {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := ln.Addr().(*net.TCPAddr).Port
	_ = ln.Close()
	return port
}

func waitHTTP(t *testing.T, url string) {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	var last error
	for time.Now().Before(deadline) {
		resp, err := http.Get(url)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			_ = resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				return
			}
			last = fmt.Errorf("status %d", resp.StatusCode)
		} else {
			last = err
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatalf("wait %s: %v", url, last)
}

func httpGet(t *testing.T, url string) string {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

//nolint:paralleltest // run installs a process-wide logger and these tests stub setec startup.
func TestRunSetecStore(t *testing.T) {
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	sock := filepath.Join(t.TempDir(), "missing.sock")
	target := "targets:\n  - {name: a, addr: 10.0.0.1, checks: [icmp]}\n"
	t.Run("no setec keys", func(t *testing.T) {
		called := false
		stubOpenSetec(t, func(
			context.Context, netEnv, setecSettings, []string, *slog.Logger,
		) (*setecStore, error) {
			called = true
			return nil, errors.New("setec store must not be built")
		})
		path := writeCfg(t, target)
		var stdout, stderr bytes.Buffer
		if code := run([]string{"--config", path, "--socket", sock}, &stdout, &stderr); code == 0 || called {
			t.Fatalf("exit %d called %v\n%s", code, called, stderr.String())
		}
	})
	t.Run("unreachable", func(t *testing.T) {
		withSetecTimeout(t, 500*time.Millisecond)
		path := writeCfg(t, `
collector:
  setec:
    server: https://127.0.0.1:1
sinks:
  - {name: hook, type: webhook, url_setec: prod/hook/url}
`+target)
		var stdout, stderr bytes.Buffer
		start := time.Now()
		code := run([]string{"--config", path, "--socket", sock}, &stdout, &stderr)
		if code == 0 || time.Since(start) > 5*time.Second {
			t.Fatalf("exit %d after %s\n%s", code, time.Since(start), stderr.String())
		}
		msg := stderr.String()
		if !strings.Contains(msg, "prod/hook/url") || !strings.Contains(msg, "127.0.0.1:1") {
			t.Fatalf("stderr %s", msg)
		}
		if strings.Contains(msg, "tailscaled") {
			t.Fatalf("preflight ran before setec:\n%s", msg)
		}
	})
	t.Run("once", func(t *testing.T) {
		called := false
		stubOpenSetec(t, func(
			context.Context, netEnv, setecSettings, []string, *slog.Logger,
		) (*setecStore, error) {
			called = true
			return nil, errors.New("setec store must not be built")
		})
		path := writeCfg(t, `
collector:
  setec:
    server: https://setec.example.ts.net
sinks:
  - {name: hook, type: webhook, url_setec: prod/hook/url}
`+target)
		var stdout, stderr bytes.Buffer
		if code := run([]string{"--once", "--config", path, "--socket", sock}, &stdout, &stderr); called {
			t.Fatalf("exit %d\n%s", code, stderr.String())
		}
	})
}

func TestCollectorFromPrefersIPv4(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		ips  []string
		want string
	}{
		{"v4 first", []string{"100.64.0.8", "fd7a:115c:a1e0::1"}, "100.64.0.8"},
		{"v4 after v6", []string{"fd7a:115c:a1e0::1", "100.64.0.8"}, "100.64.0.8"},
		{"v6 only", []string{"fd7a:115c:a1e0::1"}, "fd7a:115c:a1e0::1"},
		{"none", nil, ""},
	}
	for _, tt := range tests {
		got := collectorFrom(preflightResult{Hostname: "monitor", IPs: tt.ips, Tags: nil, Warnings: nil})
		if got.Name != "monitor" || got.TailscaleIP != tt.want {
			t.Errorf("%s: got %+v want ip %q", tt.name, got, tt.want)
		}
	}
}

//nolint:paralleltest // run installs a process-wide logger.
func TestRunUIFalseRejectsAuthorization(t *testing.T) {
	previous := slog.Default()
	t.Cleanup(func() { slog.SetDefault(previous) })
	path := writeCfg(t, `
collector:
  ui: true
  state_dir: /var/lib/tail-watch
  authorization:
    capability: example.com/cap/tail-watch
targets:
  - {name: a, addr: 10.0.0.1, checks: [icmp]}
`)
	var stdout, stderr bytes.Buffer
	code := run([]string{"--config", path, "--ui=false"}, &stdout, &stderr)
	if code == 0 || !strings.Contains(stderr.String(), "collector.authorization") {
		t.Fatalf("code %d\n%s", code, stderr.String())
	}
}

func TestRunAuthorizationStartup(t *testing.T) {
	t.Parallel()
	bin := buildTailWatch(t)
	sock, closeAPI := fakeTailscaled(t, runningStatus(), nil)
	t.Cleanup(closeAPI)
	dir := t.TempDir()
	off := writeCfg(t, fmt.Sprintf(`
collector:
  ui: true
  state_dir: %q
  listen: 127.0.0.1:%d
targets:
  - {name: a, addr: 127.0.0.1, checks: [icmp]}
`, dir, freePort(t)))
	offLog := startTailWatch(t, bin, sock, off)
	if !strings.Contains(offLog, "write API enabled") || strings.Contains(offLog, "ui authorization") ||
		strings.Contains(offLog, "direct connections") {
		t.Fatalf("authorization off changed the startup log:\n%s", offLog)
	}

	onPort := freePort(t)
	on := writeCfg(t, fmt.Sprintf(`
collector:
  ui: true
  state_dir: %q
  listen: 0.0.0.0:%d
  authorization:
    capability: example.com/cap/tail-watch
    service: svc:tail-watch
targets:
  - {name: a, addr: 127.0.0.1, checks: [icmp]}
`, dir, onPort))
	onLog := startTailWatch(t, bin, sock, on)
	for _, want := range []string{
		"write API enabled", "controlled only by the network",
		"ui authorization enabled", "example.com/cap/tail-watch", `"service":true`,
		"direct connections have no identity and are denied",
	} {
		if !strings.Contains(onLog, want) {
			t.Errorf("startup log missing %s:\n%s", want, onLog)
		}
	}

	base := fmt.Sprintf("http://127.0.0.1:%d", onPort)
	waitHTTP(t, base+"/healthz")
	if got := httpGet(t, base+"/metrics"); !strings.Contains(got, "tailwatch_") {
		t.Fatalf("/metrics with authorization on: %s", got[:min(200, len(got))])
	}
	resp, err := http.Get(base + "/api/v1/targets")
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("/api/v1/targets without identity = %d, want 403", resp.StatusCode)
	}
}

func TestCheckConfigAuthorizationUI(t *testing.T) {
	t.Parallel()
	path := writeCfg(t, "collector:\n  authorization:\n    capability: example.com/cap/tail-watch\n")
	for _, tt := range []struct {
		args []string
		want int
	}{
		{[]string{"check-config", "--config", path}, 1},
		{[]string{"check-config", "--config", path, "--ui=false"}, 1},
		{[]string{"check-config", "--config", path, "--ui"}, 0},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(tt.args, &stdout, &stderr); code != tt.want {
			t.Errorf("%v: code %d, want %d\n%s", tt.args, code, tt.want, stderr.String())
		}
	}
}

func startTailWatch(t *testing.T, bin, sock, cfg string) string {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	cmd := exec.CommandContext(ctx, bin, "--config", cfg, "--socket", sock)
	var stderr, stdout syncBuffer
	cmd.Stderr = &stderr
	cmd.Stdout = &stdout
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cancel()
		_ = cmd.Wait()
	})
	deadline := time.Now().Add(8 * time.Second)
	for time.Now().Before(deadline) {
		if strings.Contains(stderr.String(), "write API enabled") || strings.Contains(stderr.String(), "http server") {
			return stderr.String()
		}
		if cmd.ProcessState != nil && cmd.ProcessState.Exited() {
			break
		}
		time.Sleep(30 * time.Millisecond)
	}
	t.Fatalf("collector did not log startup:\n%s", stderr.String())
	return ""
}
