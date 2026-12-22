package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/netip"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"
	"tailscale.com/ipn"
	"tailscale.com/ipn/ipnstate"
	"tailscale.com/paths"
	"tailscale.com/prober"
	"tailscale.com/tstime"
)

// version is set with -ldflags "-X main.version=…". Empty falls back
// to the build info version, then "dev".
var version = ""

const (
	exitUsage         = 2
	httpHeaderTimeout = 5 * time.Second
)

type app struct {
	cfg    *Config
	env    netEnv
	log    *slog.Logger
	clock  tstime.Clock
	pub    *publisher
	stdout io.Writer
	socket string
	listen string
	ui     bool
	// once is true for --once. That command still builds an alerter, so the
	// collector health watch reads this flag on its own.
	once bool
	// dynamic holds the entries read from targets.json when the UI is on.
	dynamic []dynamicTarget
	// uiRoutes holds the entries read from routes.json when the UI is on.
	uiRoutes []dynamicRoute
	// silences holds the entries read from silences.json when the UI is on.
	silences *silenceStore
	// degrade is the path/latency degradation tracker.
	degrade *degradeTracker
	// registry is the live target registry built by startCollectors.
	registry *runtimeRegistry
	resolver *tsResolver
	presence *presence
	class    *classifier
	learner  *learner
	alerts   *alerter
	notify   *notifier
	metrics  prometheus.Registerer
	// collector identifies this node in notification payloads.
	collector CollectorInfo
	watch     func(context.Context, ipn.NotifyWatchOpt) (ipnWatch, error)
	probeMu   sync.Mutex
	probes    map[string]*sync.Mutex
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "check-config" {
		return runCheckConfig(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "notify-test" {
		return runNotifyTest(args[1:], stdout, stderr)
	}
	flags, err := parseRunFlags(args, stderr)
	if err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	if *flags.version {
		_, _ = fmt.Fprintln(stdout, versionString())
		return 0
	}
	log, err := newLogger(stderr, effectiveLogLevel(*flags.logLevel, os.Getenv("TAIL_WATCH_LOG_LEVEL")))
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "log level: %v\n", err)
		return exitUsage
	}
	slog.SetDefault(log)
	path := resolveConfigPath(*flags.config, os.Getenv("TAIL_WATCH_CONFIG"))
	cfg, err := loadConfig(path)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	ui, uiErr := openUI(cfg, *flags.ui, *flags.once)
	if uiErr != nil {
		_, _ = fmt.Fprintln(stderr, uiErr)
		return 1
	}
	socket := socketPath(*flags.socket)
	a := &app{
		cfg:    cfg,
		env:    newKernelEnv(socket),
		log:    log,
		clock:  tstime.StdClock{},
		pub:    newPublisher(),
		stdout: stdout,
		socket: socket,
		listen: cfg.ListenAddr(*flags.listen),
		ui:     ui,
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
	a.pub.add(debugConsumer{log: log})
	if !a.loadStores(*flags.once, stderr) {
		return 1
	}
	// --once does not resolve secrets, so it builds no setec store.
	// The store opens before preflight, so an unreachable server exits
	// without tailscaled, and before resolveSecrets, so startup fails fast.
	closeSetec, code := a.openSetec(*flags.once, stderr)
	if code != 0 {
		return code
	}
	defer closeSetec()
	if cfg.Collector.LocalOnly {
		a.localOnlyIdentity()
	} else {
		a.bindResolver()
		if preflightErr := a.preflight(context.Background()); preflightErr != nil {
			_, _ = fmt.Fprintf(stderr, "%v\n", preflightErr)
			return 1
		}
	}
	if *flags.once {
		a.once = true
		return a.runOnce()
	}
	if notifyErr := a.buildNotifier(); notifyErr != nil {
		_, _ = fmt.Fprintf(stderr, "%v\n", notifyErr)
		return 1
	}
	return a.runServer()
}

// runFlags are the collector's flags. Pointers stay nil only for --ui,
// which registerUIFlag leaves unset until the flag is given.
type runFlags struct {
	config   *string
	listen   *string
	socket   *string
	once     *bool
	ui       **bool
	version  *bool
	logLevel *string
}

func parseRunFlags(args []string, stderr io.Writer) (runFlags, error) {
	fs := flag.NewFlagSet("tail-watch", flag.ContinueOnError)
	fs.SetOutput(stderr)
	parsed := runFlags{
		config:   fs.String("config", "", "config file path (overrides TAIL_WATCH_CONFIG)"),
		listen:   fs.String("listen", "", "HTTP listen address (overrides collector.listen)"),
		socket:   fs.String("socket", "", "tailscaled LocalAPI socket"),
		once:     fs.Bool("once", false, "run every check once and exit"),
		ui:       registerUIFlag(fs),
		version:  fs.Bool("version", false, "print version and exit"),
		logLevel: fs.String("log-level", "", "log level: debug, info, warn, error (overrides TAIL_WATCH_LOG_LEVEL)"),
	}
	return parsed, fs.Parse(args)
}

// openSetec builds the setec store unless once is set or the config names
// no setec secret. The returned function stops the store's poller.
func (a *app) openSetec(once bool, stderr io.Writer) (func(), int) {
	noop := func() {}
	if once {
		return noop, 0
	}
	st, err := applySetec(context.Background(), a.cfg, a.env, a.log)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%v\n", err)
		return noop, 1
	}
	if st == nil {
		return noop, 0
	}
	return func() { _ = st.Close() }, 0
}

