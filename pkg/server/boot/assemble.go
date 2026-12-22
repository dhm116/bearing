package boot

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"

	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/trace"

	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/adapter"
	"bearing.example/pkg/clock"
	"bearing.example/pkg/model"
	"bearing.example/pkg/query"
	"bearing.example/pkg/server"
	"bearing.example/pkg/store"
	"bearing.example/pkg/telemetry"
	"bearing.example/pkg/vocab"
)

// childPath is the only PATH an adapter gets.
const childPath = "/usr/bin:/bin"

// childDir is where an adapter starts, so it does not inherit whatever
// directory the server was started in (a home directory, a checkout, a
// directory others can write). Its arguments are resolved from here, so an
// operator names absolute paths.
const childDir = "/"

// Env is what Assemble reads from the process, replaceable in tests.
type Env struct {
	// Getenv reads secrets; nil means os.Getenv.
	Getenv func(string) string
	// Clock is the time source; nil means clock.Real.
	Clock clock.Clock
	// Operator reads and verifies the operator module: its zero value runs
	// the git on PATH. Tests replace its Git.
	Operator vocab.OperatorLoader
	// CheckOwner is C-OPS-3's owner check, applied to the adapter directories;
	// nil means the service user or root. Tests replace it.
	CheckOwner func(os.FileInfo) error
}

// Running is a server that has been assembled and not yet run: its store is
// open and its listeners are configured.
type Running struct {
	// ActiveKinds maps every source to the kinds its adapter declares that
	// the vocabulary holds. A source with none is not run, and its entry is
	// empty: empty here means no kinds, unlike an empty enabled_kinds.
	ActiveKinds map[string][]model.Kind

	srv    *server.Server
	api    *server.API
	listen server.ListenConfig
	st     store.Store
	procs  []*managed
	// remotes are the adapters at an address.
	remotes []*adapter.Remote
	// sockets is the private directory of the local adapters' sockets.
	sockets string
	cancel  context.CancelFunc // ends the adapter processes
}

// Start loads the settings file and assembles the server under a short
// server.start span that ends before the server runs, so that nothing the
// server does later is a child of it.
func Start(ctx context.Context, file string, env Env) (r *Running, err error) {
	ctx, span := tracer.Start(ctx, "server.start", trace.WithNewRoot())
	defer func() {
		if err != nil { // the caller reports it; the span only has to show it failed
			span.RecordError(err)
			span.SetStatus(codes.Error, "server start failed")
		}
		span.End()
	}()
	s, err := Load(file)
	if err != nil {
		return nil, err
	}
	return Assemble(ctx, s, env)
}

