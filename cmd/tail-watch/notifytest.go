package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/netip"
	"os"
	"strings"
	"sync"
	"time"

	"tailscale.com/tstime"
)

const (
	defaultNotifyTimeout = 30 * time.Second
	identityTimeout      = 3 * time.Second
)

// notifyTestDeps are the seams of notify-test. Nil fields use the real thing.
type notifyTestDeps struct {
	identity func(ctx context.Context) (CollectorInfo, error)
	env      netEnv
	clock    tstime.Clock
	// newSink builds the sink under test. Nil uses newSinkWithEnv.
	newSink func(SinkConfig, CollectorInfo, netEnv) (sink, error)
}

func runNotifyTest(args []string, stdout, stderr io.Writer) int {
	return runNotifyTestWith(args, stdout, stderr, notifyTestDeps{identity: nil, env: nil, clock: nil, newSink: nil})
}

// runNotifyTestWith sends one test event through each selected sink's real
// signing, rendering and retry code. It bypasses routing filters, queues and
// state_dir, and works when tailscaled is unreachable.
func runNotifyTestWith(args []string, stdout, stderr io.Writer, deps notifyTestDeps) int {
	fs := flag.NewFlagSet("notify-test", flag.ContinueOnError)
	fs.SetOutput(stderr)
	sinkFlag := fs.String("sink", "", "send only to the sink with this name (default: every sink)")
	configFlag := fs.String("config", "", "config file path (overrides TAIL_WATCH_CONFIG)")
	socketFlag := fs.String("socket", "", "tailscaled LocalAPI socket")
	timeoutFlag := fs.Duration("timeout", defaultNotifyTimeout, "give up on a sink after this long")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	cfg, err := loadConfig(resolveConfigPath(*configFlag, os.Getenv("TAIL_WATCH_CONFIG")))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	if _, err = selectSinks(cfg.Sinks, *sinkFlag); err != nil {
		_, _ = fmt.Fprintf(stderr, "%v\n", err)
		return exitUsage
	}
	if deps.clock == nil {
		deps.clock = tstime.StdClock{}
	}
	if deps.env == nil {
		deps.env = newKernelEnv(socketPath(*socketFlag))
	}
	switch {
	case deps.identity != nil:
	case cfg.Collector.LocalOnly:
		deps.identity = func(context.Context) (CollectorInfo, error) {
			return CollectorInfo{}, errors.New("local-only mode has no tailscaled")
		}
	default:
		deps.identity = func(ctx context.Context) (CollectorInfo, error) { return localIdentity(ctx, deps.env) }
	}
	col := collectorOrHostname(deps.identity)
	return sendNotifyTests(cfg, *sinkFlag, col, *timeoutFlag, stdout, stderr, deps)
}

// sendNotifyTests opens the setec store when the config names one, then sends
// the test event. A store failure is reported on each selected setec sink's
// line. Env and file sinks still send.
func sendNotifyTests(
	cfg *Config,
	sinkName string,
	col CollectorInfo,
	timeout time.Duration,
	stdout, stderr io.Writer,
	deps notifyTestDeps,
) int {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	setecLog := slog.New(slog.NewTextHandler(stderr, &slog.HandlerOptions{
		Level: slog.LevelWarn, AddSource: false, ReplaceAttr: nil,
	}))
	st, setecErr := applySetec(ctx, cfg, deps.env, setecLog)
	if st != nil {
		defer func() { _ = st.Close() }()
	}
	// Select only now: applySetec binds the store onto cfg.Sinks, and a sink
	// copied before that has no store to read its *_setec secrets from.
	selected, err := selectSinks(cfg.Sinks, sinkName)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%v\n", err)
		return exitUsage
	}
	id, err := newID(prefixEvent, deps.clock.Now(), nil)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	ev := newTestEvent(id, col, deps.clock.Now())
	lines := make([]string, len(selected))
	oks := make([]bool, len(selected))
	var wg sync.WaitGroup
	for i, sc := range selected {
		if setecErr != nil && sinkUsesSetec(sc) {
			lines[i] = fmt.Sprintf("%s %s error: %v", sc.Name, sc.Type, setecErr)
			oks[i] = false
			continue
		}
		wg.Go(func() {
			lines[i], oks[i] = sendTest(ctx, sc, col, ev, deps)
		})
	}
	wg.Wait()
	code := 0
	for i, line := range lines {
		_, _ = fmt.Fprintln(stdout, line)
		if !oks[i] {
			code = 1
		}
	}
	return code
}

