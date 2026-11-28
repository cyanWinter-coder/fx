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
)

// shutdownState is the state of the application's shutdown coordination.
type shutdownState int

const (
	// shutdownIdle means that no shutdown is currently in progress. The
	// application is starting up, running, or has finished stopping. A
	// shutdown requested while starting up remains armed in this state
	// until the application begins running.
	shutdownIdle shutdownState = iota
	// shutdownInProgress means that the first shutdown signal has been
	// received and the application is draining its OnStop hooks.
	shutdownInProgress
)

// shutdownCoordinator serializes shutdown requests that may arrive from
// multiple sources at the same time: operating system signals relayed by
// [signalReceivers] and programmatic [Shutdowner.Shutdown] calls.
//
// The first request transitions the coordinator out of the idle state and
// arms the shutdown. Every subsequent request is a "nudge": it never runs
// the shutdown a second time, but cancels the drain context registered by
// the caller driving the shutdown so that the drain stays bounded. This
// makes repeated Shutdown calls idempotent and gives repeated OS signals a
// well-defined meaning without ever executing cleanup more than once.
//
// The coordinator is returned to the idle state at the entry of the next
// [App.Start] so that the application can be started and shut down again.
// All methods are safe for concurrent use.
type shutdownCoordinator struct {
	mu sync.Mutex

	state shutdownState

	// timedOut is set once the caller driving the shutdown observes that
	// the drain was cut short by its deadline or by a nudge, so the result
	// can be attributed to a timeout rather than a clean completion.
	timedOut bool

	// drainCancel, when non-nil, cancels the context that bounds the
	// shutdown drain. It is invoked by nudges and cleared once the shutdown
	// has completed.
	drainCancel context.CancelFunc
}

// Begin arms the shutdown and reports whether this call is the one that
// initiated it.
//
// On the first request it transitions the coordinator into
// shutdownInProgress and returns true: the caller must drive the drain.
// This is also how a request made while the application is still starting
// up is recorded; it takes effect once the application begins running.
//
// Repeated requests do not run the shutdown again. They return false and
// leave the coordinator untouched; the caller is expected to follow up with
// [shutdownCoordinator.Nudge] to urge the in-flight drain.
func (c *shutdownCoordinator) Begin() (initiated bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if c.state == shutdownIdle {
		c.state = shutdownInProgress
		return true
	}
	return false
}

// InProgress reports whether a shutdown is currently draining.
func (c *shutdownCoordinator) InProgress() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.state == shutdownInProgress
}

// Nudge requests that any in-flight drain wrap up promptly without
// re-running the shutdown. It is a no-op if no shutdown is in progress.
func (c *shutdownCoordinator) Nudge() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nudgeLocked()
}

func (c *shutdownCoordinator) nudgeLocked() {
	if c.state == shutdownInProgress && c.drainCancel != nil {
		c.drainCancel()
	}
}

// SetDrainCancel registers the cancellation function for the context that
// bounds the shutdown drain, so that nudges can shorten it. Registering a
// nil function clears a previous registration.
func (c *shutdownCoordinator) SetDrainCancel(cancel context.CancelFunc) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.drainCancel = cancel
}

// MarkTimedOut records that the shutdown drain was cut short by its
// deadline or a nudge cancelling the drain context.
func (c *shutdownCoordinator) MarkTimedOut() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.timedOut = true
}

// TimedOut reports whether the shutdown drain was cut short by its deadline
// or by a nudge.
func (c *shutdownCoordinator) TimedOut() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.timedOut
}

// ResetForRestart returns the coordinator to its idle state so that the
// application can be started and shut down again. It only takes effect when
// a shutdown is in progress, which is the state left behind by a completed
// Start/Stop cycle. It is called at the entry of [App.Start], before any
// OnStart hooks run, so a shutdown requested later during that startup is
// preserved rather than cleared.
func (c *shutdownCoordinator) ResetForRestart() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.state == shutdownInProgress {
		c.state = shutdownIdle
		c.timedOut = false
		c.drainCancel = nil
	}
}