// loadStores reads the UI files and merges them when the UI is on. A false
// return means startup must stop; the error is already on stderr.
func (a *app) loadStores(once bool, stderr io.Writer) bool {
	if routeErr := a.loadRouteFile(once); routeErr != nil {
		_, _ = fmt.Fprintf(stderr, "%v\n", routeErr)
		return false
	}
	if dynErr := a.loadDynamicTargets(once); dynErr != nil {
		_, _ = fmt.Fprintf(stderr, "%v\n", dynErr)
		return false
	}
	if a.ui {
		a.cfg.mergeRoutes(a.uiRoutes, a.log)
		a.cfg.mergeDynamic(a.dynamic, a.log)
	}
	a.loadSilenceFile(once)
	return true
}

// loadSilenceFile reads silences.json when the UI is on, after dynamic
// monitors are merged. --once does not look at the file. When the UI is off
// the file is left unread, with a warning if it exists. A file that cannot
// be decoded is logged and startup continues with no silences.
func (a *app) loadSilenceFile(once bool) {
	dir := a.cfg.Collector.StateDir
	if dir == "" || once {
		return
	}
	path := filepath.Join(dir, silencesFileName)
	if !a.ui {
		if _, err := os.Stat(path); err == nil {
			a.log.Warn(silencesFileName+" is present but the UI is off; leaving it unread", "file", path)
		}
		return
	}
	a.silences = loadSilences(dir, silenceNames(a.cfg), a.clock, a.log)
	a.registerSilenceGauge()
}

// silenceNames is the monitors a stored silence may name: configured and
// dynamic targets, not learned routers.
func silenceNames(cfg *Config) map[string]bool {
	names := make(map[string]bool)
	if cfg == nil {
		return names
	}
	for _, t := range cfg.Targets {
		if t.Name != "" && !t.Implicit {
			names[t.Name] = true
		}
	}
	return names
}

// registerSilenceGauge exports tailwatch_silences_active when the UI is on.
// The value is computed at scrape time from the published map and the clock.
func (a *app) registerSilenceGauge() {
	if a == nil || !a.ui || a.silences == nil {
		return
	}
	a.metricRegisterer().MustRegister(prometheus.NewGaugeFunc(prometheus.GaugeOpts{
		Namespace: metricNamespace,
		Name:      "silences_active",
		Help:      "Active maintenance silences.",
	}, func() float64 {
		if a.silences == nil || a.clock == nil {
			return 0
		}
		return float64(a.silences.activeCount(a.clock.Now()))
	}))
}

// registerUIFlag adds the tri-state --ui flag. The returned pointer stays nil
// unless the flag is given, so --ui=false can override collector.ui.
func registerUIFlag(fs *flag.FlagSet) **bool {
	var value *bool
	fs.BoolFunc("ui", "serve the monitor UI and API (overrides collector.ui; --ui=false turns it off)",
		func(v string) error {
			on, err := strconv.ParseBool(v)
			if err != nil {
				return err
			}
			value = &on
			return nil
		})
	return &value
}

