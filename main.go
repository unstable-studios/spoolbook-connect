// spoolbook-connect, by Unstable Studios. Built on Prusa Connect by Prusa
// Research; licensed under OCL v1.1 + Micro v1 + NoSaaS v1 + SWAtt v1 (LICENSE).

// Command spoolbook-connect is a Prusa Connect Local module that keeps
// spoolbook's spools in step with the Materials extension: a linked spool's
// amount left, and the prints that used it.
//
// This file is the SDK glue: the handshake, the settings, the event stream
// and the routes. What happens to an event is in internal/bridge.
package main

import (
	"context"
	_ "embed"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/prusa3d/prusa-connect/sdk/busapi"
	"github.com/prusa3d/prusa-connect/sdk/deviceapi"
	"github.com/prusa3d/prusa-connect/sdk/extension"
	"github.com/prusa3d/prusa-connect/sdk/routesapi"
	"github.com/prusa3d/prusa-connect/sdk/stateapi"
	"github.com/prusa3d/prusa-connect/sdk/wire"
	"github.com/prusa3d/prusa-connect/sdk/wirerpc"

	"github.com/unstable-studios/spoolbook-connect/internal/bridge"
	"github.com/unstable-studios/spoolbook-connect/internal/connect"
	"github.com/unstable-studios/spoolbook-connect/internal/pairing"
	"github.com/unstable-studios/spoolbook-connect/internal/setup"
	"github.com/unstable-studios/spoolbook-connect/internal/twins"
	"github.com/unstable-studios/spoolbook-connect/pkg/bridgekit"
	"github.com/unstable-studios/spoolbook-connect/pkg/spoolbook"
)

const name = "spoolbook"

// version is the release, kept equal to module.yaml's by release-please.
const version = "0.3.8" // x-release-please-version

//go:embed openapi.json
var openAPI []byte

// Settings are module.yaml's options.
type Settings struct {
	SpoolbookURL string `json:"spoolbook_url"`
	Token        string `json:"token"`
	Library      string `json:"library"`
}

func main() {
	if err := run(); err != nil {
		fmt.Fprintf(os.Stderr, "%s: %v\n", name, err)
		os.Exit(1)
	}
}