// Assemble checks s and builds the server it describes. It refuses to start
// on anything it cannot vouch for: a secret reference that does not resolve,
// an adapter command that is not an installed executable, a declaration that
// does not validate, a store that another server holds. On success the caller
// must Run it, or Close it. ctx bounds the work done here (opening the
// store); the adapters and the server run on the context given to Run.
func Assemble(ctx context.Context, s *Settings, env Env) (r *Running, err error) {
	if env.Getenv == nil {
		env.Getenv = os.Getenv
	}
	if env.Clock == nil {
		env.Clock = clock.Real{}
	}
	log := telemetry.Logger(pkgName)
	if env.CheckOwner == nil {
		env.CheckOwner = checkOwner
	}
	cfgReg, mod, err := s.LoadRegistry(ctx, env)
	if err != nil {
		return nil, err
	}
	pins, err := s.pins()
	if err != nil {
		return nil, err
	}
	var modules []vocab.Module // the operator's, then the adapters' the store takes
	if mod != nil {
		modules = append(modules, *mod)
	}
	// No names yet: an alias may name an adapter's namespace, which only its
	// Describe loads. serverConfig checks the matching block with them.
	c, err := s.check(cfgReg, nil)
	if err != nil {
		return nil, err
	}
	decls, err := readDeclarations(s)
	if err != nil {
		return nil, err
	}
	if err := checkCommands(s, os.Stat); err != nil {
		return nil, err
	}
	plans, err := planSources(s, c, decls, env.Getenv, env.CheckOwner)
	if err != nil {
		return nil, err
	}
	l := listenConfig(s)
	if s.Listen.Addr != "" {
		token := env.Getenv(s.Auth.TokenEnv)
		if token == "" {
			return nil, errors.New("boot: settings: auth.token_env: the variable auth.token_env names is empty or unset: listen.addr needs an API token")
		}
		if err := checkAPIToken(token); err != nil {
			return nil, fmt.Errorf("boot: settings: auth.token_env: the variable auth.token_env names %w", err)
		}
		l.Authenticator = server.TokenAuthenticator{Token: token}
	}
	warnLimits(s)

	st, err := store.Open(ctx, store.Config{URL: s.Store.URL})
	if err != nil {
		return nil, fmt.Errorf("boot: open the store: %w", err)
	}
	procCtx, cancel := context.WithCancel(trace.ContextWithSpanContext(context.WithoutCancel(ctx), trace.SpanContext{})) // no span: adapters outlive server.start
	var procs []*managed
	var remotes []*adapter.Remote
	var sockets string
	defer func() {
		if err != nil {
			logClose(closeAll(procs, remotes, st, sockets))
			cancel()
		}
	}()
	var sources []server.Source
	for _, p := range plans {
		var a adapter.Adapter = p.remote
		if p.remote != nil {
			remotes = append(remotes, p.remote)
		} else {
			if sockets == "" {
				// Private (0700) and new for each run, so no other user can
				// reach an adapter and no stale socket is in the way.
				if sockets, err = os.MkdirTemp("", "bearing-"); err != nil {
					return nil, fmt.Errorf("boot: adapter socket directory: %w", err)
				}
			}
			cfg := p.start
			cfg.SocketDir = sockets
			m := newManaged(procCtx, p.name, func(ctx context.Context) (Process, error) { return adapter.Start(ctx, cfg) }, env.Clock)
			procs = append(procs, m)
			a = m
		}
		sources = append(sources, server.Source{Name: p.name, Adapter: a, Config: p.config, Interval: p.every})
	}
	// The adapters' modules decide the vocabulary, so every source describes
	// itself before anything is checked against it.
	described, answered, err := describeAll(ctx, sources, plans)
	if err != nil {
		return nil, err
	}
	pubs, refused := adapterModules(s, plans, described)
	// An adapter none of whose sources answered has no module this boot:
	// absent, like a refused one, so its sources idle and Bearing boots on.
	absent := map[string]bool{}
	for i, p := range plans {
		if !answered[i] {
			log.Warn("a source's adapter did not answer Describe, so the source does not run until Bearing restarts", "bearing.source", p.name)
			absent[p.decl.GetName()] = true
		}
	}
	for i, p := range plans {
		if answered[i] {
			delete(absent, p.decl.GetName())
		}
	}
	var mods []vocab.Module
	for _, p := range pubs {
		mods = append(mods, p.module)
	}
	checker, ok := st.(interface {
		CheckModules(context.Context, vocab.Pins, []vocab.Module) []error
	})
	if !ok && len(mods) > 0 {
		return nil, errors.New("boot: the store cannot check adapter modules")
	}
	reg := cfgReg
	var taken []published
	if ok {
		// The operator module goes first, so it claims its namespace on a
		// store that has no prefix row for it yet.
		errs := checker.CheckModules(ctx, pins, append(slices.Clone(modules), mods...))[len(modules):]
		for i, e := range errs {
			p := pubs[i]
			if e == nil {
				var next *model.Registry
				if next, e = withModule(reg, p.module); e == nil {
					reg, taken, modules = next, append(taken, p), append(modules, p.module)
					continue
				}
			}
			refused[p.module.Adapter] = fmt.Errorf("source %s: %w", strings.Join(p.sources, ", "), e)
		}
	}
	for _, a := range slices.Sorted(maps.Keys(refused)) {
		log.Error("an adapter's vocabulary module was refused, so its sources do not run", "bearing.adapter", a, "error", refused[a].Error())
		delete(decls, a)
	}
	for a := range absent {
		delete(decls, a)
	}
	// While a module is refused or absent, settings naming its terms wait
	// for it: held with a warning, never refused or ended.
	waitNS, err := waitingNamespaces(ctx, st, pins, plans, described, refused, absent)
	if err != nil {
		return nil, err
	}
	names, err := s.namesHolding(waitNS, namespacesOf(modules)...)
	if err != nil {
		return nil, err
	}
	var wait func(string) bool
	if len(waitNS) > 0 {
		wait = s.waiting(names, modules, waitNS)
	}
	if err = validateDeclarations(s, reg, decls); err != nil {
		return nil, err
	}
	if reg, err = extendDeclared(reg, s, decls); err != nil {
		return nil, err
	}
	mappings, held, err := s.mappings(reg, names, wait)
	if err != nil {
		return nil, err
	}
	active := activeKinds(log, reg, c, decls)
	// A source with no active kinds is neither synced nor sent webhooks.
	var keptPlans []sourcePlan
	var keptSources []server.Source
	srcModules := map[string]vocab.Module{}
	for i, p := range plans {
		if !answered[i] {
			active[p.name] = []model.Kind{}
		}
		if len(active[p.name]) == 0 {
			continue
		}
		if err = checkEmits(p.name, described[i].Emits, p.decl); err != nil {
			return nil, err
		}
		for _, t := range taken {
			if slices.Contains(t.sources, p.name) {
				m := t.module
				if v := described[i].Module.GetVersion(); v != "" {
					m.Version = v // each source is held to the version it published
				}
				srcModules[p.name] = m
			}
		}
		keptPlans, keptSources = append(keptPlans, p), append(keptSources, sources[i])
	}
	procs, remotes = keepUsed(procs, remotes, keptSources)
	plans, sources = keptPlans, keptSources

	var webhooks []server.WebhookSource
	for _, p := range plans {
		if len(p.webhookSecret) > 0 {
			if p.decl.GetWebhook() == nil {
				log.Warn("a source has a webhook_secret but its adapter declares no webhook, so it gets no route", "bearing.source", p.name)
				continue
			}
			webhooks = append(webhooks, server.WebhookSource{Name: p.name, Signature: p.decl.GetWebhook(), Secret: p.webhookSecret})
			if p.every == 0 {
				log.Warn("a webhook source has no schedule: GitHub does not resend a delivery the server refused, so only a manual sync recovers it", "bearing.source", p.name)
			}
		}
	}
	if len(webhooks) > 0 && s.Listen.Addr == "" {
		return nil, errors.New("boot: settings: a source has a webhook_secret, and webhooks arrive on the TCP listener: set listen.addr")
	}
	// reg is the booted vocabulary: it decides which kinds are active. read
	// adds the kinds config dropped, so stored facts of them still resolve.
	read, err := syncVocabulary(ctx, st, reg, mappings, held, env.Clock.Now(), pins, modules...)
	if err != nil {
		return nil, err
	}
	putSuggestions(ctx, log, st, names, reg, taken, env.Clock.Now())
	if err = giveRegistry(st, read); err != nil {
		return nil, err
	}
	var operator string
	if mod != nil {
		operator = mod.Namespace
	}
	scfg, err := serverConfig(s, read, names, wait, operator, active, srcModules, st, plans, sources, env.Clock)
	if err != nil {
		return nil, err
	}
	srv, err := server.New(scfg)
	if err != nil {
		return nil, err
	}
	if len(webhooks) > 0 {
		ic := server.IngestConfig{Log: st.Events(), Sources: webhooks}
		if v := s.Webhooks.MaxInFlight; v != nil {
			ic.MaxInFlight = *v
		}
		if v := s.Webhooks.MaxBodyBytes; v != nil {
			ic.MaxBodyBytes = *v
		}
		in, err := server.NewIngest(ic)
		if err != nil {
			return nil, err
		}
		l.Webhooks = in
	}
	q := &query.Querier{Graph: st.Graph(), HalfLife: scfg.Matching.Config.HalfLifeOf} // review scores decay as the matcher's do
	api, err := server.NewAPI(server.APIConfig{Server: srv, Query: q, LinkDecisions: server.LinkDecisions(s.API.LinkDecisions)})
	if err != nil {
		return nil, err
	}
	return &Running{ActiveKinds: active, srv: srv, api: api, listen: l, st: st, procs: procs, remotes: remotes, sockets: sockets, cancel: cancel}, nil
}