// openUI decides whether the monitor UI is on and rejects authorization when
// that UI is off. --once does not serve the API, so it skips the role check.
func openUI(cfg *Config, flag *bool, once bool) (bool, error) {
	ui, err := resolveUI(cfg, flag, once)
	if err != nil || once {
		return ui, err
	}
	return ui, cfg.requireAuthzUI(ui)
}

// resolveUI decides whether the monitor UI is on. --once ignores it, it is
// unavailable in local-only mode, and it needs a state_dir to keep the
// monitors it creates.
func resolveUI(cfg *Config, flag *bool, once bool) (bool, error) {
	if once || !cfg.UIEnabled(flag) {
		return false, nil
	}
	if cfg.Collector.LocalOnly {
		return false, errUILocalOnly
	}
	if cfg.Collector.StateDir == "" {
		return false, errors.New("the UI needs collector.state_dir to store monitors")
	}
	return true, nil
}

// buildNotifier resolves every sink secret and opens the notification state.
// It runs before the prober so a bad secret or a corrupt snapshot stops startup.
func (a *app) buildNotifier() error {
	if err := a.cfg.resolveSecrets(); err != nil {
		return err
	}
	for _, sc := range a.cfg.Sinks {
		if sc.Type == sinkWebhook && !sc.Secret.isSet() {
			a.log.Warn("webhook sink is unsigned: no secret_env, secret_file or secret_setec", "sink", sc.Name)
		}
	}
	if len(a.cfg.Sinks) == 0 {
		return nil
	}
	n, err := newNotifier(notifierConfig{
		Clock: a.clock, Log: a.log, Sinks: a.cfg.Sinks, Collector: a.collector,
		StateDir: a.cfg.Collector.StateDir, Alerts: nil, Tags: nil, Registry: a.metricRegisterer(),
		NewSink: nil, Env: a.env, Jitter: nil, IntakeCap: 0, Silences: a.silences,
		DegradeActive: nil, OnDegradedQueued: nil,
	})
	if err != nil {
		return err
	}
	n.routes.Store(newRouteTable(a.cfg.Routes))
	a.notify = n
	return nil
}

func runCheckConfig(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("check-config", flag.ContinueOnError)
	fs.SetOutput(stderr)
	configFlag := fs.String("config", "", "config file path (overrides TAIL_WATCH_CONFIG)")
	uiFlag := registerUIFlag(fs)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsage
	}
	path := resolveConfigPath(*configFlag, os.Getenv("TAIL_WATCH_CONFIG"))
	cfg, err := loadConfig(path)
	if err != nil {
		_, _ = fmt.Fprintf(stderr, "%v\n", err)
		return 1
	}
	if uiErr := cfg.requireAuthzUI(cfg.UIEnabled(*uiFlag)); uiErr != nil {
		_, _ = fmt.Fprintf(stderr, "%v\n", uiErr)
		return 1
	}
	for _, r := range cfg.Routes {
		_, _ = fmt.Fprintln(stdout, describeRoute(r))
	}
	for _, t := range cfg.Targets {
		_, _ = fmt.Fprintf(stdout, "%s interval=%s timeout=%s network=%s checks=%s %s\n",
			t.Name, t.Interval, t.Timeout, t.Network, formatChecks(t.Checks),
			targetRouteLine(t, cfg.Routes, cfg.Sinks))
	}
	for _, s := range cfg.Sinks {
		_, _ = fmt.Fprintln(stdout, describeSink(s))
	}
	if cfg.Heartbeat != nil {
		_, _ = fmt.Fprintf(stdout, "heartbeat interval=%s\n", cfg.Heartbeat.Interval)
	}
	return 0
}

func (a *app) bindResolver() {
	a.resolver = newTSResolver(a.clock, a.log, func(ctx context.Context) (*ipnstate.Status, error) {
		return a.env.LocalClient().Status(ctx)
	})
	a.resolver.presence = a.presence
	for i := range a.cfg.Targets {
		a.bindChecks(&a.cfg.Targets[i])
	}
}

func (a *app) bindChecks(t *Target) {
	if a == nil || t == nil {
		return
	}
	for j, c := range t.Checks {
		if b, ok := c.(checkBinder); ok {
			t.Checks[j] = b.bind(a.clock, a.resolver)
		}
	}
}

