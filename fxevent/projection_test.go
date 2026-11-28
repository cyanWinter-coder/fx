// Copyright (c) 2021 Uber Technologies, Inc.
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

//go:build go1.21

package fxevent

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/zap"
	"go.uber.org/zap/zapcore"
	"go.uber.org/zap/zaptest/observer"
)

// panicError is an error whose Error method panics. Backends must not let it
// escape as a raw value.
type panicError struct{}

func (panicError) Error() string { panic("boom") }

// emptyError is an error with no message.
type emptyError struct{}

func (emptyError) Error() string { return "" }

// verboserError implements fmt.Formatter so that Zap would normally add an
// "errorVerbose" field for it.
type verboserError struct{ msg string }

func (e verboserError) Error() string { return e.msg }

func (e verboserError) Format(f fmt.State, _ rune) {
	fmt.Fprint(f, e.msg+" (verbose)") //nolint:errcheck
}

// multiError implements the errorGroup-style Errors method so that Zap would
// normally add an "errorCauses" field for it.
type multiError []error

func (multiError) Error() string     { return "multi" }
func (m multiError) Errors() []error { return m }

func parityEvents() []Event {
	someError := errors.New("some error")
	return []Event{
		&OnStartExecuting{FunctionName: "hook.onStart", CallerName: "bytes.NewBuffer"},
		&OnStartExecuted{FunctionName: "hook.onStart", CallerName: "bytes.NewBuffer", Runtime: 3 * time.Millisecond},
		&OnStartExecuted{FunctionName: "hook.onStart", CallerName: "bytes.NewBuffer", Err: someError},
		&OnStopExecuting{FunctionName: "hook.onStop", CallerName: "bytes.NewBuffer"},
		&OnStopExecuted{FunctionName: "hook.onStop", CallerName: "bytes.NewBuffer", Runtime: 3 * time.Millisecond},
		&OnStopExecuted{FunctionName: "hook.onStop", CallerName: "bytes.NewBuffer", Err: someError},
		&Supplied{TypeName: "*bytes.Buffer", StackTrace: []string{"a", "a", "b"}, ModuleTrace: []string{"m", "n", "m"}, ModuleName: "myModule"},
		&Supplied{TypeName: "*bytes.Buffer", ModuleName: "", Err: someError},
		&Supplied{TypeName: "*bytes.Buffer", Err: panicError{}},
		&Supplied{TypeName: "*bytes.Buffer", Err: emptyError{}},
		&Supplied{TypeName: "*bytes.Buffer", Err: verboserError{"verbose"}},
		&Supplied{TypeName: "*bytes.Buffer", Err: multiError{errors.New("a"), errors.New("b")}},
		&Provided{ConstructorName: "bytes.NewBuffer()", StackTrace: []string{"main.main"}, ModuleTrace: []string{"m"}, ModuleName: "myModule", OutputTypeNames: []string{"*bytes.Buffer"}},
		&Provided{ConstructorName: "bytes.NewBuffer()", StackTrace: []string{"main.main"}, ModuleTrace: []string{"m"}, ModuleName: "myModule", OutputTypeNames: []string{"*bytes.Buffer"}, Private: true},
		&Provided{ConstructorName: "bytes.NewBuffer()", ModuleTrace: []string{"m", "m"}, OutputTypeNames: []string{"a", "b", "a"}},
		&Provided{ConstructorName: "", OutputTypeNames: []string{"*bytes.Buffer"}},
		&Provided{ConstructorName: "bytes.NewBuffer()", OutputTypeNames: []string{"*bytes.Buffer"}, Err: someError},
		&Provided{OutputTypeNames: []string{"*bytes.Buffer"}, Err: someError},
		&Replaced{ModuleName: "myModule", StackTrace: []string{"main.main"}, ModuleTrace: []string{"m", "n", "m"}, OutputTypeNames: []string{"*bytes.Buffer"}},
		&Replaced{OutputTypeNames: []string{"*bytes.Buffer"}, Err: someError},
		&Decorated{DecoratorName: "bytes.NewBuffer()", StackTrace: []string{"main.main"}, ModuleTrace: []string{"m"}, ModuleName: "myModule", OutputTypeNames: []string{"*bytes.Buffer"}},
		&Decorated{DecoratorName: "bytes.NewBuffer()", OutputTypeNames: []string{"a", "a"}, ModuleName: "myModule"},
		&Decorated{OutputTypeNames: []string{"*bytes.Buffer"}, Err: someError},
		&BeforeRun{Name: "bytes.NewBuffer()", Kind: "provide", ModuleName: "myModule"},
		&BeforeRun{Name: "bytes.NewBuffer()", Kind: "provide"},
		&Run{Name: "bytes.NewBuffer()", Kind: "provide", ModuleName: "myModule", Runtime: time.Second},
		&Run{Name: "bytes.NewBuffer()", Kind: "provide", ModuleName: "myModule", Err: someError},
		&Invoking{FunctionName: "bytes.NewBuffer()", ModuleName: "myModule"},
		&Invoked{FunctionName: "bytes.NewBuffer()", ModuleName: "myModule"},
		&Invoked{FunctionName: "bytes.NewBuffer()", ModuleName: "myModule", Trace: "trace", Err: someError},
		&Started{},
		&Started{Err: someError},
		&Stopping{Signal: os.Interrupt},
		&Stopping{},
		&Stopped{},
		&Stopped{Err: someError},
		&RollingBack{StartErr: someError},
		&RolledBack{},
		&RolledBack{Err: someError},
		&LoggerInitialized{ConstructorName: "bytes.NewBuffer()"},
		&LoggerInitialized{},
		&LoggerInitialized{Err: someError},
	}
}