// waitingNamespaces are the namespaces settings may name while their module
// is missing this boot: those a refused adapter published, those an absent
// adapter holds in the store, and the pinned ones. With no module refused or
// absent, none wait.
func waitingNamespaces(ctx context.Context, st store.Store, pins vocab.Pins, plans []sourcePlan, described []adapter.DescribeResult, refused map[string]error, absent map[string]bool) (map[string]bool, error) {
	if len(refused)+len(absent) == 0 {
		return nil, nil
	}
	out := map[string]bool{}
	for ns := range pins {
		out[ns] = true
	}
	for i, p := range plans {
		if refused[p.decl.GetName()] != nil && described[i].Module != nil {
			out[described[i].Module.GetNamespace()] = true
		}
	}
	if h, ok := st.(interface {
		AdapterNamespaces(context.Context) (map[string]string, error)
	}); ok && len(absent) > 0 {
		held, err := h.AdapterNamespaces(ctx)
		if err != nil {
			return nil, fmt.Errorf("boot: %w", err)
		}
		for ns, a := range held {
			if absent[a] {
				out[ns] = true
			}
		}
	}
	return out, nil
}

// keepUsed closes the adapters no kept source uses, and returns the rest.
func keepUsed(procs []*managed, remotes []*adapter.Remote, kept []server.Source) ([]*managed, []*adapter.Remote) {
	used := map[adapter.Adapter]bool{}
	for _, src := range kept {
		used[src.Adapter] = true
	}
	var outP []*managed
	for _, m := range procs {
		if used[m] {
			outP = append(outP, m)
		} else if err := m.Close(); err != nil {
			logClose(fmt.Errorf("adapter for source %s did not exit cleanly: %w", m.source, err))
		}
	}
	var outR []*adapter.Remote
	for _, r := range remotes {
		if used[r] {
			outR = append(outR, r)
		} else {
			r.Close()
		}
	}
	return outP, outR
}