func (a *app) watchBus(ctx context.Context, mask ipn.NotifyWatchOpt) (ipnWatch, error) {
	if a.watch != nil {
		return a.watch(ctx, mask)
	}
	return a.env.LocalClient().WatchIPNBus(ctx, mask)
}

func (a *app) metricRegisterer() prometheus.Registerer {
	if a != nil && a.metrics != nil {
		return a.metrics
	}
	return prometheus.DefaultRegisterer
}

func (a *app) probeLock(target, check string) *sync.Mutex {
	a.probeMu.Lock()
	defer a.probeMu.Unlock()
	if a.probes == nil {
		a.probes = map[string]*sync.Mutex{}
	}
	key := target + "\x00" + check
	lk := a.probes[key]
	if lk == nil {
		lk = &sync.Mutex{}
		a.probes[key] = lk
	}
	return lk
}

func (a *app) schedule(ctx context.Context, p *prober.Prober) []func() error {
	reg := a.startCollectors(ctx, p)
	reg.mu.Lock()
	defer reg.mu.Unlock()
	var out []func() error
	for _, stops := range reg.probes {
		out = append(out, stops...)
	}
	return out
}

func (a *app) startCollectors(ctx context.Context, p *prober.Prober) *runtimeRegistry {
	// Routes and dynamic monitors are merged in run, before the notifier.
	// presence stays nil in local-only mode; its methods are nil-safe.
	if !a.cfg.Collector.LocalOnly {
		a.presence = newPresence(a.log, a.clock, a.watchBus)
		a.bindResolver()
	}
	targets := make([]*Target, len(a.cfg.Targets))
	for i := range a.cfg.Targets {
		targets[i] = &a.cfg.Targets[i]
		a.bindChecks(targets[i])
	}
	reg := newRuntimeRegistry(ctx, a, proberStarter{p: p})
	a.registry = reg
	var routes *atomic.Pointer[routeTable]
	if a.notify != nil {
		routes = &a.notify.routes
	}
	al, err := newAlerter(alertConfig{
		Clock:      a.clock,
		Targets:    targets,
		Parents:    configuredParents(targets),
		Recheck:    reg.enqueueRecheck,
		Registerer: a.metricRegisterer(),
		QueueCap:   0,
		Routes:     routes,
	})
	if err != nil && a.log != nil {
		a.log.ErrorContext(ctx, "parent graph", "err", err)
	}
	a.alerts = al
	context.AfterFunc(ctx, al.stopDrain)
	al.addConsumer(transitionLog{log: a.log})
	if a.notify != nil {
		a.notify.attach(al, a.presence.TagsFor)
		al.addConsumer(a.notify)
	}
	reg.alert = al
	reg.seed(targets)
	a.class = newClassifier(a.presence, a.env, a.log, a.clock, a.metricRegisterer(), targets, reg)
	a.presence.setHandler(a.class.nodeForTarget)
	a.class.addConsumer(classifiedDebug{log: a.log})
	a.class.addConsumer(al)
	a.attachDegrade(al)
	a.pub.add(a.class)
	a.learner = newLearner(a.class)
	if a.notify != nil {
		a.notify.restoreOpen(targetNames(targets), al, a.class)
		a.notify.Start(ctx)
	}
	go a.presence.run(ctx)
	if !a.cfg.Collector.LocalOnly {
		go a.learner.run(ctx)
	}
	var ready <-chan struct{}
	if !a.cfg.Collector.LocalOnly && !a.once {
		var notify healthNotifier
		var restored *announcedImpairment
		if a.notify != nil {
			notify = a.notify
			restored = a.notify.restoredImpairment()
		}
		health := newSelfHealth(selfHealthConfig{
			Log:        a.log,
			Clock:      a.clock,
			Watch:      a.watchBus,
			Alerter:    a.alerts,
			Notifier:   notify,
			Registerer: a.metricRegisterer(),
			Restored:   restored,
		})
		ready = health.ready
		go health.run(ctx)
	}
	a.scheduleStartup(ctx, reg, targets, ready)
	return reg
}

