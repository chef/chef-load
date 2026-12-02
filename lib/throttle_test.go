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
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
)

func TestThrottle_UnlimitedNeverWaits(t *testing.T) {
	th := newThrottle(0)
	for i := 0; i < 1000; i++ {
		assert.Zero(t, th.reserve())
	}
	th.Backoff()
	assert.Zero(t, th.Rate())
}

func TestThrottle_SpacesReservations(t *testing.T) {
	now := time.Unix(1000, 0)
	th := newThrottle(10) // one slot every 100ms
	th.clock = func() time.Time { return now }

	assert.Zero(t, th.reserve())
	assert.Equal(t, 100*time.Millisecond, th.reserve())
	assert.Equal(t, 200*time.Millisecond, th.reserve())

	now = now.Add(time.Second) // idle time does not build up a burst
	assert.Zero(t, th.reserve())
	assert.Equal(t, 100*time.Millisecond, th.reserve())
}

func TestThrottle_BackoffHalvesWithCooldownAndFloor(t *testing.T) {
	now := time.Unix(1000, 0)
	th := newThrottle(100)
	th.clock = func() time.Time { return now }

	th.Backoff()
	assert.Equal(t, 50.0, th.Rate())
	th.Backoff() // within the cooldown: ignored
	assert.Equal(t, 50.0, th.Rate())

	for i := 0; i < 20; i++ {
		now = now.Add(throttleBackoffCooldown)
		th.Backoff()
	}
	assert.Equal(t, 100*throttleMinFraction, th.Rate(), "never drops below the floor")
}

func TestThrottle_SuccessRecoversTowardsMax(t *testing.T) {
	th := newThrottle(100)
	th.Backoff()
	low := th.Rate()
	for i := 0; i < throttleSuccessStep; i++ {
		th.Success()
	}
	assert.Greater(t, th.Rate(), low)
	for i := 0; i < throttleSuccessStep*100; i++ {
		th.Success()
	}
	assert.Equal(t, 100.0, th.Rate(), "recovery stops at the configured maximum")
}

func TestThrottle_WaitHonorsContext(t *testing.T) {
	th := newThrottle(0.001) // next slot ~1000s away
	assert.NoError(t, th.Wait(context.Background()))

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	assert.ErrorIs(t, th.Wait(ctx), context.DeadlineExceeded)
}