// protocolCheckTimeout bounds the Describe each adapter answers at start,
// which also checks its protocol version. A local adapter is launched by that call (through the
// lazy managed get), so it is longer than adapter.Start's 10 s wait.
const protocolCheckTimeout = 15 * time.Second

// describeAll asks every adapter to Describe itself, in parallel, and
// returns what each said and whether it answered, aligned with sources. It
// stops the start on one built for another protocol version, or whose
// adapter mapping does not fit it, naming its source (the first in source
// order if several). Any other failure (a remote adapter not up yet, a local
// one that did not start) leaves that source unanswered: the caller keeps it
// idle until Bearing restarts. A local adapter is launched by this call.
func describeAll(ctx context.Context, sources []server.Source, plans []sourcePlan) ([]adapter.DescribeResult, []bool, error) {
	out := make([]adapter.DescribeResult, len(sources))
	answered := make([]bool, len(sources))
	errs := make([]error, len(sources))
	var wg sync.WaitGroup
	for i, src := range sources {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cctx, cancel := context.WithTimeout(ctx, protocolCheckTimeout)
			defer cancel()
			d, err := src.Adapter.Describe(cctx)
			if errors.Is(err, adapter.ErrProtocolMismatch) {
				errs[i] = fmt.Errorf("boot: source %s: %w", src.Name, err)
			} else if err == nil {
				out[i], answered[i] = d, true
				errs[i] = checkTakesMapping(src.Name, plans[i], d)
			}
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			return nil, nil, err
		}
	}
	return out, answered, nil
}

// checkEmits refuses an adapter that says it emits a kind its declaration
// does not declare.
func checkEmits(source string, emits []model.Kind, decl *modelv1alpha1.AdapterDeclaration) error {
	declared := map[model.Kind]bool{}
	for _, k := range decl.GetKinds() {
		declared[model.Kind(k.GetKind())] = true
	}
	for _, k := range emits {
		if !declared[k] {
			return fmt.Errorf("boot: source %s: the adapter emits %q, which its declaration does not declare", source, model.Clip(string(k)))
		}
	}
	return nil
}

// checkTakesMapping refuses a Source whose adapter_mapping does not fit its
// adapter: set for an adapter that reads no adapter directory, or unset for
// one that does (ADR 14). The error names both the source and the adapter.
func checkTakesMapping(source string, p sourcePlan, d adapter.DescribeResult) error {
	switch {
	case p.mappingDir != "" && !d.TakesAdapterMapping:
		return fmt.Errorf("boot: source %s: the adapter %s takes no adapter mapping, and the source sets adapter_mapping: remove it", source, p.decl.GetName())
	case p.mappingDir == "" && d.TakesAdapterMapping && p.remote != nil:
		return fmt.Errorf("boot: source %s: the adapter %s takes an adapter mapping, and a remote adapter can't take an adapter mapping yet: the server can't check a directory on another host (docs/edge-cases.md, \"A remote generic adapter's mapping directory\")", source, p.decl.GetName())
	case p.mappingDir == "" && d.TakesAdapterMapping:
		return fmt.Errorf("boot: source %s: the adapter %s takes an adapter mapping, and the source sets no adapter_mapping: name the adapter directory", source, p.decl.GetName())
	}
	return nil
}

// syncVocabulary writes the booted vocabulary to the store's term and
// prefix tables, and the settings' mappings to its mapping table (keeping
// the held ones as they are), in a span,
// and returns the registry to read with. A store that keeps no term table
// returns reg. A vocabulary or mapping the stored one forbids stops the start
// with the store's message.
func syncVocabulary(ctx context.Context, st store.Store, reg *model.Registry, mappings []vocab.Mapping, held []string, now time.Time, pins vocab.Pins, modules ...vocab.Module) (*model.Registry, error) {
	ctx, span := tracer.Start(ctx, "boot.sync_vocabulary")
	defer span.End()
	fail := func(err error) (*model.Registry, error) {
		span.RecordError(err) // the caller reports it; the span only has to show it failed
		span.SetStatus(codes.Error, "sync the vocabulary failed")
		if errors.Is(err, store.ErrVocabularyChanged) {
			return nil, fmt.Errorf("boot: vocabulary: %w", err)
		}
		return nil, fmt.Errorf("boot: sync the vocabulary: %w", err)
	}
	read := reg
	if v, ok := st.(interface {
		SyncVocabulary(context.Context, *model.Registry, time.Time, vocab.Pins, ...vocab.Module) (*model.Registry, error)
	}); ok {
		var err error
		if read, err = v.SyncVocabulary(ctx, reg, now, pins, modules...); err != nil {
			return fail(err)
		}
	}
	// store.Open's wrapper always has PutMappings; it refuses mappings for a
	// backend that keeps none.
	if m, ok := st.(interface {
		PutMappings(context.Context, []vocab.Mapping, time.Time, ...string) error
	}); ok {
		if err := m.PutMappings(ctx, mappings, now, held...); err != nil {
			return fail(err)
		}
	}
	return read, nil
}