func run() error {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	// stderr goes to the host's log, which stamps the time; stdout is the wire
	log := slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{
		ReplaceAttr: func(groups []string, a slog.Attr) slog.Attr {
			if len(groups) == 0 && a.Key == slog.TimeKey {
				return slog.Attr{}
			}

			return a
		},
	}))

	line, err := wire.Handshake{
		Protocol: wire.ProtocolMajor,
		MinMinor: wire.MinMinor,
		MaxMinor: wire.MaxMinor,
		Address:  wire.StdioAddress,
	}.Line()
	if err != nil {
		return err
	}

	if _, err = os.Stdout.WriteString(line); err != nil {
		return err
	}

	serves := wirerpc.Methods{}

	conn, err := wirerpc.NewConn(stdio{}, wirerpc.Options{Role: wirerpc.RoleChild, Methods: serves})
	if err != nil {
		return err
	}

	kv := connect.KV{Records: stateapi.NewClient(conn)}
	materials := connect.Materials{Caller: routesapi.NewClient(conn)}
	b := bridge.New(kv, materials, log, time.Now)
	devices := connect.Devices{Fleet: deviceapi.NewClient(conn)}
	b.Devices = devices
	b.Names = devices

	wake := make(chan struct{}, 1)
	b.Wake = func() {
		select {
		case wake <- struct{}{}:
		default:
		}
	}

	nudge := make(chan struct{}, 1)
	poke := func() {
		select {
		case nudge <- struct{}{}:
		default:
		}
	}

	routes := &connect.Routes{
		Links: b.Links, Outbox: b.Outbox, Jobs: b.Jobs, Relinked: b.Relinked, Log: log, KV: kv,
		Spools: spoolsFor{materials}, Tools: spoolsFor{materials}, Opened: poke,
	}

	runner := &twins.Runner{
		KV: kv, Links: b.Links, Materials: materials, Relinked: b.Relinked, GTIN: materials.GTIN, Log: log,
	}
	runner.Made = b.Made
	b.NewSpool = poke
	routes.Twins, routes.Background = runner, ctx
	runner.Finish = func(ctx context.Context, s spoolbook.Spool) error {
		if err := b.Outbox.Finished(ctx, s, true); err != nil {
			return err
		}

		b.Wake()

		return nil
	}

	var once sync.Once

	serves[wirerpc.MethodInfo] = func(context.Context, wirerpc.Call) (any, error) {
		return routesapi.Describe(wirerpc.Info{
			Name:     name,
			Version:  extension.Version(version),
			Contract: wirerpc.Contract,
			Serves:   []wirerpc.Method{wirerpc.MethodConfigure},
		}, openAPI)
	}
	// token and library are optional in module.yaml: a fresh install starts
	// and pairs from its Connection tab, or takes a token entered in
	// Settings. Settings win when both are entered. Without either, only the
	// conversion of stored records runs, and the Connection tab and
	// GET /status say what to do. A session (delivery, the token check,
	// twins) runs while connected; disconnecting stops it.
	sess := &session{
		ctx: ctx, routes: routes, runner: runner, log: log,
		run: func(sctx context.Context, client *spoolbook.Client, library, settings string) error {
			// links, updates waiting and twins belong to one library: a
			// different one starts from nothing
			if err := bridgekit.Belongs(sctx, kv, library, twins.Prefix); err != nil {
				log.Warn("could not clear the last library's records", "error", err)
				return err
			}

			go deliver(sctx, b.Outbox, client, settings, wake, log)
			go twin(sctx, runner, routes, nudge, log)

			return nil
		},
	}

	serves[wirerpc.MethodConfigure] = wirerpc.Configure(func(_ context.Context, held Settings) error {
		// plugin.configure comes once, before any other call
		once.Do(func() {
			// a token in Settings wins; a library ID alone is ignored
			fromSettings := strings.TrimSpace(held.Token) != ""

			pair := &pairing.Manager{
				KV: kv, URL: held.SpoolbookURL, FromSettings: fromSettings, Log: log,
				Connect: func(p pairing.Paired) {
					client, why := setup.Client(p.URL, p.Token, p.Library)
					if why != "" {
						routes.SetSetup(why)
						return
					}

					sess.start(client, p.Library, bridgekit.SettingsHash(p.URL, p.Library, p.Token), setup.PairRefused)
				},
				Disconnect: func() { sess.stop(setup.NotPaired) },
			}
			routes.Pairing = pair

			// conversion first; the event stream and settles once it's done,
			// whether or not anything is connected yet
			go begin(ctx, kv, log, b.Links, b.Outbox, routes.SetConverting, func() {
				go follow(ctx, func(ctx context.Context, params busapi.SubscribeParams, onWindow func(busapi.Window) error) error {
					return busapi.Subscribe(ctx, conn, params, onWindow)
				}, &connect.Dispatcher{Handler: b, KV: kv, Log: log}, log)
				go settles(ctx, b)
				sess.ready()
			})

			if !fromSettings {
				routes.SetSetup(setup.NotPaired)

				if err := pair.Resume(ctx); err != nil {
					log.Warn("could not read the pairing", "error", err)
				}

				return
			}

			_ = pair.Resume(ctx) // a revoke left from an earlier pairing

			client, why := setup.Client(held.SpoolbookURL, held.Token, held.Library)
			if why != "" {
				routes.SetSetup(why)
				log.Warn("not sending to spoolbook until the settings are fixed", "why", why)

				return
			}

			sess.start(client, strings.TrimSpace(held.Library), bridgekit.SettingsHash(held.SpoolbookURL, held.Library, held.Token), setup.Refused)
		})

		return nil
	})
	serves[wirerpc.MethodShutdown] = func(context.Context, wirerpc.Call) (any, error) { return nil, nil }
	serves[routesapi.MethodServe] = routesapi.Serve(routes.Handler())

	return conn.Serve(ctx)
}

// TwinEvery is how often the library is read for spools to twin, besides
// whenever the Spools page opens.
const TwinEvery = 5 * time.Minute

