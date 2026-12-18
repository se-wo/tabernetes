package main

import (
	"context"
	"math/rand/v2"
	"testing"
	"time"

	v1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
)

// fakeCPU is a clock for the throttle: wall is the real time, and now reads
// it in steps of q (0 for exact) with a phase, like performance.now in a
// browser.
type fakeCPU struct {
	base  time.Time
	wall  time.Duration
	q     time.Duration
	phase time.Duration
}

func (f *fakeCPU) now() time.Time {
	w := f.wall
	if f.q > 0 {
		w = (w + f.phase) / f.q * f.q
	}
	return f.base.Add(w)
}

// throttle is a throttle on this clock with its own span. Each yield lets
// the others run for others(), and a pause passes on the clock only.
func (f *fakeCPU) throttle(share float64, span *cpuSpan, others func() time.Duration) (*throttle, *int) {
	pauses := new(int)
	now := f.now()
	return &throttle{
		streak: now, last: now, share: share,
		now:   f.now,
		yield: func() { f.wall += others() },
		sleep: func(_ context.Context, d time.Duration) error {
			*pauses++
			f.wall += d
			return nil
		},
		span: span,
	}, pauses
}

func newFakeCPU() *fakeCPU {
	return &fakeCPU{base: time.Date(2026, 12, 18, 0, 0, 0, 0, time.UTC)}
}

// TestThrottleChargesHeldTime: a busy loop is charged the time it held the
// thread, not the yields and no fixed cost per command. The clock of a
// browser has steps of 100µs, much longer than a command; on average the
// charge is still right.
func TestThrottleChargesHeldTime(t *testing.T) {
	ctx := context.Background()
	for _, q := range []time.Duration{0, 100 * time.Microsecond} {
		rng := rand.New(rand.NewPCG(62, uint64(q)))
		f := newFakeCPU()
		f.q = q
		if q > 0 {
			f.phase = time.Duration(rng.Int64N(int64(q)))
		}
		var yield time.Duration
		th, pauses := f.throttle(0.5, &cpuSpan{}, func() time.Duration {
			yield = 20*time.Microsecond + time.Duration(rng.Int64N(int64(20*time.Microsecond)))
			return yield
		})
		var held, charged, old time.Duration
		for range 10000 {
			busy, err := th.tick(ctx)
			if err != nil {
				t.Fatal(err)
			}
			charged += busy
			h := 4*time.Microsecond + time.Duration(rng.Int64N(int64(6*time.Microsecond)))
			f.wall += h
			held += h
			// the old model: the gap with the yield, at least commandCost
			old += max(h+yield, commandCost)
		}
		busy, _ := th.tick(ctx)
		charged += busy
		if *pauses == 0 {
			t.Errorf("q=%v: the loop never paused", q)
		}
		if old < 3*held {
			t.Fatalf("q=%v: the old model charged %v for %v; the test does not tell them apart", q, old, held)
		}
		if q == 0 {
			if charged != held {
				t.Errorf("exact clock: charged %v, held %v", charged, held)
			}
			continue
		}
		if charged < held*8/10 || charged > held*12/10 {
			t.Errorf("q=%v: charged %v, held %v", q, charged, held)
		}
	}
}

// TestThrottleStreak: the pause of a busy loop. The streak looks at the gap
// with the yield: a loop that yields long (the control plane is busy) starts
// a new run each time and never pauses, as before. A command after a block
// costs commandCost.
func TestThrottleStreak(t *testing.T) {
	ctx := context.Background()
	for _, tc := range []struct {
		yield  time.Duration
		pauses bool
	}{{30 * time.Microsecond, true}, {3 * time.Millisecond, false}} {
		f := newFakeCPU()
		th, pauses := f.throttle(0.5, &cpuSpan{}, func() time.Duration { return tc.yield })
		for range 2000 {
			if _, err := th.tick(ctx); err != nil {
				t.Fatal(err)
			}
			f.wall += 10 * time.Microsecond
		}
		if got := *pauses > 0; got != tc.pauses {
			t.Errorf("yield %v: %d pauses", tc.yield, *pauses)
		}
	}
	f := newFakeCPU()
	th, _ := f.throttle(0.5, &cpuSpan{}, func() time.Duration { return 0 })
	th.tick(ctx)
	f.wall += 5 * time.Millisecond // sleep 0.005
	if busy, _ := th.tick(ctx); busy != commandCost {
		t.Errorf("after a block: charged %v, want %v", busy, commandCost)
	}
}