// putSuggestions stores what each adapter suggests, proposed (ADR 13). A
// refusal costs only that adapter's suggestions: it is logged, naming the
// adapter and its sources, and Bearing boots on.
func putSuggestions(ctx context.Context, log *slog.Logger, st store.Store, names *vocab.Names, reg *model.Registry, pubs []published, now time.Time) {
	put, ok := st.(interface {
		PutSuggestions(context.Context, string, []vocab.Mapping, time.Time) error
	})
	for _, p := range pubs {
		if len(p.suggestions) == 0 {
			continue
		}
		ms, err := suggestionsOf(names, reg, p)
		switch {
		case err != nil:
		case !ok:
			err = errors.New("the store keeps no mappings")
		default:
			err = put.PutSuggestions(ctx, p.module.Adapter, ms, now)
		}
		if err != nil {
			log.Error("an adapter's suggestions were refused; Bearing runs without them", "bearing.adapter", p.module.Adapter,
				"bearing.source", strings.Join(p.sources, ", "), "error", err.Error())
		}
	}
}

// giveRegistry hands the vocabulary to the store. A store that cannot take
// it would validate against the core only, so with a vocabulary beyond the
// core that is a start failure, not a silent fallback.
func giveRegistry(st store.Store, reg *model.Registry) error {
	r, ok := st.(interface{ SetRegistry(*model.Registry) })
	switch {
	case ok:
		r.SetRegistry(reg)
	case reg != model.Core():
		return errors.New("boot: the store cannot take a vocabulary, and the settings define one beyond the core kinds")
	}
	return nil
}

// extendDeclared adds the attributes the adapters declare to reg, one shape
// per name across the core, the configured kinds and every adapter.
// Declarations were validated against reg, so a name already in reg has been
// checked; two adapters that disagree meet here. With nothing to add it
// returns reg itself.
func extendDeclared(reg *model.Registry, s *Settings, decls map[string]*modelv1alpha1.AdapterDeclaration) (*model.Registry, error) {
	out := reg
	for i := range s.Adapters {
		// Attributes under a kind the registry lacks (an inactive optional
		// kind) never reach the store, so they join no shape check.
		active := &modelv1alpha1.AdapterDeclaration{}
		for _, k := range decls[s.Adapters[i].Name].GetKinds() {
			if reg.Valid(model.Kind(k.GetKind())) {
				active.Kinds = append(active.Kinds, k)
			}
		}
		declared := model.DeclaredAttributes(reg, active)
		var preds []model.Predicate
		for _, name := range slices.Sorted(maps.Keys(declared)) {
			p := declared[name]
			p.Conflict = modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_NONE // a declaration gives none
			preds = append(preds, p)
		}
		if len(preds) == 0 {
			continue
		}
		var err error
		if out, err = out.Extend(nil, preds); err != nil {
			return nil, fmt.Errorf("boot: settings: adapters[%d].declaration: %w", i, err)
		}
	}
	return out, nil
}

// activeKinds says, per source, which of the kinds its adapter declares the
// vocabulary holds, and logs once what is inactive: each optional kind the
// vocabulary lacks, and a source left with none. A required kind the
// vocabulary lacks was already refused by ValidateDeclaration.
func activeKinds(log *slog.Logger, reg *model.Registry, c *checked, decls map[string]*modelv1alpha1.AdapterDeclaration) map[string][]model.Kind {
	out := map[string][]model.Kind{}
	for _, src := range c.sources {
		name := src.GetMetadata().GetName()
		active := []model.Kind{}
		for _, k := range decls[src.GetSpec().GetAdapter()].GetKinds() {
			if kind := model.Kind(k.GetKind()); reg.Valid(kind) {
				active = append(active, kind)
			} else {
				log.Info("an optional kind is not enabled, so its records are dropped", "bearing.source", name, "bearing.kind", model.Clip(string(kind)))
			}
		}
		if len(active) == 0 {
			log.Warn("a source has no active kinds, so it is neither synced nor sent webhooks; enable a kind it declares with the operator module", "bearing.source", name)
		}
		out[name] = active
	}
	return out
}

