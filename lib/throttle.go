//
// Copyright:: Copyright 2017-2026 Chef Software, Inc.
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
	"context"
	"sync"
	"time"
)

const (
	// throttleBackoffCooldown is the minimum time between two rate reductions,
	// so a burst of failing in-flight requests only halves the rate once.
	throttleBackoffCooldown = 2 * time.Second
	// throttleSuccessStep is how many successes raise the rate by one step.
	throttleSuccessStep = 50
	// throttleRecoverFraction is the size of one recovery step, as a fraction
	// of the maximum rate.
	throttleRecoverFraction = 0.05
	// throttleMinFraction is the lowest the rate can fall to, as a fraction of
	// the maximum rate.
	throttleMinFraction = 0.02
)

// throttle paces work at a ceiling of max operations per second. It is
// adaptive: Backoff halves the current rate (additive-increase,
// multiplicative-decrease) and Success slowly recovers it towards max, so a
// struggling server is given room without needing manual tuning.
// A max of 0 means unlimited and disables adaptation.
type throttle struct {
	mu          sync.Mutex
	max         float64
	rate        float64
	next        time.Time
	lastBackoff time.Time
	successes   int
	clock       func() time.Time
}

func newThrottle(maxRate float64) *throttle {
	return &throttle{max: maxRate, rate: maxRate, clock: time.Now}
}

// reserve claims the next time slot and returns how long to wait for it.
func (t *throttle) reserve() time.Duration {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.max <= 0 {
		return 0
	}
	now := t.clock()
	if t.next.Before(now) {
		t.next = now
	}
	wait := t.next.Sub(now)
	t.next = t.next.Add(time.Duration(float64(time.Second) / t.rate))
	return wait
}

// Wait blocks until the next slot is available or ctx is done.
func (t *throttle) Wait(ctx context.Context) error {
	wait := t.reserve()
	if wait <= 0 {
		return ctx.Err()
	}
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// Backoff halves the current rate (not below the minimum). Calls within the
// cooldown of the previous reduction are ignored.
func (t *throttle) Backoff() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.max <= 0 {
		return
	}
	now := t.clock()
	if !t.lastBackoff.IsZero() && now.Sub(t.lastBackoff) < throttleBackoffCooldown {
		return
	}
	t.lastBackoff = now
	t.successes = 0
	t.rate /= 2
	if min := t.max * throttleMinFraction; t.rate < min {
		t.rate = min
	}
}

// Success records a completed operation and recovers the rate gradually.
func (t *throttle) Success() {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.max <= 0 || t.rate >= t.max {
		return
	}
	t.successes++
	if t.successes < throttleSuccessStep {
		return
	}
	t.successes = 0
	t.rate += t.max * throttleRecoverFraction
	if t.rate > t.max {
		t.rate = t.max
	}
}

// Rate returns the current rate in operations per second (0 = unlimited).
func (t *throttle) Rate() float64 {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.max <= 0 {
		return 0
	}
	return t.rate
}
