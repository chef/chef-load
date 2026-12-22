//
// Copyright:: Copyright 2026 Progress Software Corporation, Inc.
// License:: Apache License, Version 2.0
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.
//

package chef_load

import (
	"sync"
	"time"

	log "github.com/sirupsen/logrus"
)

// LoadStatsMsg is the "msg" of the periodic scheduler statistics line written
// to the request log (log_file) next to the "API Request" lines.
const LoadStatsMsg = "Load stats"

// loadStatsVersion is bumped when the meaning of a field changes.
const loadStatsVersion = 1

// loadStatsInterval is how often the statistics line is written.
var loadStatsInterval = 15 * time.Second

// loadStats counts what the chef-client run scheduler did, so a reader of the
// log can tell whether chef-load delivered the configured load and, if not,
// why: runs waiting for a free node slot (the previous run of every node is
// still in progress: a slow server or network) or the scheduler waking up
// late from its pacing sleep (the load host is starved of CPU).
// Safe for concurrent use.
type loadStats struct {
	mu             sync.Mutex
	periodStart    time.Time
	dispatched     int64 // runs started by the scheduler
	ended          int64 // runs that returned (any outcome)
	busyTimeouts   int64 // 100 ms waits without a free slot
	sleeps         int64 // pacing sleeps taken
	sleepRequested time.Duration
	sleepOvershoot time.Duration // sum of max(0, slept - requested)
	overshootMax   time.Duration
	slotWait       time.Duration // time from the end of the pacing sleep until a slot was free
	inFlight       int64
	inFlightMax    int64
}

// loadStatsPeriod is one statistics line.
type loadStatsPeriod struct {
	Period         time.Duration
	Dispatched     int64
	Ended          int64
	BusyTimeouts   int64
	Sleeps         int64
	SleepRequested time.Duration
	SleepOvershoot time.Duration
	OvershootMax   time.Duration
	SlotWait       time.Duration
	InFlight       int64
	InFlightMax    int64
}

func newLoadStats(now time.Time) *loadStats { return &loadStats{periodStart: now} }

// dispatch records a run the scheduler started.
func (s *loadStats) dispatch() {
	s.mu.Lock()
	s.dispatched++
	s.inFlight++
	s.inFlightMax = max(s.inFlightMax, s.inFlight)
	s.mu.Unlock()
}

// runEnded records a run that returned.
func (s *loadStats) runEnded() {
	s.mu.Lock()
	s.ended++
	if s.inFlight > 0 {
		s.inFlight--
	}
	s.mu.Unlock()
}

// slept records one pacing sleep: requested is what the scheduler asked for,
// actual what it took.
func (s *loadStats) slept(requested, actual time.Duration) {
	over := max(actual-requested, 0)
	s.mu.Lock()
	s.sleeps++
	s.sleepRequested += requested
	s.sleepOvershoot += over
	s.overshootMax = max(s.overshootMax, over)
	s.mu.Unlock()
}

// slotWaited records how long the scheduler waited for a free node slot.
func (s *loadStats) slotWaited(d time.Duration) {
	if d <= 0 {
		return
	}
	s.mu.Lock()
	s.slotWait += d
	s.mu.Unlock()
}

// waitUntil books the slot wait from *since to now and moves *since to now,
// so a wait that spans several statistics periods is split across them
// instead of landing in one period at the end.
func (s *loadStats) waitUntil(since *time.Time, now time.Time) {
	s.slotWaited(now.Sub(*since))
	*since = now
}

// busyTimeout records one 100 ms wait without a free slot.
func (s *loadStats) busyTimeout() {
	s.mu.Lock()
	s.busyTimeouts++
	s.mu.Unlock()
}

// snapshot returns the counters of the period ending at now and starts the
// next one. In-flight runs carry over.
func (s *loadStats) snapshot(now time.Time) loadStatsPeriod {
	s.mu.Lock()
	defer s.mu.Unlock()
	p := loadStatsPeriod{
		Period: now.Sub(s.periodStart), Dispatched: s.dispatched, Ended: s.ended,
		BusyTimeouts: s.busyTimeouts, Sleeps: s.sleeps, SleepRequested: s.sleepRequested,
		SleepOvershoot: s.sleepOvershoot, OvershootMax: s.overshootMax, SlotWait: s.slotWait,
		InFlight: s.inFlight, InFlightMax: s.inFlightMax,
	}
	// Reset the period counters field by field: assigning a new struct would
	// also replace the (locked) mutex.
	s.periodStart = now
	s.dispatched, s.ended, s.busyTimeouts, s.sleeps = 0, 0, 0, 0
	s.sleepRequested, s.sleepOvershoot, s.overshootMax, s.slotWait = 0, 0, 0, 0
	s.inFlightMax = s.inFlight
	return p
}

// fields renders the period for the log. A run hands its slot back just before
// it returns, so the scheduler can start the next run a moment before the
// previous one is counted as ended: in-flight figures are capped at numNodes.
func (p loadStatsPeriod) fields(numNodes int, targetPerMin float64) log.Fields {
	ms := func(d time.Duration) float64 { return float64(d) / float64(time.Millisecond) }
	sec := func(d time.Duration) float64 { return d.Seconds() }
	return log.Fields{
		"stats_version":           loadStatsVersion,
		"period_seconds":          sec(p.Period),
		"num_nodes":               numNodes,
		"target_per_min":          targetPerMin,
		"dispatched":              p.Dispatched,
		"runs_ended":              p.Ended,
		"in_flight":               min(p.InFlight, int64(numNodes)),
		"in_flight_max":           min(p.InFlightMax, int64(numNodes)),
		"busy_timeouts":           p.BusyTimeouts,
		"slot_wait_seconds":       sec(p.SlotWait),
		"sleeps":                  p.Sleeps,
		"sleep_requested_seconds": sec(p.SleepRequested),
		"sleep_overshoot_seconds": sec(p.SleepOvershoot),
		"sleep_overshoot_max_ms":  ms(p.OvershootMax),
	}
}

// loadStatsFields is the statistics line of the period ending at now: the
// period's counters plus the host and chef-load version.
func loadStatsFields(s *loadStats, now time.Time, numNodes int, targetPerMin float64) log.Fields {
	f := s.snapshot(now).fields(numNodes, targetPerMin)
	for k, v := range identityFields() {
		f[k] = v
	}
	return f
}

// flushLoadStats writes the statistics line for the partial period that ends
// now (chef-load is stopping). The line carries final=true.
func flushLoadStats(s *loadStats, now time.Time, numNodes int, targetPerMin float64) {
	f := loadStatsFields(s, now, numNodes, targetPerMin)
	f["final"] = true
	logger.WithFields(f).Info(LoadStatsMsg)
}

// logLoadStats writes one statistics line every interval until done is
// closed (chef-load passes nil: it ends with the process).
func logLoadStats(s *loadStats, interval time.Duration, numNodes int, targetPerMin float64, done <-chan struct{}) {
	t := time.NewTicker(interval)
	defer t.Stop()
	for {
		select {
		case now := <-t.C:
			logger.WithFields(loadStatsFields(s, now, numNodes, targetPerMin)).Info(LoadStatsMsg)
		case <-done:
			return
		}
	}
}
