// Copyright (c) 2026 Uber Technologies, Inc.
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
// IMPLIED, INCLUDING BUT NOT LIMITED TO THE WARRANTIES OF MERCHANTABILITY,
// FITNESS FOR A PARTICULAR PURPOSE AND NONINFRINGEMENT. IN NO EVENT SHALL THE
// AUTHORS OR COPYRIGHT HOLDERS BE LIABLE FOR ANY CLAIM, DAMAGES OR OTHER
// LIABILITY, WHETHER IN AN ACTION OF CONTRACT, TORT OR OTHERWISE, ARISING FROM,
// OUT OF OR IN CONNECTION WITH THE SOFTWARE OR THE USE OR OTHER DEALINGS IN
// THE SOFTWARE.

package fx_test

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	. "go.uber.org/fx"
	"go.uber.org/fx/fxevent"
	"go.uber.org/fx/internal/fxlog"
)

// distinctRunIDs returns the run IDs of the given events in order of
// first appearance.
func distinctRunIDs(events fxlog.Events) []uint64 {
	var (
		ids  []uint64
		seen = make(map[uint64]struct{})
	)
	for _, e := range events {
		id := fxevent.EventInfoOf(e).RunID
		if _, ok := seen[id]; !ok {
			seen[id] = struct{}{}
			ids = append(ids, id)
		}
	}
	return ids
}

func TestEventInfoSharedRunID(t *testing.T) {
	t.Parallel()

	spy := new(fxlog.Spy)
	app := New(
		WithLogger(func() fxevent.Logger { return spy }),
		Module("child",
			Module("grandchild",
				Provide(func() *bytes.Buffer { return new(bytes.Buffer) }),
			),
		),
		Invoke(func(lc Lifecycle, buf *bytes.Buffer) {
			lc.Append(Hook{
				OnStart: func(context.Context) error { return nil },
				OnStop:  func(context.Context) error { return nil },
			})
		}),
	)
	require.NoError(t, app.Err())

	require.NoError(t, app.Start(context.Background()))
	require.NoError(t, app.Stop(context.Background()))

	events := spy.Events()
	require.NotEmpty(t, events)

	// Every event emitted during this run of the application --
	// provides, invokes, and lifecycle events -- shares one run ID.
	ids := distinctRunIDs(events)
	require.Len(t, ids, 1, "expected all events to share one run ID, got %v", ids)
	assert.NotZero(t, ids[0])

	// The run covers constructor, provide, invoke, and lifecycle events.
	for _, typ := range []string{
		"Provided", "BeforeRun", "Run", "Invoking", "Invoked",
		"OnStartExecuting", "OnStartExecuted", "Started",
		"OnStopExecuting", "OnStopExecuted", "Stopped",
	} {
		assert.NotEmpty(t, events.SelectByTypeName(typ), "expected a %v event", typ)
	}
}

func TestEventInfoModulePath(t *testing.T) {
	t.Parallel()

	spy := new(fxlog.Spy)
	app := New(
		WithLogger(func() fxevent.Logger { return spy }),
		Module("a",
			Module("b",
				Provide(func() *bytes.Buffer { return new(bytes.Buffer) }),
			),
		),
		Module("c",
			Provide(func() *strings.Builder { return new(strings.Builder) }),
		),
		Invoke(func(buf *bytes.Buffer) {}),
	)
	require.NoError(t, app.Err())
	require.NoError(t, app.Start(context.Background()))
	require.NoError(t, app.Stop(context.Background()))

	provided := spy.Events().SelectByTypeName("Provided")
	findByOutput := func(typ string) *fxevent.Provided {
		for _, e := range provided {
			p := e.(*fxevent.Provided)
			for _, out := range p.OutputTypeNames {
				if out == typ {
					return p
				}
			}
		}
		return nil
	}

	// The full module path is recoverable from each event, while the
	// module name keeps holding only the immediate module.
	nested := findByOutput("*bytes.Buffer")
	require.NotNil(t, nested, "no Provided event found for *bytes.Buffer")
	assert.Equal(t, "b", nested.ModuleName)
	assert.Equal(t, []string{"a", "b"}, fxevent.EventInfoOf(nested).ModulePath)

	sibling := findByOutput("*strings.Builder")
	require.NotNil(t, sibling, "no Provided event found for *strings.Builder")
	assert.Equal(t, "c", sibling.ModuleName)
	assert.Equal(t, []string{"c"}, fxevent.EventInfoOf(sibling).ModulePath)

	// Events from sibling modules retain their registration order.
	var nestedIdx, siblingIdx int
	for i, e := range provided {
		switch e.(*fxevent.Provided) {
		case nested:
			nestedIdx = i
		case sibling:
			siblingIdx = i
		}
	}
	assert.Less(t, nestedIdx, siblingIdx,
		"module events should retain registration order")

	// Events emitted at the top level of the application carry an empty
	// module path.
	for _, e := range spy.Events() {
		switch e.(type) {
		case *fxevent.Invoking, *fxevent.Invoked,
			*fxevent.OnStartExecuting, *fxevent.OnStartExecuted,
			*fxevent.Started:
			assert.Empty(t, fxevent.EventInfoOf(e).ModulePath,
				"top-level event %T should have an empty module path", e)
		}
	}
	for _, e := range provided {
		p := e.(*fxevent.Provided)
		if p == nested || p == sibling {
			continue
		}
		assert.Empty(t, fxevent.EventInfoOf(p).ModulePath,
			"root-level Provided event for %v should have an empty module path",
			p.ConstructorName)
	}
}

