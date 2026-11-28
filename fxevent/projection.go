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

package fxevent

import (
	"os"
	"strings"
)

// logField is a single backend-independent field of an event's log record.
//
// The value is one of string, bool, or []string. Backends are responsible only
// for rendering these values with their native field type. Which fields are
// present, what they contain, and the order in which they appear is decided
// once, here, so that all structured backends agree.
type logField struct {
	key   string
	value any
}

// logRecord is a single log line produced by an Event.
//
// Some events, such as Provided, produce more than one line. Backends must emit
// every record in order, and must use their error level for records where
// isError is true.
type logRecord struct {
	message string
	isError bool
	fields  []logField
}

// fieldList accumulates a record's fields in their canonical order.
//
// Fields are always added in the same order for the same event: identity
// fields first, then shared context (stacktrace, moduletrace, module), then
// per-call outcome (type, private, runtime), and the error last.
type fieldList []logField

func (l *fieldList) add(key, value string) {
	*l = append(*l, logField{key: key, value: value})
}

// addOptional adds a string field only if it is non-empty.
//
// This is the null policy for optional identity fields: an absent module,
// constructor, decorator, or function name is omitted rather than emitted as
// an empty string.
func (l *fieldList) addOptional(key, value string) {
	if value != "" {
		l.add(key, value)
	}
}

// addBool adds a bool field only if it is true.
//
// A false flag carries no information, so it is omitted instead of emitted as
// a misleading "false" value.
func (l *fieldList) addBool(key string, value bool) {
	if value {
		*l = append(*l, logField{key: key, value: true})
	}
}

// addStrings adds a list field only if it has values.
//
// The values are kept verbatim: frames in a stack trace are positional, so
// repeated frames carry real information.
func (l *fieldList) addStrings(key string, values []string) {
	if len(values) == 0 {
		return
	}
	*l = append(*l, logField{key: key, value: values})
}

// addUniqueStrings adds a list field only if it has values, collapsing
// duplicates in order of first appearance.
//
// This is used for lists that describe a set rather than a sequence, such as
// the module path or the output types of a constructor. Without this, the same
// value -- for example, a type registered twice through a nested module -- would
// fan out into duplicate log lines or duplicate path entries.
func (l *fieldList) addUniqueStrings(key string, values []string) {
	unique := uniqueStrings(values)
	if len(unique) == 0 {
		return
	}
	*l = append(*l, logField{key: key, value: unique})
}

// addError adds the error field only if err is non-nil and can be rendered
// safely as a non-empty message.
//
// Errors that panic or produce no message are omitted. Backends never see the
// raw error value, so they cannot expose backend-specific or unsafe
// representations of it.
func (l *fieldList) addError(err error) {
	if msg, ok := safeErrorMessage(err); ok {
		l.add("error", msg)
	}
}

func infoRecord(message string, fields fieldList) logRecord {
	return logRecord{message: message, fields: fields}
}

func errorRecord(message string, fields fieldList) logRecord {
	return logRecord{message: message, isError: true, fields: fields}
}