// zapRecords renders an event through ZapLogger and returns one entry per log
// line, preserving field order.
func zapRecords(t *testing.T, event Event) []observer.LoggedEntry {
	t.Helper()

	core, logs := observer.New(zap.DebugLevel)
	(&ZapLogger{Logger: zap.New(core)}).LogEvent(event)
	return logs.TakeAll()
}

// slogRecords renders an event through SlogLogger and returns one entry per log
// line, preserving attribute order.
func slogRecords(t *testing.T, event Event) []slogObservableEntry {
	t.Helper()

	handler := &slogObservableLogger{level: slog.LevelDebug}
	logger := slog.New(handler)
	(&SlogLogger{Logger: logger}).LogEvent(event)
	return handler.TakeAll()
}

// orderedFields returns the fields of a log line in emission order.
func zapOrderedFields(t *testing.T, entry observer.LoggedEntry) []logField {
	t.Helper()

	fields := make([]logField, 0, len(entry.Context))
	for _, f := range entry.Context {
		if f.Type == zapcore.SkipType {
			continue
		}
		enc := zapcore.NewMapObjectEncoder()
		f.AddTo(enc)
		fields = append(fields, logField{key: f.Key, value: enc.Fields[f.Key]})
	}
	return fields
}

func slogOrderedFields(entry slogObservableEntry) []logField {
	fields := make([]logField, 0, entry.record.NumAttrs())
	entry.record.Attrs(func(a slog.Attr) bool {
		fields = append(fields, logField{key: a.Key, value: a.Value.Any()})
		return true
	})
	return fields
}

// TestZapSlogParity verifies that the two structured backends emit the same
// messages, the same levels, the same fields, and the same field order for the
// same event.
func TestZapSlogParity(t *testing.T) {
	t.Parallel()

	for _, event := range parityEvents() {
		event := event
		t.Run(fmt.Sprintf("%T", event), func(t *testing.T) {
			t.Parallel()

			zapLogs := zapRecords(t, event)
			slogLogs := slogRecords(t, event)
			require.Equal(t, len(zapLogs), len(slogLogs),
				"backends disagree on the number of log lines")

			for i := range zapLogs {
				z, s := zapLogs[i], slogLogs[i]

				assert.Equal(t, z.Message, s.record.Message, "message differs")

				zErr := z.Level >= zapcore.ErrorLevel
				sErr := s.record.Level >= slog.LevelError
				assert.Equal(t, zErr, sErr, "error level differs")

				assert.Equal(t, zapOrderedFields(t, z), slogOrderedFields(s),
					"fields or field order differ")
			}
		})
	}
}

// TestProjectionDeterministic verifies that projecting the same event
// repeatedly yields identical records, and that repeated values are collapsed.
func TestProjectionDeterministic(t *testing.T) {
	t.Parallel()

	give := &Provided{
		ConstructorName: "bytes.NewBuffer()",
		ModuleName:      "myModule",
		ModuleTrace:     []string{"m", "n", "m"},
		StackTrace:      []string{"a", "a"},
		OutputTypeNames: []string{"a", "b", "a"},
	}

	want := projectEvent(give)
	got := projectEvent(give)
	assert.Equal(t, want, got, "projection must be deterministic")

	require.Len(t, want, 2, "duplicate output types must produce one line each")
	assert.Equal(t, "a", fieldValue(t, want[0].fields, "type"))
	assert.Equal(t, "b", fieldValue(t, want[1].fields, "type"))

	// Module paths and stack traces deduplicate independently: the trace is
	// a path, not a sequence of positions.
	assert.Equal(t, []string{"m", "n"}, fieldValue(t, want[0].fields, "moduletrace"))
	assert.Equal(t, []string{"a", "a"}, fieldValue(t, want[0].fields, "stacktrace"))
}

// fieldValue returns the value of the named field, requiring it to exist.
func fieldValue(t *testing.T, fields []logField, key string) any {
	t.Helper()

	for _, field := range fields {
		if field.key == key {
			return field.value
		}
	}
	t.Fatalf("field %q not found", key)
	return nil
}

// TestProjectionOmitsUnsafeFields verifies that unrenderable errors and empty
// values are omitted rather than leaked or emitted as empty strings.
func TestProjectionOmitsUnsafeFields(t *testing.T) {
	t.Parallel()

	for _, give := range []Event{
		&Started{Err: panicError{}},
		&Started{Err: emptyError{}},
		&Run{Name: "n", Kind: "k", Err: panicError{}},
		&Supplied{TypeName: "t", Err: emptyError{}},
	} {
		for _, record := range projectEvent(give) {
			for _, field := range record.fields {
				assert.NotEqual(t, "error", field.key,
					"unrenderable errors must be omitted")
			}
		}
	}

	// Empty optional identity fields are omitted.
	records := projectEvent(&BeforeRun{Name: "n", Kind: "k"})
	require.Len(t, records, 1)
	for _, field := range records[0].fields {
		assert.NotEqual(t, "module", field.key)
	}

	// A nil signal is omitted instead of panicking.
	records = projectEvent(&Stopping{})
	require.Len(t, records, 1)
	assert.Empty(t, records[0].fields)
}

// TestProjectionMatchesZapFields ensures the renderers only produce the
// primitive types the projection emits.
func TestProjectionMatchesZapFields(t *testing.T) {
	t.Parallel()

	for _, event := range parityEvents() {
		for _, record := range projectEvent(event) {
			for _, field := range record.fields {
				switch field.value.(type) {
				case string, bool, []string:
				default:
					t.Fatalf("unexpected field type %T for %q", field.value, field.key)
				}
			}
		}
	}
}