// Run serves until ctx ends or the server or a listener fails, then stops
// both, gives the adapters time to exit and
// closes the store. It returns what stopped it, nil for a stop by ctx, and
// anything that did not shut down cleanly.
func (r *Running) Run(ctx context.Context) error {
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	errs := make(chan error, 2)
	go func() { errs <- r.srv.Run(ctx) }()
	go func() { errs <- r.api.Serve(ctx, r.listen) }()
	first := <-errs
	stop()
	second := <-errs
	// The adapters are asked to exit before their context ends: cancelling
	// first would kill them with no chance to finish.
	closed := closeAll(r.procs, r.remotes, r.st, r.sockets)
	r.cancel()
	return errors.Join(first, second, closed)
}

// Close releases an assembled server that was never run.
func (r *Running) Close() {
	logClose(closeAll(r.procs, r.remotes, r.st, r.sockets))
	r.cancel()
}

// closeAll stops the adapters, drops the remote adapters' connections,
// removes the socket directory, then closes the store. It carries on past a
// failure and returns every one.
func closeAll(procs []*managed, remotes []*adapter.Remote, st store.Store, sockets string) error {
	for _, r := range remotes {
		r.Close()
	}
	var errs []error
	for _, m := range procs {
		if err := m.Close(); err != nil {
			errs = append(errs, fmt.Errorf("adapter for source %s did not exit cleanly: %w", m.source, err))
		}
	}
	if sockets != "" {
		if err := os.RemoveAll(sockets); err != nil {
			errs = append(errs, fmt.Errorf("remove the adapter socket directory: %w", err))
		}
	}
	if err := st.Close(); err != nil {
		errs = append(errs, fmt.Errorf("close the store: %w", err))
	}
	return errors.Join(errs...)
}

// logClose reports what closeAll could not do on a path with no caller to
// return it to.
func logClose(err error) {
	if err != nil {
		telemetry.Logger(pkgName).Warn("the server did not shut down cleanly", "error", err.Error())
	}
}

// sourcePlan is a Source resolved against its adapter and its secrets.
type sourcePlan struct {
	name          string
	decl          *modelv1alpha1.AdapterDeclaration
	config        json.RawMessage
	every         time.Duration
	webhookSecret []byte
	// mappingDir is the checked, absolute adapter directory; empty if none.
	mappingDir string
	// start runs a local adapter (Assemble sets SocketDir); remote, if set,
	// is an adapter at an address instead.
	start  adapter.StartConfig
	remote *adapter.Remote
}

// planSources resolves every source's secrets and how to reach its adapter. A
// reference that does not resolve to a value stops the start, naming the
// field and the variable, never a value (C-SECRET-2).
func planSources(s *Settings, c *checked, decls map[string]*modelv1alpha1.AdapterDeclaration, getenv func(string) string, owner func(os.FileInfo) error) ([]sourcePlan, error) {
	var plans []sourcePlan
	for i, src := range c.sources {
		spec := src.GetSpec()
		name := src.GetMetadata().GetName()
		ad := c.adapters[spec.GetAdapter()]
		var secretEnv []string
		for _, key := range sortedKeys(spec.GetSecrets()) {
			varName, _ := s.envRef(spec.GetSecrets()[key])
			val := getenv(varName)
			if val == "" {
				return nil, fmt.Errorf("boot: settings: sources[%d].spec.secrets[%q]: the variable %s is not set or is empty", i, key, varName)
			}
			secretEnv = append(secretEnv, key+"="+val) // the adapter sees the key, not the server variable
		}
		p := sourcePlan{name: name, decl: decls[ad.Name], every: c.schedule[name], config: json.RawMessage(`{}`)}
		if dir, ok := c.mappingDirs[name]; ok {
			var err error
			if p.mappingDir, err = checkMappingDir(dir, owner); err != nil {
				return nil, fmt.Errorf("boot: settings: sources[%d].spec.adapter_mapping: %w", i, err)
			}
		}
		if ref := spec.GetWebhookSecret(); ref != "" {
			varName, _ := s.envRef(ref)
			val := getenv(varName)
			if val == "" {
				return nil, fmt.Errorf("boot: settings: sources[%d].spec.webhook_secret: the variable %s is not set or is empty", i, varName)
			}
			p.webhookSecret = []byte(val)
		}
		if st := spec.GetSettings(); st != nil {
			b, err := st.MarshalJSON()
			if err != nil {
				return nil, fmt.Errorf("boot: settings: sources[%d].spec.settings: %w", i, err)
			}
			p.config = b
		}
		if ad.Address != "" {
			if err := checkTLSFiles(ad.TLS); err != nil {
				return nil, fmt.Errorf("boot: settings: adapter %s: %w", ad.Name, err)
			}
			r, err := adapter.Dial(name, adapter.DialConfig{
				Address: ad.Address, CAFile: ad.TLS.CAFile, CertFile: ad.TLS.CertFile, KeyFile: ad.TLS.KeyFile, ServerName: ad.TLS.ServerName, PeerID: ad.TLS.PeerID,
			})
			if err != nil {
				return nil, fmt.Errorf("boot: settings: adapter %s: %w", ad.Name, err)
			}
			p.remote = r
		} else {
			p.start = adapter.StartConfig{Name: name, Command: ad.Command, Args: ad.Args, Env: childEnv(ad, secretEnv, getenv), Dir: childDir, MappingDir: p.mappingDir}
		}
		plans = append(plans, p)
	}
	return plans, nil
}