// scheduleStartup starts every probe at once when ready is nil. Otherwise it
// starts network: local probes, waits for the health watch, then starts the
// rest. ready is nil when the watch is not running.
func (a *app) attachDegrade(al *alerter) {
	if a.once {
		return
	}
	var degradeSink degradedConsumer
	if a.notify != nil {
		degradeSink = a.notify
	}
	degrade := newDegradeTracker(degradeTrackerConfig{
		Clock:      a.clock,
		Log:        a.log,
		Defaults:   a.cfg.Degrade,
		PerTarget:  a.cfg.TargetDegrade,
		StateOf:    al.stateOf,
		GenOf:      al.genOf,
		Sink:       degradeSink,
		Registerer: a.metricRegisterer(),
	})
	if a.notify != nil {
		a.notify.mu.Lock()
		a.notify.cfg.DegradeActive = degrade.activeNotices
		a.notify.cfg.OnDegradedQueued = degrade.recordEventQueued
		a.notify.mu.Unlock()
	}
	a.degrade = degrade
	a.class.addConsumer(degrade)
}

func (a *app) scheduleStartup(ctx context.Context, reg *runtimeRegistry, targets []*Target, ready <-chan struct{}) {
	if ready == nil {
		for _, t := range targets {
			a.addStartupTarget(ctx, reg, t)
		}
		return
	}
	var tailnet []*Target
	for _, t := range targets {
		if t != nil && t.Network == NetworkLocal {
			a.addStartupTarget(ctx, reg, t)
			continue
		}
		tailnet = append(tailnet, t)
	}
	a.waitSelfHealth(ctx, ready)
	for _, t := range tailnet {
		a.addStartupTarget(ctx, reg, t)
	}
}

func (a *app) addStartupTarget(ctx context.Context, reg *runtimeRegistry, t *Target) {
	if addErr := reg.AddTarget(t); addErr != nil && a.log != nil {
		a.log.ErrorContext(ctx, "add target", "target", t.Name, "err", addErr)
	}
}

func (a *app) waitSelfHealth(ctx context.Context, ready <-chan struct{}) {
	clock := a.clock
	if clock == nil {
		clock = tstime.StdClock{}
	}
	timer, ch := clock.NewTimer(selfHealthStartWait)
	defer timer.Stop()
	select {
	case <-ready:
	case <-ctx.Done():
	case <-ch:
	}
}

// targetNames is the set of names that count as configured for restoreOpen:
// YAML and dynamic targets, so an open incident on a UI monitor is restored.
func targetNames(targets []*Target) map[string]bool {
	names := make(map[string]bool, len(targets))
	for _, t := range targets {
		names[t.Name] = true
	}
	return names
}

func (a *app) runOnce() int {
	col := new(collectConsumer)

	a.pub.add(col)
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	p := prober.New().WithSpread(true).WithMetricNamespace("tailwatch").WithOnce(true)
	probes := a.schedule(ctx, p)
	done := make(chan struct{})
	go func() {
		p.Wait()
		close(done)
	}()
	select {
	case <-ctx.Done():
		for _, stop := range probes {
			_ = stop()
		}
		return 0
	case <-done:
	}
	failed := false
	for _, res := range col.snapshot() {
		_, _ = fmt.Fprintln(a.stdout, formatResult(res))
		if res.Err != nil {
			failed = true
		}
	}
	if failed {
		return 1
	}
	return 0
}

func (a *app) runServer() int {
	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	p := prober.New().WithSpread(true).WithMetricNamespace("tailwatch")
	probes := a.schedule(ctx, p)
	if hb := a.cfg.Heartbeat; hb != nil {
		beat := newHeartbeat(*hb, a.clock, a.log, a.env, a.alerts.FirstRoundDone(), a.metricRegisterer())
		go beat.run(ctx)
	}
	mux := http.NewServeMux()
	mux.Handle("/", accessLogged(a.log, p.StatusHandler(prober.WithTitle("tail-watch"))))
	mux.Handle("/metrics", promhttp.Handler())
	mux.HandleFunc("/healthz", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, "ok\n")
	})
	a.mountMonitorUI(mux)
	srv := &http.Server{
		Addr:              a.listen,
		Handler:           mux,
		ReadHeaderTimeout: httpHeaderTimeout,
	}
	errCh := make(chan error, 1)
	go func() {
		if err := srv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			errCh <- err
		}
	}()
	a.log.Info("listening", "addr", a.listen)
	select {
	case err := <-errCh:
		a.log.Error("http server", "err", err)
		_, _ = fmt.Fprintf(os.Stderr, "http server: %v\n", err)
		for _, stop := range probes {
			_ = stop()
		}
		return 1
	case <-ctx.Done():
	}
	shutCtx, cancel := context.WithTimeout(context.Background(), maxTimeout(a.cfg)+5*time.Second)
	defer cancel()
	for _, stop := range probes {
		_ = stop()
	}
	if a.notify != nil {
		a.notify.Stop()
	}
	if err := srv.Shutdown(shutCtx); err != nil {
		a.log.Error("shutdown", "err", err)
	}
	return 0
}