// projectEvent converts an Event into the log records that every structured
// backend must emit.
//
// This is the single source of truth for structured event logging: ZapLogger
// and SlogLogger both render these records. The two backends therefore cannot
// disagree about field names, empty-value handling, duplicate values, or
// ordering. Events that produce no useful output -- such as a successful
// Invoked -- produce no records.
func projectEvent(event Event) []logRecord {
	switch e := event.(type) {
	case *OnStartExecuting:
		var f fieldList
		f.add("callee", e.FunctionName)
		f.add("caller", e.CallerName)
		return []logRecord{infoRecord("OnStart hook executing", f)}

	case *OnStartExecuted:
		var f fieldList
		f.add("callee", e.FunctionName)
		f.add("caller", e.CallerName)
		if e.Err != nil {
			f.addError(e.Err)
			return []logRecord{errorRecord("OnStart hook failed", f)}
		}
		f.add("runtime", e.Runtime.String())
		return []logRecord{infoRecord("OnStart hook executed", f)}

	case *OnStopExecuting:
		var f fieldList
		f.add("callee", e.FunctionName)
		f.add("caller", e.CallerName)
		return []logRecord{infoRecord("OnStop hook executing", f)}

	case *OnStopExecuted:
		var f fieldList
		f.add("callee", e.FunctionName)
		f.add("caller", e.CallerName)
		if e.Err != nil {
			f.addError(e.Err)
			return []logRecord{errorRecord("OnStop hook failed", f)}
		}
		f.add("runtime", e.Runtime.String())
		return []logRecord{infoRecord("OnStop hook executed", f)}

	case *Supplied:
		var f fieldList
		f.add("type", e.TypeName)
		f.addStrings("stacktrace", e.StackTrace)
		f.addUniqueStrings("moduletrace", e.ModuleTrace)
		f.addOptional("module", e.ModuleName)
		if e.Err != nil {
			f.addError(e.Err)
			return []logRecord{errorRecord("error encountered while applying options", f)}
		}
		return []logRecord{infoRecord("supplied", f)}

	case *Provided:
		var records []logRecord
		for _, rtype := range uniqueStrings(e.OutputTypeNames) {
			var f fieldList
			f.addOptional("constructor", e.ConstructorName)
			f.addStrings("stacktrace", e.StackTrace)
			f.addUniqueStrings("moduletrace", e.ModuleTrace)
			f.addOptional("module", e.ModuleName)
			f.add("type", rtype)
			f.addBool("private", e.Private)
			records = append(records, infoRecord("provided", f))
		}
		if e.Err != nil {
			var f fieldList
			f.addOptional("constructor", e.ConstructorName)
			f.addStrings("stacktrace", e.StackTrace)
			f.addUniqueStrings("moduletrace", e.ModuleTrace)
			f.addOptional("module", e.ModuleName)
			f.addError(e.Err)
			records = append(records,
				errorRecord("error encountered while applying options", f))
		}
		return records

	case *Replaced:
		var records []logRecord
		for _, rtype := range uniqueStrings(e.OutputTypeNames) {
			var f fieldList
			f.addStrings("stacktrace", e.StackTrace)
			f.addUniqueStrings("moduletrace", e.ModuleTrace)
			f.addOptional("module", e.ModuleName)
			f.add("type", rtype)
			records = append(records, infoRecord("replaced", f))
		}
		if e.Err != nil {
			var f fieldList
			f.addStrings("stacktrace", e.StackTrace)
			f.addUniqueStrings("moduletrace", e.ModuleTrace)
			f.addOptional("module", e.ModuleName)
			f.addError(e.Err)
			records = append(records,
				errorRecord("error encountered while replacing", f))
		}
		return records

	case *Decorated:
		var records []logRecord
		for _, rtype := range uniqueStrings(e.OutputTypeNames) {
			var f fieldList
			f.addOptional("decorator", e.DecoratorName)
			f.addStrings("stacktrace", e.StackTrace)
			f.addUniqueStrings("moduletrace", e.ModuleTrace)
			f.addOptional("module", e.ModuleName)
			f.add("type", rtype)
			records = append(records, infoRecord("decorated", f))
		}
		if e.Err != nil {
			var f fieldList
			f.addOptional("decorator", e.DecoratorName)
			f.addStrings("stacktrace", e.StackTrace)
			f.addUniqueStrings("moduletrace", e.ModuleTrace)
			f.addOptional("module", e.ModuleName)
			f.addError(e.Err)
			records = append(records,
				errorRecord("error encountered while applying options", f))
		}
		return records

	case *BeforeRun:
		var f fieldList
		f.add("name", e.Name)
		f.add("kind", e.Kind)
		f.addOptional("module", e.ModuleName)
		return []logRecord{infoRecord("before run", f)}

	case *Run:
		var f fieldList
		f.add("name", e.Name)
		f.add("kind", e.Kind)
		f.addOptional("module", e.ModuleName)
		if e.Err != nil {
			f.addError(e.Err)
			return []logRecord{errorRecord("error returned", f)}
		}
		f.add("runtime", e.Runtime.String())
		return []logRecord{infoRecord("run", f)}

	case *Invoking:
		var f fieldList
		f.add("function", e.FunctionName)
		f.addOptional("module", e.ModuleName)
		return []logRecord{infoRecord("invoking", f)}

	case *Invoked:
		if e.Err == nil {
			return nil
		}
		var f fieldList
		f.add("function", e.FunctionName)
		f.add("stack", e.Trace)
		f.addOptional("module", e.ModuleName)
		f.addError(e.Err)
		return []logRecord{errorRecord("invoke failed", f)}

	case *Stopping:
		var f fieldList
		if signal, ok := safeSignalName(e.Signal); ok {
			f.add("signal", signal)
		}
		return []logRecord{infoRecord("received signal", f)}

	case *Stopped:
		if e.Err == nil {
			return nil
		}
		var f fieldList
		f.addError(e.Err)
		return []logRecord{errorRecord("stop failed", f)}

	case *RollingBack:
		var f fieldList
		f.addError(e.StartErr)
		return []logRecord{errorRecord("start failed, rolling back", f)}

	case *RolledBack:
		if e.Err == nil {
			return nil
		}
		var f fieldList
		f.addError(e.Err)
		return []logRecord{errorRecord("rollback failed", f)}

	case *Started:
		if e.Err != nil {
			var f fieldList
			f.addError(e.Err)
			return []logRecord{errorRecord("start failed", f)}
		}
		return []logRecord{infoRecord("started", nil)}

	case *LoggerInitialized:
		if e.Err != nil {
			var f fieldList
			f.addError(e.Err)
			return []logRecord{errorRecord("custom logger initialization failed", f)}
		}
		var f fieldList
		f.addOptional("function", e.ConstructorName)
		return []logRecord{infoRecord("initialized custom fxevent.Logger", f)}
	}

	return nil
}

// uniqueStrings returns values with duplicates removed, preserving the order
// in which each value first appeared. It returns nil when there is nothing to
// log.
func uniqueStrings(values []string) []string {
	if len(values) == 0 {
		return nil
	}

	unique := make([]string, 0, len(values))
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		if _, ok := seen[value]; ok {
			continue
		}
		seen[value] = struct{}{}
		unique = append(unique, value)
	}
	return unique
}

// safeErrorMessage returns the error's message, reporting false if the error
// is nil, has no message, or panics while rendering it.
func safeErrorMessage(err error) (msg string, ok bool) {
	if err == nil {
		return "", false
	}

	defer func() {
		if recover() != nil {
			msg, ok = "", false
		}
	}()

	msg = err.Error()
	if msg == "" {
		return "", false
	}
	return msg, true
}

// safeSignalName returns the upper-cased name of the signal, reporting false
// if the signal is nil or panics while rendering it.
func safeSignalName(signal os.Signal) (name string, ok bool) {
	if signal == nil {
		return "", false
	}

	defer func() {
		if recover() != nil {
			name, ok = "", false
		}
	}()

	name = strings.ToUpper(signal.String())
	if name == "" {
		return "", false
	}
	return name, true
}