// childEnv is an adapter's whole environment: a fixed PATH, the secrets its
// source names, and the variables the operator allowed it. The webhook
// secret, the store password and everything else the server
// was started with stay behind (C-SECRET-3).
func childEnv(ad *AdapterSettings, secrets []string, getenv func(string) string) []string {
	env := append([]string{"PATH=" + childPath}, secrets...)
	have := map[string]bool{}
	for _, kv := range env {
		k, _, _ := strings.Cut(kv, "=")
		have[k] = true
	}
	for _, n := range slices.Sorted(slices.Values(ad.Env)) {
		if have[n] {
			continue
		}
		have[n] = true
		if v := getenv(n); v != "" {
			env = append(env, n+"="+v)
		}
	}
	return env
}

func sortedKeys(m map[string]string) []string {
	return slices.Sorted(maps.Keys(m))
}

// readDeclarations reads each adapter's declaration; validateDeclarations
// checks them once the adapters' modules are in the vocabulary.
func readDeclarations(s *Settings) (map[string]*modelv1alpha1.AdapterDeclaration, error) {
	decls := map[string]*modelv1alpha1.AdapterDeclaration{}
	for i := range s.Adapters {
		a := &s.Adapters[i]
		b, err := readTrusted(a.Declaration)
		if err != nil {
			return nil, fmt.Errorf("boot: settings: adapters[%d].declaration: %w", i, err)
		}
		d := &modelv1alpha1.AdapterDeclaration{}
		if err := model.DecodeJSON(b, d); err != nil {
			return nil, fmt.Errorf("boot: settings: adapters[%d].declaration: %w", i, err)
		}
		if d.GetName() != a.Name {
			return nil, fmt.Errorf("boot: settings: adapters[%d]: the declaration is for %q, not %q", i, d.GetName(), a.Name)
		}
		decls[a.Name] = d
	}
	return decls, nil
}

// validateDeclarations checks each declaration in decls against reg.
func validateDeclarations(s *Settings, reg *model.Registry, decls map[string]*modelv1alpha1.AdapterDeclaration) error {
	for i := range s.Adapters {
		if d, ok := decls[s.Adapters[i].Name]; ok {
			if err := model.ValidateDeclaration(reg, d); err != nil {
				return fmt.Errorf("boot: settings: adapters[%d].declaration: %w", i, err)
			}
		}
	}
	return nil
}

// checkCommands refuses an adapter command that is not an installed
// executable that only the service user or root can change. The check runs at
// start; a restart does not repeat it (see C-OPS-3).
func checkCommands(s *Settings, stat func(string) (os.FileInfo, error)) error {
	for i := range s.Adapters {
		a := &s.Adapters[i]
		if a.Address != "" {
			continue
		}
		fi, err := stat(a.Command)
		switch {
		case err != nil:
			return fmt.Errorf("boot: settings: adapters[%d].command: %w", i, err)
		case !fi.Mode().IsRegular() || fi.Mode().Perm()&0o111 == 0:
			return fmt.Errorf("boot: settings: adapters[%d].command: %s is not an executable file", i, filepath.Base(a.Command))
		case fi.Mode().Perm()&0o022 != 0:
			return fmt.Errorf("boot: settings: adapters[%d].command: %s is writable by its group or by others", i, filepath.Base(a.Command))
		}
		if err := checkOwner(fi); err != nil {
			return fmt.Errorf("boot: settings: adapters[%d].command: %s: %w", i, filepath.Base(a.Command), err)
		}
	}
	return nil
}

