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
	"context"
	"log/slog"
)

var _ Logger = (*SlogLogger)(nil)

// SlogLogger an Fx event logger that logs events using a slog logger.
type SlogLogger struct {
	Logger *slog.Logger

	ctx        context.Context
	logLevel   slog.Level
	errorLevel *slog.Level
}

// UseContext sets the context that will be used when logging to slog.
func (l *SlogLogger) UseContext(ctx context.Context) {
	l.ctx = ctx
}

// UseLogLevel sets the level of non-error logs emitted by Fx to level.
func (l *SlogLogger) UseLogLevel(level slog.Level) {
	l.logLevel = level
}

// UseErrorLevel sets the level of error logs emitted by Fx to level.
func (l *SlogLogger) UseErrorLevel(level slog.Level) {
	l.errorLevel = &level
}

func (l *SlogLogger) logEvent(msg string, fields ...slog.Attr) {
	l.Logger.LogAttrs(l.ctx, l.logLevel, msg, fields...)
}

func (l *SlogLogger) logError(msg string, fields ...slog.Attr) {
	lvl := slog.LevelError
	if l.errorLevel != nil {
		lvl = *l.errorLevel
	}

	l.Logger.LogAttrs(l.ctx, lvl, msg, fields...)
}

// LogEvent logs the given event to the provided slog logger.
//
// The fields and their order are determined by the shared event projection,
// so they match the output of ZapLogger.
func (l *SlogLogger) LogEvent(event Event) {
	for _, record := range projectEvent(event) {
		attrs := slogAttrs(record.fields)
		if record.isError {
			l.logError(record.message, attrs...)
		} else {
			l.logEvent(record.message, attrs...)
		}
	}
}

// slogAttrs renders projected fields as slog attributes.
//
// Lists are emitted as slices rather than index-keyed groups so that
// structured handlers render the same shape Zap does: one array value, not
// an object of "0", "1", ... keys.
func slogAttrs(fields []logField) []slog.Attr {
	attrs := make([]slog.Attr, len(fields))
	for i, f := range fields {
		switch v := f.value.(type) {
		case string:
			attrs[i] = slog.String(f.key, v)
		case bool:
			attrs[i] = slog.Bool(f.key, v)
		case []string:
			// Use []any, not []string, so that the value observed by
			// handlers matches what Zap's zap.Strings produces.
			values := make([]any, len(v))
			for j, value := range v {
				values[j] = value
			}
			attrs[i] = slog.Any(f.key, values)
		default:
			// Unreachable: the projection only produces the types above.
			attrs[i] = slog.Attr{}
		}
	}
	return attrs
}