// twin makes the twins the plan holds, every TwinEvery and when nudged. It
// does nothing until the first plan is applied (twins.Runner.Sync).
// A stale library (spoolbook down) waits for the next turn: twins are planned
// from what spoolbook has now, never from an old read.
func twin(ctx context.Context, runner *twins.Runner, routes *connect.Routes, nudge <-chan struct{}, log *slog.Logger) {
	tick := time.NewTicker(TwinEvery)
	defer tick.Stop()

	// an Apply a restart cut short runs again, once, before anything else
	resume := true

	for {
		lib, stale, err := routes.Library(ctx)
		if err == nil && !stale && resume {
			resume = false

			if job, err := runner.Job(ctx); err == nil && job != nil && job.State == twins.JobRunning {
				log.Info("applying the plan again after a restart")

				if err := runner.Begin(ctx, true); err == nil {
					if err := runner.Apply(ctx, *lib); err != nil {
						log.Warn("could not apply the plan", "error", err)
					}
				}
			}
		}

		if err == nil && !stale {
			if rep, err := runner.Sync(ctx, *lib); err != nil {
				log.Warn("could not make twins", "error", err)
			} else if rep.Done > 0 || len(rep.Failed) > 0 {
				log.Info("made twins", "done", rep.Done, "failed", len(rep.Failed), "waiting", rep.Waiting)
			}
		}

		select {
		case <-tick.C:
		case <-nudge:
		case <-ctx.Done():
			return
		}
	}
}

// begin converts the records an older version stored, then runs start: the
// event stream, the sender and the settler, which read them. It waits for the
// store (the host marks the module ready just after plugin.configure), then
// tries again until the conversion works, showing why while it doesn't. It
// runs nothing if the module stops first.
func begin(ctx context.Context, kv bridgekit.KV, log *slog.Logger, links *bridgekit.Links, outbox *bridgekit.Outbox, why func(string), start func()) {
	for wait := 100 * time.Millisecond; outbox.Ready(ctx) != nil; wait = min(wait*2, 10*time.Second) {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return
		}
	}

	for wait := 100 * time.Millisecond; ; wait = min(wait*2, 10*time.Second) {
		err := bridgekit.Migrate(ctx, kv, log, links, outbox)
		if err == nil {
			why("")
			start()

			return
		}

		why("Can't convert the stored links and queue. Trying again. " + err.Error())
		log.Warn("could not convert the stored records; trying again", "error", err, "in", wait.String())

		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return
		}
	}
}

// subscribe is busapi.Subscribe on the module's connection.
type subscribe func(ctx context.Context, params busapi.SubscribeParams, onWindow func(busapi.Window) error) error

// follow reads the event stream from where it last stopped, and opens it
// again when it ends. The wait before that grows until a window goes through:
// one that fails is read again, which is no progress.
func follow(ctx context.Context, subscribe subscribe, d *connect.Dispatcher, log *slog.Logger) {
	wait := time.Second

	for ctx.Err() == nil {
		// without its cursor it would start at the head and skip what was missed
		cursor, err := d.Cursor(ctx)
		if err == nil {
			params := busapi.SubscribeParams{Types: connect.Types, Resume: cursor}
			err = subscribe(ctx, params, func(w busapi.Window) error {
				err := d.Window(ctx, w)
				if err == nil {
					wait = time.Second
				}

				return err
			})
		}

		if err != nil && ctx.Err() == nil {
			log.Warn("event stream ended", "error", err, "again in", wait.String())
		}

		select {
		case <-time.After(wait):
		case <-ctx.Done():
		}

		wait = min(wait*2, time.Minute)
	}
}

// deliver sends the outbox when something is queued, and when the next retry
// is due.
func deliver(ctx context.Context, outbox *bridgekit.Outbox, client *spoolbook.Client, settings string, wake <-chan struct{}, log *slog.Logger) {
	// the store answers once the host marks the module ready, just after
	// plugin.configure
	for wait := 100 * time.Millisecond; outbox.Ready(ctx) != nil; wait = min(wait*2, 10*time.Second) {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return
		}
	}

	// a pause made under other settings is lifted; under these it holds
	if err := outbox.UseSettings(ctx, settings); err != nil {
		log.Warn("could not read the pause", "error", err)
	}

	for ctx.Err() == nil {
		next, err := outbox.Flush(ctx, client)
		if err != nil && ctx.Err() == nil {
			log.Warn("could not read the queue", "error", err)
			next = 30 * time.Second
		}

		if next == 0 {
			next = 5 * time.Minute
		}

		timer := time.NewTimer(next)
		select {
		case <-wake:
			// let a burst of events land first
			select {
			case <-time.After(time.Second):
			case <-ctx.Done():
			}
		case <-timer.C:
		case <-ctx.Done():
		}
		timer.Stop()
	}
}