// checkTLSFiles refuses a remote adapter's CA, certificate or key that others
// could change, naming the setting. Dial checks the same on the open file,
// and its owner, on every reload, and refuses a key others can read.
func checkTLSFiles(t *AdapterTLS) error {
	for _, f := range t.files() {
		fi, err := os.Stat(f.path)
		switch {
		case err != nil:
			return fmt.Errorf("tls.%s: %w", f.field, err)
		case !fi.Mode().IsRegular():
			return fmt.Errorf("tls.%s: %s is not a regular file", f.field, f.path)
		case fi.Mode().Perm()&0o022 != 0:
			return fmt.Errorf("tls.%s: %s must not be writable by its group or by others (mode %04o)", f.field, f.path, fi.Mode().Perm())
		}
	}
	return nil
}

// listenConfig maps the listen settings.
func listenConfig(s *Settings) server.ListenConfig {
	l := s.Listen
	cfg := server.ListenConfig{
		Socket: l.Socket, Addr: l.Addr, CertFile: l.TLSCert, KeyFile: l.TLSKey, InsecurePlaintext: l.InsecureAPIPlaintext,
	}
	if l.MaxConns != nil {
		cfg.MaxConns = *l.MaxConns
	}
	if l.MaxConnsPerPeer != nil {
		cfg.MaxConnsPerPeer = *l.MaxConnsPerPeer
	}
	switch {
	case l.InsecureNoPeerRate:
		cfg.PeerRate = server.RateLimit{PerMinute: -1}
	case l.PeerRatePerMinute != nil:
		cfg.PeerRate = server.RateLimit{PerMinute: *l.PeerRatePerMinute}
	}
	return cfg
}

// warnLimits logs what limitWarnings says at start.
func warnLimits(s *Settings) {
	for _, w := range limitWarnings(s) {
		telemetry.Logger(pkgName).Warn(w)
	}
}

// limitWarnings says what the listen settings loosened. The proxy warning is
// a hint, not a check: the server cannot tell a proxy from a client, so it
// speaks whenever plain HTTP is on a non-loopback address and a limit still
// has the default, which is sized for peers that connect directly.
func limitWarnings(s *Settings) []string {
	var out []string
	l := s.Listen
	if l.InsecureAPIPlaintext && l.Addr != "" {
		out = append(out, "insecure_api_plaintext is on: tokens cross the network unencrypted unless a TLS-terminating proxy sits in front")
		if !loopbackAddr(l.Addr) && (l.MaxConns == nil || l.MaxConnsPerPeer == nil || (l.PeerRatePerMinute == nil && !l.InsecureNoPeerRate)) {
			out = append(out, "behind a proxy every client is one peer, so a default connection or request limit caps the whole API: raise max_conns, max_conns_per_peer and peer_rate_per_minute")
		}
	}
	if l.InsecureNoPeerRate {
		out = append(out, "insecure_no_peer_rate is on: a peer without a token can send requests as fast as the server answers")
	}
	return out
}

// loopbackAddr reports whether a host:port address names a literal loopback
// IP. A name, even "localhost", counts as not loopback, since a resolver
// decides where it points.
func loopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(addr)
	if err != nil {
		return false
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// serverConfig is the server's configuration from the settings: what each
// source's declaration and the operator's authority overrides allow, and
// matching, with the defaults when the settings have no matching block.
func serverConfig(s *Settings, reg *model.Registry, names *vocab.Names, wait func(string) bool, operator string, active map[string][]model.Kind, modules map[string]vocab.Module, st store.Store, plans []sourcePlan, sources []server.Source, clk clock.Clock) (server.Config, error) {
	authorities := map[string]func(model.Key) bool{}
	for _, p := range plans {
		authorities[p.name] = authority(model.LinkAuthority(p.decl), s.Authority[p.name])
	}
	cfg := server.Config{
		Log:     st.Events(),
		Applier: server.StoreApplier{Store: st.Graph(), Registry: reg, Authority: authorities, Active: active, Modules: modules, Operator: operator},
		Links:   st.Graph(),
		Sources: sources, Clock: clk, Registry: reg, Active: active,
	}
	matchCfg, err := s.Matching.config(reg, names, wait)
	if err != nil {
		return cfg, err
	}
	cfg.Matching = &server.Matching{Graph: st.Graph(), Config: matchCfg}
	// Ingest spaces its own link deposits by the shortest half-life, so a
	// proposal it made does not decay between them.
	if l, ok := st.(interface{ SetLinkEvery(time.Duration) }); ok {
		l.SetLinkEvery(matchCfg.ShortestHalfLife())
	}
	return cfg, nil
}

// minAPITokenBytes is the shortest API token the server starts with.
const minAPITokenBytes = 32

// checkAPIToken refuses a weak or malformed token. The error never holds the
// token.
func checkAPIToken(token string) error {
	if len(token) < minAPITokenBytes {
		return fmt.Errorf("holds a token shorter than %d bytes", minAPITokenBytes)
	}
	if strings.ContainsFunc(token, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) {
		return errors.New("holds a token with whitespace or control characters")
	}
	return nil
}