func TestEventInfoNewRunIDAfterFailedStart(t *testing.T) {
	t.Parallel()

	var fail atomic.Bool
	fail.Store(true)

	spy := new(fxlog.Spy)
	app := New(
		WithLogger(func() fxevent.Logger { return spy }),
		Invoke(func(lc Lifecycle) {
			lc.Append(Hook{
				OnStart: func(context.Context) error { return nil },
				OnStop:  func(context.Context) error { return nil },
			})
			lc.Append(Hook{
				OnStart: func(context.Context) error {
					if fail.Load() {
						return errors.New("great sadness")
					}
					return nil
				},
				OnStop: func(context.Context) error { return nil },
			})
		}),
	)
	require.NoError(t, app.Err())

	require.Error(t, app.Start(context.Background()))

	fail.Store(false)
	require.NoError(t, app.Start(context.Background()))
	require.NoError(t, app.Stop(context.Background()))

	// The failed run and the successful re-run each have their own run
	// ID; events from initialization belong to the first run.
	ids := distinctRunIDs(spy.Events())
	require.Len(t, ids, 2, "expected exactly two run IDs, got %v", ids)

	var (
		rollingBack *fxevent.RollingBack
		rolledBack  *fxevent.RolledBack
		started     []*fxevent.Started
		onStart     []*fxevent.OnStartExecuting
		onStop      []*fxevent.OnStopExecuted
	)
	for _, e := range spy.Events() {
		switch ev := e.(type) {
		case *fxevent.RollingBack:
			rollingBack = ev
		case *fxevent.RolledBack:
			rolledBack = ev
		case *fxevent.Started:
			started = append(started, ev)
		case *fxevent.OnStartExecuting:
			onStart = append(onStart, ev)
		case *fxevent.OnStopExecuted:
			onStop = append(onStop, ev)
		}
	}

	// Late events of the failed run -- the rollback and the stop hooks it
	// runs -- are still attributed to the first run.
	require.NotNil(t, rollingBack)
	assert.Equal(t, ids[0], fxevent.EventInfoOf(rollingBack).RunID)
	require.NotNil(t, rolledBack)
	assert.Equal(t, ids[0], fxevent.EventInfoOf(rolledBack).RunID)
	require.Len(t, onStop, 3)
	assert.Equal(t, ids[0], fxevent.EventInfoOf(onStop[0]).RunID,
		"stop hook run by the rollback should belong to the failed run")
	for _, ev := range onStop[1:] {
		assert.Equal(t, ids[1], fxevent.EventInfoOf(ev).RunID)
	}

	// The restart gets a new run ID.
	require.Len(t, onStart, 4)
	assert.Equal(t, ids[0], fxevent.EventInfoOf(onStart[0]).RunID)
	assert.Equal(t, ids[0], fxevent.EventInfoOf(onStart[1]).RunID)
	assert.Equal(t, ids[1], fxevent.EventInfoOf(onStart[2]).RunID)
	assert.Equal(t, ids[1], fxevent.EventInfoOf(onStart[3]).RunID)

	require.Len(t, started, 2)
	assert.Error(t, started[0].Err)
	assert.Equal(t, ids[0], fxevent.EventInfoOf(started[0]).RunID)
	assert.NoError(t, started[1].Err)
	assert.Equal(t, ids[1], fxevent.EventInfoOf(started[1]).RunID)
}

func TestEventInfoLateEventsKeepOriginalRunID(t *testing.T) {
	t.Parallel()

	var (
		block       = make(chan struct{})
		hookStarted = make(chan struct{})
	)

	spy := new(fxlog.Spy)
	app := New(
		WithLogger(func() fxevent.Logger { return spy }),
		Invoke(func(lc Lifecycle) {
			lc.Append(Hook{
				OnStart: func(context.Context) error {
					close(hookStarted)
					<-block // outlives the start timeout
					return nil
				},
			})
		}),
	)
	require.NoError(t, app.Err())

	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	require.Error(t, app.Start(ctx), "expected the first start to time out")
	<-hookStarted

	// Begin a new run before the first run's blocked hook finishes. The
	// attempt fails because the lifecycle is still busy, but it gets its
	// own run ID.
	require.Error(t, app.Start(context.Background()))

	// Let the first run's hook finish; its remaining events arrive late.
	close(block)

	var late *fxevent.OnStartExecuted
	require.Eventually(t, func() bool {
		for _, e := range spy.Events() {
			if ev, ok := e.(*fxevent.OnStartExecuted); ok {
				late = ev
				return true
			}
		}
		return false
	}, 5*time.Second, time.Millisecond, "never saw the late OnStartExecuted event")

	var started []*fxevent.Started
	for _, e := range spy.Events().SelectByTypeName("Started") {
		started = append(started, e.(*fxevent.Started))
	}
	require.Len(t, started, 2)
	run1 := fxevent.EventInfoOf(started[0]).RunID
	run2 := fxevent.EventInfoOf(started[1]).RunID
	require.NotEqual(t, run1, run2, "expected the restart to use a new run ID")

	// The late event belongs to the original run, not the new one.
	assert.Equal(t, run1, fxevent.EventInfoOf(late).RunID)
}