// mountMonitorUI serves the monitor API when the UI is on. When it is off,
// /ui/ and /api/v1/ answer 404 explicitly, since "/" would otherwise catch them.
func (a *app) mountMonitorUI(mux *http.ServeMux) {
	if !a.ui {
		mux.HandleFunc("/ui/", http.NotFound)
		mux.HandleFunc("/api/v1/", notFoundJSON)
		return
	}
	mgr := newMonitorManager(a.cfg, a.dynamic, a.registry, a.alerts, a.log)
	mgr.env = a.env
	mgr.clock = a.clock
	if a.silences != nil {
		mgr.silences = a.silences
	}
	mgr.degrade = a.degrade
	mgr.bindChecks = a.bindChecks
	mgr.peers = a.presence
	mgr.routeEntries = slices.Clone(a.uiRoutes)
	if a.notify != nil {
		mgr.closeIncident = a.notify.closeRemoved
		mgr.published = &a.notify.routes
	}
	a.installCallerResolver(mgr)
	mgr.routes(mux)
	mux.Handle("/ui/", uiHandler())
	a.log.Info("monitor write API enabled", "addr", a.listen)
	if !loopbackListen(a.listen) {
		a.log.Warn("monitor write API is reachable beyond loopback; access is controlled only by the network",
			"addr", a.listen)
	}
	if auth := a.cfg.Collector.Authorization; auth.On() {
		a.log.Info("ui authorization enabled", "capability", auth.Capability, "service", auth.Service != "")
		if !loopbackListen(a.listen) {
			a.log.Warn("direct connections have no identity and are denied", "addr", a.listen)
		}
	}
}

// installCallerResolver wires WhoIs for the audit log, and the role check when
// collector.authorization is set. A zero LocalClient has no socket, which is
// the test fake; production kernelEnv always sets one. Skipping that client
// avoids asking the host tailscaled from a unit test. Authorization on still
// installs it, so a missing socket denies requests instead of permitting them.
func (a *app) installCallerResolver(mgr *monitorManager) {
	if a == nil || a.env == nil || mgr == nil || a.cfg == nil {
		return
	}
	client := a.env.LocalClient()
	if client == nil {
		return
	}
	auth := a.cfg.Collector.Authorization
	wired := client.Socket != "" || client.UseSocketOnly
	if !auth.On() && !wired {
		return
	}
	mgr.authz = newResolver(client, auth)
	if auth.On() {
		mgr.authorize = mgr.authorizeRequest
	}
}

// localOnlyIdentity sets the payload identity from the hostname and logs it.
// Local-only mode never contacts tailscaled, so there is no Tailscale IP.
func (a *app) localOnlyIdentity() {
	host, err := os.Hostname()
	if err != nil {
		a.log.Warn("hostname unavailable", "err", err)
	}
	a.collector = CollectorInfo{Name: host, TailscaleIP: ""}
	a.log.Info("collector identity", "hostname", host, "local_only", true)
}

func (a *app) preflight(ctx context.Context) error {
	st, err := a.env.LocalClient().Status(ctx)
	if err != nil {
		return fmt.Errorf("tailscaled is not reachable at %s: %w", a.socket, err)
	}
	var prefs *ipn.Prefs
	if runtime.GOOS == "linux" && hasRemoteSubnet(a.cfg.Targets) {
		prefs, err = a.env.LocalClient().GetPrefs(ctx)
		if err != nil {
			return fmt.Errorf("tailscaled is not reachable at %s: %w", a.socket, err)
		}
	}
	res, err := evaluatePreflight(preflightInput{
		Status:  st,
		Prefs:   prefs,
		Targets: a.cfg.Targets,
		GOOS:    runtime.GOOS,
		Socket:  a.socket,
	})
	a.collector = collectorFrom(res)
	if res.Hostname != "" || len(res.IPs) > 0 || len(res.Tags) > 0 {
		a.log.InfoContext(ctx, "collector identity", "hostname", res.Hostname, "ips", res.IPs, "tags", res.Tags)
	}
	for _, w := range res.Warnings {
		a.log.WarnContext(ctx, w)
	}
	return err
}

