package chef_load

import (
	"bytes"
	"encoding/json"
	"sync"
	"testing"
	"time"

	log "github.com/sirupsen/logrus"
)

var t0 = time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)

func TestLoadStatsSnapshot(t *testing.T) {
	s := newLoadStats(t0)
	for range 3 {
		s.dispatch()
	}
	s.runEnded()
	s.slept(10*time.Millisecond, 12*time.Millisecond) // 2 ms late
	s.slept(10*time.Millisecond, 9*time.Millisecond)  // early: no negative overshoot
	s.slept(10*time.Millisecond, 40*time.Millisecond) // 30 ms late
	s.slotWaited(250 * time.Millisecond)
	s.slotWaited(-time.Second) // ignored
	s.busyTimeout()
	s.busyTimeout()

	p := s.snapshot(t0.Add(15 * time.Second))
	want := loadStatsPeriod{
		Period: 15 * time.Second, Dispatched: 3, Ended: 1, BusyTimeouts: 2, Sleeps: 3,
		SleepRequested: 30 * time.Millisecond, SleepOvershoot: 32 * time.Millisecond,
		OvershootMax: 30 * time.Millisecond, SlotWait: 250 * time.Millisecond,
		InFlight: 2, InFlightMax: 3,
	}
	if p != want {
		t.Fatalf("got  %+v\nwant %+v", p, want)
	}

	// The next period starts empty, with the runs still in flight carried over.
	p = s.snapshot(t0.Add(30 * time.Second))
	if p.Dispatched != 0 || p.Sleeps != 0 || p.SlotWait != 0 || p.InFlight != 2 || p.InFlightMax != 2 || p.Period != 15*time.Second {
		t.Fatalf("second period %+v", p)
	}
	// More ends than dispatches in a period (runs started earlier) never go negative.
	s.runEnded()
	s.runEnded()
	s.runEnded()
	if p = s.snapshot(t0.Add(45 * time.Second)); p.InFlight != 0 || p.Ended != 3 {
		t.Fatalf("third period %+v", p)
	}
}

func TestLoadStatsFields(t *testing.T) {
	p := loadStatsPeriod{
		Period: 15 * time.Second, Dispatched: 1500, Ended: 1490, InFlight: 101, InFlightMax: 120,
		Sleeps: 1500, SleepRequested: 15 * time.Second, SleepOvershoot: 1500 * time.Millisecond,
		OvershootMax: 25 * time.Millisecond, SlotWait: 3 * time.Second, BusyTimeouts: 4,
	}
	f := p.fields(100, 6000)
	// A run hands its slot back just before it is counted as ended: capped.
	if f["in_flight"] != int64(100) || f["in_flight_max"] != int64(100) {
		t.Fatalf("in-flight not capped: %v %v", f["in_flight"], f["in_flight_max"])
	}
	if f["period_seconds"] != 15.0 || f["sleep_overshoot_seconds"] != 1.5 || f["sleep_overshoot_max_ms"] != 25.0 ||
		f["slot_wait_seconds"] != 3.0 || f["stats_version"] != loadStatsVersion || f["target_per_min"] != 6000.0 {
		t.Fatalf("%v", f)
	}
}

// The line goes to the request log as JSON with msg "Load stats", next to the
// "API Request" lines that existing readers count (they skip other msgs).
func TestLogLoadStatsLine(t *testing.T) {
	var buf bytes.Buffer
	var mu sync.Mutex
	old := logger.Out
	logger.Out = writerFunc(func(b []byte) (int, error) { mu.Lock(); defer mu.Unlock(); return buf.Write(b) })
	logger.Formatter = UTCFormatter{&log.JSONFormatter{}}
	defer func() { logger.Out = old }()

	s := newLoadStats(time.Now())
	s.dispatch()
	done := make(chan struct{})
	exited := make(chan struct{})
	go func() { defer close(exited); logLoadStats(s, 20*time.Millisecond, 10, 10, done) }()
	// Stop and join the writer before the deferred logger restore runs.
	defer func() { close(done); <-exited }()
	deadline := time.Now().Add(2 * time.Second)
	for {
		mu.Lock()
		got := buf.String()
		mu.Unlock()
		if got != "" {
			var line map[string]any
			first := bytes.SplitN([]byte(got), []byte("\n"), 2)[0]
			if err := json.Unmarshal(first, &line); err != nil {
				t.Fatalf("not JSON: %q", first)
			}
			if line["msg"] != LoadStatsMsg || line["dispatched"] != 1.0 || line["num_nodes"] != 10.0 {
				t.Fatalf("%v", line)
			}
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no stats line written")
		}
		time.Sleep(10 * time.Millisecond)
	}
}

type writerFunc func([]byte) (int, error)

// A slot wait that spans a statistics period is split across the periods
// (booked at every busy timeout), never credited as >100% of one period.
func TestLoadStatsWaitSpansPeriods(t *testing.T) {
	s := newLoadStats(t0)
	since := t0.Add(10 * time.Second) // pacing sleep ended, no free slot
	for at := since.Add(100 * time.Millisecond); !at.After(t0.Add(15 * time.Second)); at = at.Add(100 * time.Millisecond) {
		s.waitUntil(&since, at) // each 100 ms busy timeout
	}
	p1 := s.snapshot(t0.Add(15 * time.Second))
	s.waitUntil(&since, t0.Add(25*time.Second)) // slot frees 10 s into the next period
	p2 := s.snapshot(t0.Add(30 * time.Second))
	if p1.SlotWait != 5*time.Second || p2.SlotWait != 10*time.Second {
		t.Fatalf("slot wait %s / %s, want 5s / 10s", p1.SlotWait, p2.SlotWait)
	}
	if p1.SlotWait > p1.Period || p2.SlotWait > p2.Period {
		t.Fatal("slot wait exceeds its period")
	}
}

func (f writerFunc) Write(b []byte) (int, error) { return f(b) }

func TestLoadStatsConcurrent(t *testing.T) {
	s := newLoadStats(t0)
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 100 {
				s.dispatch()
				s.runEnded()
			}
		}()
	}
	wg.Wait()
	if p := s.snapshot(t0.Add(time.Second)); p.Dispatched != 5000 || p.Ended != 5000 || p.InFlight != 0 {
		t.Fatalf("%+v", p)
	}
}
