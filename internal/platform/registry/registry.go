// Package registry collects and validates the definitions contributed at startup.
package registry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/health"
	"github.com/gpdl49/bonnyread/internal/housekeeping"
	"github.com/gpdl49/bonnyread/internal/notify/contract"
	"github.com/gpdl49/bonnyread/internal/schedule"
)

type Module interface {
	Name() string
	Register(*Registrar) error
}

type entry struct {
	module string
	class  string
	key    string
}

func (e entry) String() string { return fmt.Sprintf("module %q %s %q", e.module, e.class, e.key) }

type Registrar struct {
	module        string
	frozen        bool
	err           error
	seen          map[[2]string]entry
	jobs          []jobBinding
	kinds         []schedule.Kind
	fixed         []fixedSchedule
	queues        []string
	checks        []health.Check
	tasks         []housekeeping.Task
	events        map[string]contract.EventType
	settings      map[string]SettingsDescriptor
	providers     map[string]any
	families      []scheduleFamily
	reconcile     []ReconcileFunc
	reconcileBoot []func(context.Context) error
}

func Collect(modules ...Module) (*Registrar, error) {
	r := &Registrar{
		seen:      make(map[[2]string]entry),
		events:    make(map[string]contract.EventType),
		settings:  make(map[string]SettingsDescriptor),
		providers: make(map[string]any),
	}
	for _, module := range modules {
		r.module = module.Name()
		if _, err := r.add("module", r.module); err != nil {
			return nil, err
		}
		if err := module.Register(r); err != nil {
			if r.err != nil {
				return nil, r.err
			}
			return nil, fmt.Errorf("module %q: %w", r.module, err)
		}
		if r.err != nil {
			return nil, r.err
		}
	}
	r.module = "composition"
	if err := r.freeze(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *Registrar) add(class, key string) (entry, error) {
	e := entry{module: r.module, class: class, key: key}
	var err error
	id := [2]string{class, key}
	switch {
	case r.frozen:
		err = fmt.Errorf("%s: registration after freeze", e)
	case key == "":
		err = fmt.Errorf("%s: missing name", e)
	case r.seen[id].key != "":
		err = fmt.Errorf("%s: already registered by module %q", e, r.seen[id].module)
	default:
		r.seen[id] = e
	}
	return e, r.fail(err)
}

func (r *Registrar) fail(err error) error {
	if err != nil && r.err == nil {
		r.err = err
	}
	return err
}

type JobOptions struct {
	Schedule *schedule.Kind
	Queues   []string
	// Timeout reads any job-specific timeout used by the health check.
	Timeout func(encodedArgs []byte) time.Duration
}

type jobBinding struct {
	entry
	bind    func(*river.Workers) error
	timeout func([]byte) time.Duration
}

func Job[T river.JobArgs](r *Registrar, worker river.Worker[T], opts JobOptions) error {
	var args T
	name := args.Kind()
	e, err := r.add("job", name)
	if err != nil {
		return err
	}
	if opts.Schedule != nil {
		if opts.Schedule.Name != name {
			return r.fail(fmt.Errorf("%s: scheduler kind %q does not match", e, opts.Schedule.Name))
		}
		r.addKind(*opts.Schedule)
	}
	if defaults, ok := any(args).(river.JobArgsWithInsertOpts); ok {
		queue := defaults.InsertOpts().Queue
		if queue != "" {
			r.queues = append(r.queues, queue)
		}
	}
	r.queues = append(r.queues, opts.Queues...)
	r.jobs = append(r.jobs, jobBinding{entry: e, timeout: opts.Timeout, bind: func(workers *river.Workers) error {
		return river.AddWorkerSafely(workers, worker)
	}})
	return nil
}

// LegacyJobGroup keeps the platform services' private worker builders in use
// until those packages can expose their typed workers to composition.
func (r *Registrar) LegacyJobGroup(names []string, kinds []schedule.Kind, queues []string, bind func(*river.Workers)) error {
	if len(names) == 0 {
		return r.fail(fmt.Errorf("module %q: missing job names", r.module))
	}
	var first entry
	for i, name := range names {
		e, err := r.add("job", name)
		if err != nil {
			return err
		}
		if i == 0 {
			first = e
		}
	}
	for _, kind := range kinds {
		if !slices.Contains(names, kind.Name) {
			return r.fail(fmt.Errorf("%s: scheduler kind %q has no worker in this group", first, kind.Name))
		}
		r.addKind(kind)
	}
	r.queues = append(r.queues, queues...)
	r.jobs = append(r.jobs, jobBinding{entry: first, bind: func(workers *river.Workers) (err error) {
		// River's legacy AddWorker wrapper panics with the error returned
		// by AddWorkerSafely. Translate that into a startup error.
		defer func() {
			if failure := recover(); failure != nil {
				if bindingError, ok := failure.(error); ok {
					err = bindingError
				} else {
					panic(failure)
				}
			}
		}()
		bind(workers)
		return nil
	}})
	return nil
}

func (r *Registrar) addKind(kind schedule.Kind) {
	kind.UniqueOpts.ByState = slices.Clone(kind.UniqueOpts.ByState)
	r.kinds = append(r.kinds, kind)
	if kind.Queue != "" {
		r.queues = append(r.queues, kind.Queue)
	}
}

func (r *Registrar) Workers() (*river.Workers, error) {
	if err := r.Ready(); err != nil {
		return nil, err
	}
	workers := river.NewWorkers()
	for _, job := range r.jobs {
		if err := job.bind(workers); err != nil {
			return nil, fmt.Errorf("%s: %w", job.entry, err)
		}
	}
	return workers, nil
}

func (r *Registrar) JobTimeout(kind string, args []byte) time.Duration {
	for _, job := range r.jobs {
		if job.key == kind && job.timeout != nil {
			return job.timeout(args)
		}
	}
	return 0
}

func (r *Registrar) Queues() []string { return slices.Clone(r.queues) }

type fixedSchedule struct {
	entry
	def schedule.Def
}

func (r *Registrar) Schedule(def schedule.Def) error {
	e, err := r.add("schedule", def.Key)
	if err != nil {
		return err
	}
	if def.Args != nil {
		// Hold the encoded arguments so the caller cannot mutate the default
		// after registration. Keep RawMessage bytes as the scheduler does.
		raw, ok := def.Args.(json.RawMessage)
		if ok {
			raw = slices.Clone(raw)
		} else {
			raw, err = json.Marshal(def.Args)
			if err != nil {
				return r.fail(fmt.Errorf("%s: encode arguments: %w", e, err))
			}
		}
		def.Args = raw
	}
	r.fixed = append(r.fixed, fixedSchedule{entry: e, def: def})
	return nil
}

func (r *Registrar) Schedules() []schedule.Def {
	defs := make([]schedule.Def, 0, len(r.fixed))
	for _, fixed := range r.fixed {
		def := fixed.def
		if args, ok := def.Args.(json.RawMessage); ok {
			def.Args = slices.Clone(args)
		}
		defs = append(defs, def)
	}
	return defs
}

func (r *Registrar) BindScheduler(s *schedule.Scheduler) error {
	if err := r.Ready(); err != nil {
		return err
	}
	return r.bindScheduler(s)
}

func (r *Registrar) bindScheduler(s *schedule.Scheduler) error {
	for _, kind := range r.kinds {
		kind.UniqueOpts.ByState = slices.Clone(kind.UniqueOpts.ByState)
		if err := s.RegisterKind(kind); err != nil {
			return fmt.Errorf("%s: %w", r.seen[[2]string{"job", kind.Name}], err)
		}
	}
	return nil
}

func (r *Registrar) freeze() error {
	var s schedule.Scheduler
	if err := r.bindScheduler(&s); err != nil {
		return err
	}
	for _, fixed := range r.fixed {
		if _, err := s.Validate(fixed.def); err != nil {
			return fmt.Errorf("%s: %w", fixed.entry, err)
		}
	}
	for _, family := range r.families {
		if !slices.ContainsFunc(r.kinds, func(kind schedule.Kind) bool { return kind.Name == family.kind }) {
			return fmt.Errorf("%s: missing scheduler kind %q", family.entry, family.kind)
		}
	}
	r.frozen = true
	return nil
}

// Ready reports whether the registrar was frozen without a registration error.
func (r *Registrar) Ready() error {
	if r.err != nil {
		return r.err
	}
	if !r.frozen {
		return errors.New("registrar is not frozen")
	}
	return nil
}