type preflightInput struct {
	Status  *ipnstate.Status
	Prefs   *ipn.Prefs
	Targets []Target
	GOOS    string
	Socket  string
}

type preflightResult struct {
	Hostname string
	IPs      []string
	Tags     []string
	Warnings []string
}

func evaluatePreflight(in preflightInput) (preflightResult, error) {
	var res preflightResult
	if in.Status == nil {
		return res, fmt.Errorf("tailscaled is not reachable at %s", in.Socket)
	}
	if in.Status.BackendState != ipn.Running.String() {
		return res, fmt.Errorf("tailscaled state is %s; run tailscale up", in.Status.BackendState)
	}
	if in.Status.Self != nil {
		res.Hostname = in.Status.Self.HostName
		if in.Status.Self.Tags != nil {
			res.Tags = in.Status.Self.Tags.AsSlice()
		}
	}
	for _, ip := range in.Status.TailscaleIPs {
		res.IPs = append(res.IPs, ip.String())
	}
	if !slices.Contains(res.Tags, "tag:monitor") {
		res.Warnings = append(res.Warnings, "node is missing tag:monitor")
	}
	if in.Status.ExitNodeStatus != nil {
		res.Warnings = append(res.Warnings, "exit node is active; notifications will route through the exit node")
	}
	if !in.Status.TUN {
		return res, errors.New("tailscaled is using userspace networking; tail-watch requires kernel-mode tailscaled")
	}
	if in.GOOS == "linux" && hasRemoteSubnet(in.Targets) {
		if in.Prefs == nil || !in.Prefs.RouteAll {
			return res, errors.New("remote subnet targets require accepted routes; run tailscale set --accept-routes")
		}
	}
	return res, nil
}

func formatResult(res Result) string {
	name := ""
	if res.Target != nil {
		name = res.Target.Name
	}
	if res.Err != nil {
		return fmt.Sprintf("%s %s fail %s", name, res.Check, res.Err)
	}
	return fmt.Sprintf("%s %s ok %s", name, res.Check, res.Latency)
}

func maxTimeout(cfg *Config) time.Duration {
	var m time.Duration
	if cfg != nil {
		for _, t := range cfg.Targets {
			if t.Timeout > m {
				m = t.Timeout
			}
		}
	}
	if m <= 0 {
		m = defaultTimeout
	}
	return m
}

func socketPath(flag string) string {
	if flag != "" {
		return flag
	}
	return paths.DefaultTailscaledSocket()
}

func effectiveLogLevel(flag, env string) string {
	if flag != "" {
		return flag
	}
	if env != "" {
		return env
	}
	return "info"
}

func newLogger(w io.Writer, level string) (*slog.Logger, error) {
	var lvl slog.Level
	switch strings.ToLower(level) {
	case "debug":
		lvl = slog.LevelDebug
	case "info":
		lvl = slog.LevelInfo
	case "warn", "warning":
		lvl = slog.LevelWarn
	case "error":
		lvl = slog.LevelError
	default:
		return nil, fmt.Errorf("unknown log level %q", level)
	}
	return slog.New(slog.NewJSONHandler(w, &slog.HandlerOptions{Level: lvl,
		AddSource:   false,
		ReplaceAttr: nil,
	})), nil
}

// checkStarter schedules one check and returns a function that stops it.
type checkStarter interface {
	Start(t *Target, chk check, run func(context.Context) error) (func() error, error)
}

// runtimeRegistry fans target changes out to alerting and check scheduling.
// Alert state is registered before the check is scheduled.
type runtimeRegistry struct {
	app    *app
	alert  targetRegistry
	start  checkStarter
	mu     sync.Mutex
	probes map[string][]func() error
	byName map[string]*Target
	known  map[string]bool
	pool   *recheckPool
}