// TestThrottleDisjoint: two shells of one container (the process and an
// exec) take turns, so the time since the previous command of one includes
// what the other ran. Together they get no more than the wall time.
func TestThrottleDisjoint(t *testing.T) {
	ctx := context.Background()
	// run takes turns between two throttles and returns what they were
	// charged and the wall time.
	run := func(shared bool) (time.Duration, time.Duration) {
		rng := rand.New(rand.NewPCG(63, 0))
		f := newFakeCPU()
		spans := []*cpuSpan{{}, {}}
		if shared {
			spans[1] = spans[0]
		}
		none := func() time.Duration { return 0 }
		a, _ := f.throttle(0.5, spans[0], none)
		b, _ := f.throttle(0.5, spans[1], none)
		var charged time.Duration
		for i := range 20000 {
			th := a
			if rng.IntN(2) == 1 {
				th = b
			}
			busy, _ := th.tick(ctx)
			charged += busy
			f.wall += time.Duration(1+rng.IntN(20)) * time.Microsecond
			if i%500 == 0 {
				f.wall += 3 * time.Millisecond // a block, then a command after it
			}
		}
		return charged, f.wall
	}
	charged, wall := run(true)
	if charged > wall {
		t.Errorf("charged %v in %v of wall time", charged, wall)
	}
	// with a span each, both count the time the other ran
	if twice, _ := run(false); twice < charged*3/2 {
		t.Errorf("without a shared span: charged %v, with one %v; the test does not overlap", twice, charged)
	}
}

// cpuCtr is a container with limits.cpu (empty for none) and a process.
func cpuCtr(t *testing.T, name, limit string) (*ctr, *process, context.Context) {
	t.Helper()
	spec := v1.Container{Name: name}
	if limit != "" {
		spec.Resources.Limits = v1.ResourceList{v1.ResourceCPU: resource.MustParse(limit)}
	}
	w := testWorker(t, v1.PodSpec{Containers: []v1.Container{spec}})
	c := newCtr(w, spec, false, false)
	c.id = "tabernetes://" + t.Name() + "/" + name
	t.Cleanup(func() { forgetAcct(c) })
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	return c, newProcess(cancel), ctx
}

// cpuOf is the CPU charged to a container.
func cpuOf(c *ctr) time.Duration {
	a := acctOf(c)
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cpu
}

// busyLoops runs a shell loop in each container for d and returns what each
// was charged and the time that passed.
func busyLoops(t *testing.T, d time.Duration, scripts map[string]string, limit string) (map[string]time.Duration, time.Duration) {
	t.Helper()
	ctrs := map[string]*ctr{}
	start := time.Now()
	for name, script := range scripts {
		c, p, ctx := cpuCtr(t, name, limit)
		ctrs[name] = c
		runInCtr(ctx, c, p, &syncBuf{}, "sh", "-c", script)
	}
	time.Sleep(d)
	got := map[string]time.Duration{}
	for name, c := range ctrs {
		got[name] = cpuOf(c)
	}
	return got, time.Since(start)
}

const busyLoop = "while true; do :; done"

// TestBusyLoopCPU: a busy loop in the real shell is charged no more than
// the share of the throttle, no more than its limit, and two loops no more
// than the wall time; but it is still charged (#62).
func TestBusyLoopCPU(t *testing.T) {
	if testing.Short() {
		t.Skip("runs busy loops for 6 s")
	}
	const run = 2 * time.Second
	t.Run("no limit", func(t *testing.T) {
		got, el := busyLoops(t, run, map[string]string{"loop": busyLoop}, "")
		if cpu := got["loop"]; cpu > el/2+slice || cpu < el/20 {
			t.Errorf("charged %v in %v, want %v to %v", cpu, el, el/20, el/2+slice)
		}
	})
	t.Run("limit 200m", func(t *testing.T) {
		got, el := busyLoops(t, run, map[string]string{"loop": busyLoop}, "200m")
		if cpu := got["loop"]; cpu > el/5+cfsPeriod/5 || cpu == 0 {
			t.Errorf("charged %v in %v, want 0 to %v", cpu, el, el/5+cfsPeriod/5)
		}
	})
	t.Run("two loops", func(t *testing.T) {
		got, el := busyLoops(t, run, map[string]string{
			"loop": busyLoop,
			"sub":  "while true; do x=$(echo a | cat); done",
		}, "")
		if sum := got["loop"] + got["sub"]; sum > el+time.Millisecond || got["loop"] == 0 || got["sub"] == 0 {
			t.Errorf("charged %v + %v in %v", got["loop"], got["sub"], el)
		}
	})
}

// TestBusyLoopWithinMeasured: a busy loop does not lift the node above what
// the instance ran. The loop gets half of the thread at most, so a
// measurement of 0.6 of the wall time is more than it can use.
func TestBusyLoopWithinMeasured(t *testing.T) {
	if testing.Short() {
		t.Skip("runs a busy loop for 1 s")
	}
	busy, ok := time.Duration(0), true
	var etcd int64
	fakeBusy(t, &busy, &ok)
	fakeBytes(t, &etcd, map[string]int64{})
	var m nodeSysModel
	m.sample(time.Now(), 1, true)
	t0 := time.Now()
	u0 := m.sample(t0, 1, true)
	ctrs0 := m.ctrs
	_, el := busyLoops(t, time.Second, map[string]string{"loop": busyLoop}, "")
	dBusy := el * 6 / 10
	busy += dBusy
	u1 := m.sample(t0.Add(el), 1, true)
	dCtrs := m.ctrs - ctrs0
	dNode := time.Duration(u1.node.UsageCoreNanoSeconds - u0.node.UsageCoreNanoSeconds)
	if dCtrs == 0 || dCtrs > dBusy || dNode != dBusy {
		t.Errorf("containers %v, node %v, measured %v", dCtrs, dNode, dBusy)
	}
}
