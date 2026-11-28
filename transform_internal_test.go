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

package fx

import (
	"fmt"
	"io"
	"reflect"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// nopWriter is a test helper implementing io.Writer and fmt.Stringer.
type nopWriter int

func (nopWriter) Write(p []byte) (int, error) { return len(p), nil }
func (n nopWriter) String() string            { return fmt.Sprintf("nopWriter(%d)", int(n)) }

func replaceStep(t *testing.T, value any) decorator {
	t.Helper()
	target, typ := newReplaceDecorator(value)
	return decorator{Target: target, IsReplace: true, ReplaceType: typ}
}

func TestBuildTransformChain(t *testing.T) {
	t.Parallel()

	type A struct{ V string }
	type B struct{ V string }

	t.Run("replacements are ordered before decorations", func(t *testing.T) {
		t.Parallel()

		regs, err := buildTransformChain([]decorator{
			{Target: func(a A) A { return a }},
			replaceStep(t, A{V: "replaced"}),
			replaceStep(t, B{V: "replaced-b"}),
		})
		require.NoError(t, err)

		// Two replacement registrations (B standalone, A composed into
		// the decoration) followed by the composed decoration.
		require.Len(t, regs, 2)
		assert.Nil(t, regs[0].decorate, "replacements register first")
		assert.NotNil(t, regs[0].replaces)
		assert.NotNil(t, regs[1].decorate, "decorations register last")
		assert.NotEmpty(t, regs[1].replaces, "decoration absorbs the replacement of A")
	})

	t.Run("duplicate replacement is rejected", func(t *testing.T) {
		t.Parallel()

		_, err := buildTransformChain([]decorator{
			replaceStep(t, A{}),
			replaceStep(t, A{}),
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "already decorated")
	})

	t.Run("duplicate decoration is rejected", func(t *testing.T) {
		t.Parallel()

		_, err := buildTransformChain([]decorator{
			{Target: func(a A) A { return a }},
			{Target: func(a A) A { return a }},
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "already decorated")
	})

	t.Run("replacement and decoration of one key compose", func(t *testing.T) {
		t.Parallel()

		regs, err := buildTransformChain([]decorator{
			replaceStep(t, A{V: "replaced"}),
			{Target: func(a A) A { return A{V: a.V + "+decorated"} }},
		})
		require.NoError(t, err)

		// The replacement is fully absorbed: a single composed
		// registration remains.
		require.Len(t, regs, 1)
		require.NotNil(t, regs[0].decorate)

		// The composed function takes no parameters and returns A.
		ft := reflect.TypeOf(regs[0].target)
		require.Equal(t, reflect.Func, ft.Kind())
		assert.Equal(t, 0, ft.NumIn())
		require.Equal(t, 1, ft.NumOut())
		assert.Equal(t, reflect.TypeOf(A{}), ft.Out(0))

		// And it applies the replacement before the decoration.
		out := reflect.ValueOf(regs[0].target).Call(nil)
		assert.Equal(t, A{V: "replaced+decorated"}, out[0].Interface())
	})

	t.Run("invalid step fails the whole chain", func(t *testing.T) {
		t.Parallel()

		_, err := buildTransformChain([]decorator{
			{Target: func(a A) A { return a }},
			{Target: "not a function"},
		})
		require.Error(t, err)

		var cerr *chainError
		require.ErrorAs(t, err, &cerr)
		assert.Equal(t, "not a function", cerr.step.dec.Target)
	})
}

func TestComposeReplaceDecorateInObject(t *testing.T) {
	t.Parallel()

	type A struct{ V string }
	type B struct{ V string }

	type params struct {
		In

		A A
		B B
	}

	// The replacement feeds a field of the decorator's fx.In struct;
	// the composed function must only ask for the remaining fields.
	regs, err := buildTransformChain([]decorator{
		replaceStep(t, A{V: "replaced"}),
		{Target: func(p params) A { return A{V: p.A.V + "+" + p.B.V} }},
	})
	require.NoError(t, err)
	require.Len(t, regs, 1)

	ft := reflect.TypeOf(regs[0].target)
	require.Equal(t, 1, ft.NumIn())
	inType := ft.In(0)
	require.True(t, isIn(inType), "composed parameter must remain an fx.In struct")
	// The replaced field is gone; only B remains.
	require.Equal(t, 2, inType.NumField())
	assert.Equal(t, reflect.TypeOf(B{}), inType.Field(1).Type)

	b := reflect.New(inType).Elem()
	b.Field(1).Set(reflect.ValueOf(B{V: "b"}))
	out := reflect.ValueOf(regs[0].target).Call([]reflect.Value{b})
	assert.Equal(t, A{V: "replaced+b"}, out[0].Interface())
}

func TestPruneReplace(t *testing.T) {
	t.Parallel()

	t.Run("no remaining keys", func(t *testing.T) {
		t.Parallel()

		step, err := newChainStep(replaceStep(t, 42))
		require.NoError(t, err)

		pruned, err := pruneReplace(step, step.resultKeys())
		require.NoError(t, err)
		assert.Nil(t, pruned)
	})

	t.Run("remaining keys are still produced", func(t *testing.T) {
		t.Parallel()

		// A replacement producing multiple keys (via fx.Self and fx.As)
		// that loses one key to a composition must still produce the
		// other.
		stub, _ := newReplaceDecorator(nopWriter(0))
		step, err := newChainStep(decorator{
			Target:      Annotate(stub, As(new(io.Writer)), As(Self())),
			IsReplace:   true,
			ReplaceType: reflect.TypeOf(nopWriter(0)),
		})
		require.NoError(t, err)
		require.Len(t, step.resultKeys(), 2)

		writerKey := transformKey{t: reflect.TypeOf((*io.Writer)(nil)).Elem()}
		pruned, err := pruneReplace(step, []transformKey{writerKey})
		require.NoError(t, err)
		require.NotNil(t, pruned)

		prunedStep, err := newChainStep(decorator{Target: pruned})
		require.NoError(t, err)
		require.Len(t, prunedStep.resultKeys(), 1)
		assert.Equal(t, transformKey{
			t: reflect.TypeOf(nopWriter(0)),
		}, prunedStep.resultKeys()[0])
	})
}