func (r *runtimeRegistry) AddTarget(t *Target) error {
	if t == nil {
		return nil
	}
	seeded := r.takeSeed(t.Name)
	if !seeded && r.app != nil {
		r.app.bindChecks(t)
	}
	if !seeded {
		if err := r.registerNew(t); err != nil {
			return err
		}
	}
	r.mu.Lock()
	if r.byName == nil {
		r.byName = map[string]*Target{}
	}
	r.byName[t.Name] = t
	r.mu.Unlock()
	if r.start == nil {
		return nil
	}
	for _, chk := range t.Checks {
		target := t
		probe := chk
		stop, err := r.start.Start(target, probe, func(ctx context.Context) error {
			if r.app == nil {
				return nil
			}
			return r.app.execute(ctx, target, probe).Err
		})
		if err != nil {
			return err
		}
		r.mu.Lock()
		r.probes[target.Name] = append(r.probes[target.Name], stop)
		r.mu.Unlock()
	}
	return nil
}

// registerNew registers a target that was not seeded at startup. A dynamic
// target joins the classifier first, so its parent edge is in the alerter's
// graph before the alerter registers it.
func (r *runtimeRegistry) registerNew(t *Target) error {
	classify := t.Dynamic && !t.Implicit && r.app != nil && r.app.class != nil
	if classify {
		if err := r.app.class.AddConfigured(context.Background(), t); err != nil {
			return err
		}
	}
	if r.alert == nil {
		return nil
	}
	if err := r.alert.AddTarget(t); err != nil {
		if classify {
			r.app.class.RemoveConfigured(context.Background(), t.Name)
		}
		return err
	}
	return nil
}

func (r *runtimeRegistry) RemoveTarget(name string) error {
	if r.alert != nil {
		if err := r.alert.RemoveTarget(name); err != nil {
			return err
		}
		if d, ok := r.alert.(interface{ DiscardPendingRestore(string) }); ok {
			d.DiscardPendingRestore(name)
		}
	}
	r.mu.Lock()
	dynamic := r.byName[name] != nil && r.byName[name].Dynamic
	r.mu.Unlock()
	if dynamic && r.app != nil && r.app.class != nil {
		r.app.class.RemoveConfigured(context.Background(), name)
	}
	r.mu.Lock()
	stops := r.probes[name]
	delete(r.probes, name)
	delete(r.byName, name)
	delete(r.known, name)
	r.mu.Unlock()
	var err error
	for _, stop := range stops {
		err = errors.Join(err, stop())
	}
	return err
}

func (r *runtimeRegistry) IsDown(name string) bool {
	if r.alert == nil {
		return false
	}
	return r.alert.IsDown(name)
}

func (r *runtimeRegistry) UpdateParents(parents map[string]string) error {
	if r.alert == nil {
		return nil
	}
	return r.alert.UpdateParents(parents)
}

type proberStarter struct {
	p *prober.Prober
}

func (s proberStarter) Start(t *Target, chk check, run func(context.Context) error) (func() error, error) {
	if s.p == nil || t == nil {
		return func() error { return nil }, nil
	}
	pr := s.p.Run(t.Name+"/"+chk.String(), t.Interval, prober.Labels{
		labelTarget: t.Name,
		"check":     chk.String(),
		"site":      t.Site,
	}, prober.ProbeClass{
		Class:   chk.Kind(),
		Timeout: t.Timeout,
		Probe:   run,

		Labels:      nil,
		Concurrency: 0,
		Metrics:     nil,
	})
	return pr.Close, nil
}

type classifiedDebug struct {
	log *slog.Logger
}

func (d classifiedDebug) ObserveClassified(cl Classified) {
	if d.log == nil {
		return
	}
	name := ""
	if cl.Target != nil {
		name = cl.Target.Name
	}
	d.log.Debug(
		"classified",
		"target", name,
		"check", cl.Check,
		"layer", string(cl.Layer),
		"parent", cl.Parent,
		"path", cl.Path.Kind,
	)
}

func versionString() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" {
		return info.Main.Version
	}
	return "dev"
}

// collectorFrom picks the payload identity: the node's hostname and its first
// Tailscale IPv4 address, or IPv6 when it has none.
func collectorFrom(res preflightResult) CollectorInfo {
	col := CollectorInfo{Name: res.Hostname, TailscaleIP: ""}
	for _, ip := range res.IPs {
		if addr, err := netip.ParseAddr(ip); err == nil && addr.Is4() {
			col.TailscaleIP = ip
			return col
		}
	}
	if len(res.IPs) > 0 {
		col.TailscaleIP = res.IPs[0]
	}
	return col
}