// settles runs the settle worker once the store answers.
func settles(ctx context.Context, b *bridge.Bridge) {
	for wait := 100 * time.Millisecond; b.Outbox.Ready(ctx) != nil; wait = min(wait*2, 10*time.Second) {
		select {
		case <-time.After(wait):
		case <-ctx.Done():
			return
		}
	}

	b.RunSettles(ctx)
}

// spoolsFor reads Materials' spools and printer tools as the person asking.
type spoolsFor struct{ m connect.Materials }

func (s spoolsFor) Spools(ctx context.Context, principal string) ([]bridge.MaterialsSpool, error) {
	return s.m.As(principal).Spools(ctx)
}

func (s spoolsFor) PrinterTools(ctx context.Context, principal, deviceID string) ([]connect.PrinterTool, error) {
	return s.m.As(principal).PrinterTools(ctx, deviceID)
}

// stdio is the channel the host handed this process.
type stdio struct{}

func (stdio) Read(p []byte) (int, error)  { return os.Stdin.Read(p) }
func (stdio) Write(p []byte) (int, error) { return os.Stdout.Write(p) }
func (stdio) Close() error                { return os.Stdin.Close() }

// session is what runs while connected to a library: delivery, the token
// check and twins. It starts once the stored records are converted, and a
// disconnect stops it.
type session struct {
	ctx    context.Context
	routes *connect.Routes
	runner *twins.Runner
	log    *slog.Logger
	run    func(ctx context.Context, client *spoolbook.Client, library, settings string) error

	mu        sync.Mutex
	converted bool
	cancel    context.CancelFunc
	waiting   func()
}

// start connects: the routes read the library, and once the records are
// converted, delivery and twins run.
// refused is what the Connection tab says when spoolbook refuses the token:
// where to fix it depends on where it came from.
func (s *session) start(client *spoolbook.Client, library, settings, refused string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.cancel != nil {
		s.cancel()
	}

	sctx, cancel := context.WithCancel(s.ctx)
	s.cancel = cancel

	s.routes.SetSetup("")
	s.routes.SetHost(client.Host())
	s.routes.SetLibrary(client)
	s.runner.Use(client)
	s.log.Info("sending to spoolbook", "host", client.Host())

	// a check still running when this session stops says nothing after
	live := func(do func()) {
		s.mu.Lock()
		defer s.mu.Unlock()

		if sctx.Err() == nil {
			do()
		}
	}

	setSetup := func(why string) {
		if why == setup.Refused {
			why = refused
		}

		live(func() { s.routes.SetSetup(why) })
	}

	setName := func(self spoolbook.Self) { live(func() { s.routes.SetLibraryName(self) }) }

	go setup.Probe(sctx, client, setSetup, setName, s.log, setup.DefaultWaits)

	run := func() {
		// a library whose records can't be sorted isn't connected: nothing
		// may read or write the last library's records for it
		if err := s.run(sctx, client, library, settings); err != nil {
			s.stopLocked(setup.StoreDown)
		}
	}
	if s.converted {
		run()
	} else {
		s.waiting = run
	}
}

// stop disconnects, and says why on the Connection tab.
func (s *session) stop(why string) {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.stopLocked(why)
}

// stopLocked is stop, with s.mu held.
func (s *session) stopLocked(why string) {
	if s.cancel != nil {
		s.cancel()
		s.cancel = nil
	}

	s.waiting = nil
	s.routes.SetLibrary(nil)
	s.routes.SetHost("")
	s.routes.ClearLibraryName()
	s.runner.Use(nil)
	s.routes.SetSetup(why)
	s.log.Info("disconnected from spoolbook")
}

// ready marks the records converted, and runs a session waiting on it.
func (s *session) ready() {
	s.mu.Lock()
	defer s.mu.Unlock()

	s.converted = true
	if s.waiting != nil {
		s.waiting()
		s.waiting = nil
	}
}
