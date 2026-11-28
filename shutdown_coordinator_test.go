// Copyright (c) 2025 Uber Technologies, Inc.
//
// Permission is hereby granted, free of charge, to any person obtaining a copy
// of this software and associated documentation files (the "Software"), to deal
// in the Software without restriction, including without limitation the rights
// to use, copy, modify, merge, publish, distribute, sublicense, and/or sell
// copies of the Software, and to permit persons to whom the Software is
// furnished to do so, subject to the following conditions:
//
// The above copyright notice and this permission notice shall be included in
// all copies or substantial portions of the Software.
//
// THE SOFTWARE IS PROVIDED "AS IS", WITHOUT WARRANTY OF ANY KIND, EXPRESS OR
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY, FITNESS
// FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE AUTHORS OR
// COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER LIABILITY, WHETHER
// IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM, OUT OF OR IN
// CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN THE SOFTWARE.

package fx

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestShutdownCoordinatorBegin(t *testing.T) {
	t.Parallel()

	t.Run("first begin arms the shutdown", func(t *testing.T) {
		t.Parallel()

		var c shutdownCoordinator
		assert.True(t, c.Begin(), "first call must arm the shutdown")
		assert.Equal(t, shutdownInProgress, c.state)
	})

	t.Run("repeated begin nudges without re-arming", func(t *testing.T) {
		t.Parallel()

		var (
			c          shutdownCoordinator
			cancelOnce int
		)
		c.SetDrainCancel(func() { cancelOnce++ })

		require.True(t, c.Begin())

		for range 5 {
			// A repeat Begin does not re-arm; the caller then nudges the
			// in-flight drain.
			assert.False(t, c.Begin(),
				"repeat calls must not arm the shutdown again")
			c.Nudge()
		}
		// Every repeat must urge the drain, but cleanup is never re-run.
		assert.Equal(t, 5, cancelOnce, "each repeat should nudge the drain")
		assert.Equal(t, shutdownInProgress, c.state)
	})

	t.Run("in progress reflects the armed state", func(t *testing.T) {
		t.Parallel()

		var c shutdownCoordinator
		assert.False(t, c.InProgress())
		require.True(t, c.Begin())
		assert.True(t, c.InProgress())
		c.ResetForRestart()
		assert.False(t, c.InProgress())
	})

	t.Run("begin while idle does not nudge", func(t *testing.T) {
		t.Parallel()

		var (
			c          shutdownCoordinator
			cancelOnce int
		)
		c.SetDrainCancel(func() { cancelOnce++ })

		assert.True(t, c.Begin(), "first call arms, does not nudge")
		assert.Zero(t, cancelOnce)
	})
}

func TestShutdownCoordinatorResetForRestart(t *testing.T) {
	t.Parallel()

	t.Run("reset returns coordinator to idle", func(t *testing.T) {
		t.Parallel()

		var c shutdownCoordinator
		require.True(t, c.Begin())
		c.MarkTimedOut()
		c.SetDrainCancel(func() {})

		c.ResetForRestart()
		assert.Equal(t, shutdownIdle, c.state)
		assert.False(t, c.TimedOut())
		assert.Nil(t, c.drainCancel)

		// The coordinator can arm a fresh shutdown after reset.
		assert.True(t, c.Begin())
	})

	t.Run("reset clears an armed cycle", func(t *testing.T) {
		t.Parallel()

		var c shutdownCoordinator
		require.True(t, c.Begin())
		c.MarkTimedOut()

		c.ResetForRestart()
		assert.Equal(t, shutdownIdle, c.state)
		assert.False(t, c.TimedOut())
	})

	t.Run("reset keeps an idle coordinator untouched", func(t *testing.T) {
		t.Parallel()

		// Simulates a shutdown requested during startup before any Begin:
		// the coordinator stays idle and must not be disturbed.
		var c shutdownCoordinator
		c.MarkTimedOut()
		c.ResetForRestart()
		assert.Equal(t, shutdownIdle, c.state,
			"an idle coordinator must not be changed")
		assert.True(t, c.TimedOut(),
			"an idle coordinator's markers must not be cleared")
	})
}

func TestShutdownCoordinatorNudge(t *testing.T) {
	t.Parallel()

	t.Run("nudge before drain registration is a no-op", func(t *testing.T) {
		t.Parallel()

		var c shutdownCoordinator
		// No drain registered and no shutdown in progress; must not panic.
		assert.NotPanics(t, func() { c.Nudge() })
	})

	t.Run("nudge cancels the registered drain", func(t *testing.T) {
		t.Parallel()

		var c shutdownCoordinator
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		c.SetDrainCancel(cancel)
		require.True(t, c.Begin())

		c.Nudge()
		assert.ErrorIs(t, ctx.Err(), context.Canceled,
			"nudge must cancel the drain context to keep it bounded")
	})

	t.Run("nudge while idle is a no-op", func(t *testing.T) {
		t.Parallel()

		var c shutdownCoordinator
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()

		c.SetDrainCancel(cancel)
		c.Nudge()
		assert.NoError(t, ctx.Err(), "nudge before arming must not cancel anything")
	})
}

func TestShutdownCoordinatorTimedOut(t *testing.T) {
	t.Parallel()

	var c shutdownCoordinator
	assert.False(t, c.TimedOut())

	require.True(t, c.Begin())
	c.MarkTimedOut()
	assert.True(t, c.TimedOut())

	c.ResetForRestart()
	assert.False(t, c.TimedOut(), "reset must clear the timeout marker")
}

// TestShutdownCoordinatorStartupCancellation models the lifecycle of an
// application whose startup context is cancelled and then restarted. The
// coordinator must not get stuck in an armed state across the failed
// startup, and a fresh cycle must arm cleanly.
func TestShutdownCoordinatorStartupCancellation(t *testing.T) {
	t.Parallel()

	var c shutdownCoordinator

	// A shutdown requested while the application is still starting up is
	// recorded and remains armed: it must not be silently dropped.
	assert.True(t, c.Begin(), "shutdown during startup must arm the coordinator")
	assert.True(t, c.InProgress())

	// Startup is cancelled and the app stops. Nothing re-arms the shutdown,
	// so the coordinator simply stays in progress until the next Start.
	c.Nudge() // safe to nudge; no drain registered yet, so it is a no-op

	// On the next Start, the entry-point reset clears the stale armed state.
	c.ResetForRestart()
	assert.False(t, c.InProgress())

	// A subsequent shutdown in the new lifecycle arms from scratch.
	assert.True(t, c.Begin())
}

// TestShutdownCoordinatorRepeatedCallsIdempotent verifies that many
// concurrent Begin requests result in a single armed shutdown, with all
// extras observed as non-initiating.
func TestShutdownCoordinatorRepeatedCallsIdempotent(t *testing.T) {
	t.Parallel()

	var (
		c      shutdownCoordinator
		wg     sync.WaitGroup
		armed  int32
		nudged int32
	)
	c.SetDrainCancel(func() {})

	const n = 50
	wg.Add(n)
	for range n {
		go func() {
			defer wg.Done()
			if c.Begin() {
				atomic.AddInt32(&armed, 1)
			} else {
				atomic.AddInt32(&nudged, 1)
				c.Nudge()
			}
		}()
	}
	wg.Wait()

	assert.Equal(t, int32(1), armed, "exactly one request must arm the shutdown")
	assert.Equal(t, int32(n-1), nudged, "all other requests must be nudges")
	assert.True(t, c.InProgress())
}
