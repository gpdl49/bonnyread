package registry

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/riverqueue/river"

	"github.com/gpdl49/bonnyread/internal/platform/schedule"
	"github.com/gpdl49/bonnyread/internal/platform/store"
)

type fixtureModule struct {
	name     string
	register func(*Registrar) error
}

func (m fixtureModule) Name() string                { return m.name }
func (m fixtureModule) Register(r *Registrar) error { return m.register(r) }

type fixtureArgs struct{}

func (fixtureArgs) Kind() string { return "fixture_job" }
func (fixtureArgs) InsertOpts() river.InsertOpts {
	return river.InsertOpts{Queue: "fixture_queue", MaxAttempts: 3}
}

type fixtureWorker struct {
	river.WorkerDefaults[fixtureArgs]
}

func (fixtureWorker) Work(context.Context, *river.Job[fixtureArgs]) error { return nil }

func addFixtureJob(r *Registrar) error {
	return Job(r, fixtureWorker{}, JobOptions{
		Schedule: &schedule.Kind{Name: "fixture_job", MinInterval: time.Minute},
	})
}

func TestRegistrarRejectsInvalidRegistration(t *testing.T) {
	for _, tc := range []struct {
		name    string
		modules []Module
		want    string
	}{
		{
			name: "duplicate job",
			modules: []Module{
				fixtureModule{"first", addFixtureJob},
				fixtureModule{"second", func(r *Registrar) error {
					_ = addFixtureJob(r)
					return nil
				}},
			},
			want: `module "second" job "fixture_job": already registered by module "first"`,
		},
		{
			name: "missing job",
			modules: []Module{fixtureModule{"fixed", func(r *Registrar) error {
				return r.Schedule(schedule.Def{Key: "system:fixture", Kind: "fixture_job",
					SpecKind: schedule.Interval, Spec: "1m"})
			}}},
			want: `job kind "fixture_job" is not registered`,
		},
		{
			name: "missing family job",
			modules: []Module{fixtureModule{"dynamic", func(r *Registrar) error {
				return r.ScheduleFamily("fixture:", "fixture_job", func(context.Context, *store.Tx) error { return nil })
			}}},
			want: `module "dynamic" schedule family "fixture:": missing scheduler kind "fixture_job"`,
		},
		{
			name: "mismatched kind",
			modules: []Module{fixtureModule{"jobs", func(r *Registrar) error {
				return Job(r, fixtureWorker{}, JobOptions{Schedule: &schedule.Kind{Name: "other"}})
			}}},
			want: `module "jobs" job "fixture_job": scheduler kind "other" does not match`,
		},
		{
			name:    "duplicate module",
			modules: []Module{fixtureModule{"jobs", addFixtureJob}, fixtureModule{"jobs", addFixtureJob}},
			want:    `module "jobs": already registered`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg, err := Collect(tc.modules...)
			if reg != nil || err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("collect: %v, want %q", err, tc.want)
			}
		})
	}
}

func TestRegistrarBindsFrozenDefinitions(t *testing.T) {
	reg, err := Collect(
		fixtureModule{"defaults", func(r *Registrar) error {
			return r.Schedule(schedule.Def{Key: "system:fixture", Kind: "fixture_job",
				SpecKind: schedule.Interval, Spec: "1m", Args: fixtureArgs{}})
		}},
		fixtureModule{"workers", addFixtureJob},
		fixtureModule{"metrics", func(r *Registrar) error {
			gauge := prometheus.NewGauge(prometheus.GaugeOpts{Name: "fixture_gauge", Help: "Fixture."})
			gauge.Set(2)
			return r.Metrics(ClusterMetrics, "fixture", gauge)
		}},
	)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := reg.Workers(); err != nil {
		t.Fatal(err)
	}
	if got := reg.Queues(); len(got) != 1 || got[0] != "fixture_queue" {
		t.Fatalf("queues: %v", got)
	}
	gatherer, err := reg.Gatherer(ClusterMetrics)
	if err != nil {
		t.Fatal(err)
	}
	families, err := gatherer.Gather()
	if err != nil || len(families) != 1 || families[0].GetName() != "fixture_gauge" ||
		families[0].GetMetric()[0].GetGauge().GetValue() != 2 {
		t.Fatalf("cluster metrics: %v, %v", families, err)
	}
	var scheduler schedule.Scheduler
	if err := reg.BindScheduler(&scheduler); err != nil {
		t.Fatal(err)
	}
	def := reg.Schedules()[0]
	def.Spec = "30s"
	if _, err := scheduler.Validate(def); err == nil {
		t.Fatal("scheduler lost the kind's minimum interval")
	}
	if got := reg.Schedules()[0].Spec; got != "1m" {
		t.Fatalf("registered interval: %s", got)
	}
}

func TestRegistrarRejectsLateRegistration(t *testing.T) {
	reg, err := Collect(fixtureModule{"jobs", addFixtureJob})
	if err != nil {
		t.Fatal(err)
	}
	err = reg.Schedule(schedule.Def{Key: "system:late"})
	if err == nil || !strings.Contains(err.Error(), `schedule "system:late": registration after freeze`) {
		t.Fatalf("late registration: %v", err)
	}
	if _, err := reg.Workers(); err == nil {
		t.Fatal("bound workers after late registration")
	}
	if len(reg.Schedules()) != 0 {
		t.Fatal("accepted late schedule")
	}
}
