// Copyright (c) 2019-2021 Uber Technologies, Inc.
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

package fx

import (
	"context"
	"errors"
	"fmt"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx/fxevent"
	"go.uber.org/fx/internal/fxclock"
	"go.uber.org/fx/internal/fxlog"
	"go.uber.org/fx/internal/fxreflect"
)

func TestAppRun(t *testing.T) {
	t.Parallel()

	spy := new(fxlog.Spy)
	app := New(
		WithLogger(func() fxevent.Logger { return spy }),
	)
	done := make(chan ShutdownSignal)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() {
		defer wg.Done()
		app.run(func() <-chan ShutdownSignal { return done })
	}()

	done <- ShutdownSignal{Signal: _sigINT}
	wg.Wait()

	assert.Equal(t, []string{
		"Provided",
		"Provided",
		"Provided",
		"LoggerInitialized",
		"Started",
		"Stopping",
		"Stopped",
	}, spy.EventTypes())
}

// TestValidateString verifies private option. Public options are tested in app_test.go.
func TestValidateString(t *testing.T) {
	t.Parallel()

	stringer, ok := validate(true).(fmt.Stringer)
	require.True(t, ok, "option must implement stringer")
	assert.Equal(t, "fx.validate(true)", stringer.String())
}

// WithExit is an internal option available only to tests defined in this
// package. It changes how os.Exit behaves for the application.
func WithExit(f func(int)) Option {
	return withExitOption(f)
}

type withExitOption func(int)

func (o withExitOption) String() string {
	return fmt.Sprintf("WithExit(%v)", fxreflect.FuncName(o))
}

func (o withExitOption) apply(m *module) {
	m.app.osExit = o
}

// WithClock specifies how Fx accesses time operations.
//
// This is an internal option available only to tests defined in this package.
func WithClock(clock fxclock.Clock) Option {
	return withClockOption{clock}
}

type withClockOption struct{ clock fxclock.Clock }

func (o withClockOption) apply(m *module) {
	m.app.clock = o.clock
}

func (o withClockOption) String() string {
	return fmt.Sprintf("WithClock(%v)", o.clock)
}

func TestAnnotationError(t *testing.T) {
	wantErr := errors.New("want error")
	err := &annotationError{
		err: wantErr,
	}
	require.Error(t, err)
	assert.ErrorIs(t, err, wantErr)
	assert.Contains(t, err.Error(), wantErr.Error())
}

// TestStartDoesNotRegisterSignals verifies that signal.Notify is not called
// when a user starts an app. signal.Notify should only be called when the
// .Wait/.Done are called. Note that app.Run calls .Wait() implicitly.
func TestStartDoesNotRegisterSignals(t *testing.T) {
	app := New()
	calledNotify := false

	// Mock notify function to spy when this is called.
	app.receivers.notify = func(c chan<- os.Signal, sig ...os.Signal) {
		calledNotify = true
	}
	app.receivers.stopNotify = func(c chan<- os.Signal) {}

	app.Start(context.Background())
	defer app.Stop(context.Background())
	assert.False(t, calledNotify, "notify should not be called when app starts")

	_ = app.Wait() // User signals intent have fx listen for signals. This should call notify
	assert.True(t, calledNotify, "notify should be called after Wait")
}