func selectSinks(all []SinkConfig, name string) ([]SinkConfig, error) {
	if len(all) == 0 {
		return nil, errors.New("no sinks configured")
	}
	if name == "" {
		return all, nil
	}
	names := make([]string, len(all))
	for i, sc := range all {
		if sc.Name == name {
			return []SinkConfig{sc}, nil
		}
		names[i] = sc.Name
	}
	return nil, fmt.Errorf("unknown sink %q; configured sinks: %s", name, strings.Join(names, ", "))
}

// collectorOrHostname asks tailscaled for the collector identity and falls back
// to the OS hostname, without an address, when it is unreachable.
func collectorOrHostname(identity func(context.Context) (CollectorInfo, error)) CollectorInfo {
	ctx, cancel := context.WithTimeout(context.Background(), identityTimeout)
	defer cancel()
	if col, err := identity(ctx); err == nil && col.Name != "" {
		return col
	}
	host, err := os.Hostname()
	if err != nil {
		host = "unknown"
	}
	return CollectorInfo{Name: host, TailscaleIP: ""}
}

func localIdentity(ctx context.Context, env netEnv) (CollectorInfo, error) {
	st, err := env.LocalClient().Status(ctx)
	if err != nil {
		return CollectorInfo{}, err
	}
	return identityOf(st.Self.HostName, st.TailscaleIPs), nil
}

func identityOf(host string, ips []netip.Addr) CollectorInfo {
	col := CollectorInfo{Name: host, TailscaleIP: ""}
	for _, ip := range ips {
		if ip.Is4() {
			col.TailscaleIP = ip.String()
			return col
		}
	}
	if len(ips) > 0 {
		col.TailscaleIP = ips[0].String()
	}
	return col
}

// sendTest delivers ev through one real sink and returns its report line.
func sendTest(ctx context.Context, sc SinkConfig, col CollectorInfo, ev Event, deps notifyTestDeps) (string, bool) {
	prefix := fmt.Sprintf("%s %s", sc.Name, sc.Type)
	if err := sc.checkSecrets(); err != nil {
		return fmt.Sprintf("%s error: %v", prefix, err), false
	}
	makeSink := deps.newSink
	if makeSink == nil {
		makeSink = newSinkWithEnv
	}
	s, err := makeSink(sc, col, deps.env)
	if err != nil {
		return fmt.Sprintf("%s error: %v", prefix, err), false
	}
	id := ev.ID
	if sc.groupsMessages() {
		if id, err = newID(prefixBatch, deps.clock.Now(), nil); err != nil {
			return fmt.Sprintf("%s error: %v", prefix, err), false
		}
	}
	body, err := s.Render([]Event{ev}, id)
	if err != nil {
		return fmt.Sprintf("%s error: %v", prefix, err), false
	}
	loop := retryLoop{clock: deps.clock, jitter: func() float64 { return jitterFloor }, sink: s, last: time.Time{}}
	out := loop.run(ctx, body, id, nil, nil)
	switch out.Kind {
	case outcomeDelivered:
		return fmt.Sprintf("%s %d", prefix, out.Result.Status), true
	case outcomeCancelled:
		return fmt.Sprintf("%s error: timed out after retries (last: %s)", prefix, out.Result), false
	case outcomePermanent, outcomeExpired:
	}
	return fmt.Sprintf("%s %s", prefix, out.Result), false
}