// TestRunDeterministicExitCode verifies that run always reports a
// deterministic, attributable result: the requested exit code on a clean
// shutdown, and a non-zero code with the timeout marker when the drain
// exceeds its deadline.
func TestRunDeterministicExitCode(t *testing.T) {
	t.Parallel()

	t.Run("clean shutdown returns requested exit code", func(t *testing.T) {
		t.Parallel()

		spy := new(fxlog.Spy)
		app := New(
			WithLogger(func() fxevent.Logger { return spy }),
		)
		done := make(chan ShutdownSignal, 1)
		done <- ShutdownSignal{Signal: _sigTERM, ExitCode: 7}

		code := app.run(func() <-chan ShutdownSignal { return done })
		assert.Equal(t, 7, code, "clean shutdown must keep the requested exit code")
		assert.False(t, app.receivers.coordinator.TimedOut(),
			"a clean shutdown must not be marked as timed out")
		assert.Equal(t, []string{
			"Provided",
			"Provided",
			"Provided",
			"LoggerInitialized",
			"Started",
			"Stopping",
			"Stopped",
		}, spy.EventTypes(), "observable event order must be preserved")
	})

	t.Run("drain timeout returns non-zero and marks timeout", func(t *testing.T) {
		t.Parallel()

		mockClock := fxclock.NewMock()
		spy := new(fxlog.Spy)
		app := New(
			WithLogger(func() fxevent.Logger { return spy }),
			WithClock(mockClock),
			StopTimeout(time.Second),
			Invoke(func(lc Lifecycle) {
				lc.Append(Hook{
					OnStop: func(ctx context.Context) error {
						// Exhaust the stop timeout.
						mockClock.Add(5 * time.Second)
						return ctx.Err()
					},
				})
			}),
		)

		done := make(chan ShutdownSignal, 1)
		done <- ShutdownSignal{Signal: _sigTERM, ExitCode: 7}

		code := app.run(func() <-chan ShutdownSignal { return done })
		assert.NotZero(t, code, "a timed-out shutdown must return a non-zero code")
		assert.True(t, app.receivers.coordinator.TimedOut(),
			"a drain that hits its deadline must be marked as timed out")
	})
}

// TestRunNudgeShortensDrain verifies that a second shutdown signal while
// the application is draining nudges the in-flight drain to stop promptly,
// rather than re-running cleanup or waiting for the full deadline.
func TestRunNudgeShortensDrain(t *testing.T) {
	t.Parallel()

	var (
		spy = new(fxlog.Spy)

		mu         sync.Mutex
		stopCalled int
	)

	// Feed OS signals through a stubbed relayer so the test can deliver
	// several termination signals deterministically.
	signalSink := make(chan os.Signal, 4)
	app := New(
		WithLogger(func() fxevent.Logger { return spy }),
		StopTimeout(time.Minute),
		Invoke(func(lc Lifecycle) {
			lc.Append(Hook{
				OnStart: func(context.Context) error {
					return nil
				},
				OnStop: func(ctx context.Context) error {
					mu.Lock()
					stopCalled++
					mu.Unlock()
					// Block until a nudge cancels the drain context.
					<-ctx.Done()
					return ctx.Err()
				},
			})
		}),
	)
	app.receivers.notify = func(ch chan<- os.Signal, _ ...os.Signal) {
		go func() {
			for sig := range signalSink {
				ch <- sig
			}
		}()
	}
	app.receivers.stopNotify = func(chan<- os.Signal) {}
	t.Cleanup(func() { close(signalSink) })

	var code int
	runDone := make(chan struct{})
	go func() {
		defer close(runDone)
		// Drive the run through the real Wait channel, exactly like App.Run.
		code = app.run(app.Wait)
	}()

	// First termination signal arms the shutdown and unblocks run.
	signalSink <- _sigTERM

	// Wait until the OnStop hook is actually draining, guaranteeing that the
	// drain context has been registered before the nudge arrives.
	require.Eventually(t, func() bool {
		mu.Lock()
		defer mu.Unlock()
		return stopCalled == 1
	}, time.Second, time.Millisecond, "OnStop should start draining")

	// Repeated termination signals nudge the bounded drain; cleanup stays
	// single.
	signalSink <- _sigINT
	signalSink <- _sigINT

	select {
	case <-runDone:
	case <-time.After(time.Second):
		t.Fatal("nudge did not unblock the drain in time")
	}

	mu.Lock()
	assert.Equal(t, 1, stopCalled, "cleanup must run exactly once despite nudges")
	mu.Unlock()
	assert.NotZero(t, code, "a nudged (cancelled) drain returns a non-zero code")
	assert.True(t, app.receivers.coordinator.TimedOut(),
		"a drain cut short by a nudge must be marked as timed out")
}
