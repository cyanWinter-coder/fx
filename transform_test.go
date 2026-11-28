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
	"io"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/fx"
	"go.uber.org/fx/fxevent"
	"go.uber.org/fx/fxtest"
)

// Tests for the unified candidate-value transformation chain:
// provides -> replaces -> decorates -> invokes.

func TestTransformChainReplaceThenDecorate(t *testing.T) {
	t.Parallel()

	type A struct{ Value string }

	t.Run("replace and decorate the same type in one module", func(t *testing.T) {
		t.Parallel()

		fxtest.New(t,
			fx.Provide(func() *A { return &A{Value: "provided"} }),
			fx.Replace(&A{Value: "replaced"}),
			fx.Decorate(func(a *A) *A {
				return &A{Value: a.Value + "+decorated"}
			}),
			fx.Invoke(func(a *A) {
				assert.Equal(t, "replaced+decorated", a.Value)
			}),
		).RequireStart().RequireStop()
	})

	t.Run("declaration order between replace and decorate does not matter", func(t *testing.T) {
		t.Parallel()

		fxtest.New(t,
			fx.Provide(func() *A { return &A{Value: "provided"} }),
			// Decorate is declared before Replace; the replacement must
			// still apply first.
			fx.Decorate(func(a *A) *A {
				return &A{Value: a.Value + "+decorated"}
			}),
			fx.Replace(&A{Value: "replaced"}),
			fx.Invoke(func(a *A) {
				assert.Equal(t, "replaced+decorated", a.Value)
			}),
		).RequireStart().RequireStop()
	})

	t.Run("one replacement feeds multiple decorators in one scope", func(t *testing.T) {
		t.Parallel()

		type B struct{ Value string }
		type C struct{ Value string }

		fxtest.New(t,
			fx.Provide(func() *A { return &A{Value: "provided"} }),
			fx.Provide(func() *B { return &B{} }),
			fx.Provide(func() *C { return &C{} }),
			fx.Replace(&A{Value: "replaced"}),
			fx.Decorate(func(a *A) *B { return &B{Value: a.Value + "->B"} }),
			fx.Decorate(func(a *A) *C { return &C{Value: a.Value + "->C"} }),
			fx.Invoke(func(b *B, c *C) {
				assert.Equal(t, "replaced->B", b.Value)
				assert.Equal(t, "replaced->C", c.Value)
			}),
		).RequireStart().RequireStop()
	})

	t.Run("decorators chain in declaration order within a scope", func(t *testing.T) {
		t.Parallel()

		type B struct{ Value string }
		type C struct{ Value string }

		fxtest.New(t,
			fx.Provide(func() *A { return &A{Value: "a"} }),
			fx.Provide(func() *B { return &B{} }),
			fx.Provide(func() *C { return &C{} }),
			fx.Decorate(func(a *A) *B { return &B{Value: a.Value + "->b"} }),
			fx.Decorate(func(b *B) *C { return &C{Value: b.Value + "->c"} }),
			fx.Invoke(func(c *C) {
				assert.Equal(t, "a->b->c", c.Value)
			}),
		).RequireStart().RequireStop()
	})

	t.Run("replacement only affects its target type", func(t *testing.T) {
		t.Parallel()

		type B struct{ Value string }

		fxtest.New(t,
			fx.Provide(func() *A { return &A{Value: "provided-a"} }),
			fx.Provide(func() *B { return &B{Value: "provided-b"} }),
			fx.Replace(&A{Value: "replaced-a"}),
			fx.Invoke(func(a *A, b *B) {
				assert.Equal(t, "replaced-a", a.Value)
				assert.Equal(t, "provided-b", b.Value)
			}),
		).RequireStart().RequireStop()
	})

	t.Run("chain extends across scopes without leaking", func(t *testing.T) {
		t.Parallel()

		fxtest.New(t,
			fx.Provide(func() *A { return &A{Value: "provided"} }),
			fx.Replace(&A{Value: "replaced"}),
			fx.Decorate(func(a *A) *A {
				return &A{Value: a.Value + "+root"}
			}),
			fx.Module("child",
				fx.Decorate(func(a *A) *A {
					return &A{Value: a.Value + "+child"}
				}),
				fx.Invoke(func(a *A) {
					assert.Equal(t, "replaced+root+child", a.Value)
				}),
			),
			// The root scope and sibling scopes are unaffected by the
			// child's decoration.
			fx.Invoke(func(a *A) {
				assert.Equal(t, "replaced+root", a.Value)
			}),
			fx.Module("sibling",
				fx.Invoke(func(a *A) {
					assert.Equal(t, "replaced+root", a.Value)
				}),
			),
		).RequireStart().RequireStop()
	})

	t.Run("decoration that does not consume the replaced type shadows it", func(t *testing.T) {
		t.Parallel()

		fxtest.New(t,
			fx.Provide(func() *A { return &A{Value: "provided"} }),
			fx.Replace(&A{Value: "replaced"}),
			// The decoration produces *A without consuming it, so its
			// own result wins over the replacement.
			fx.Decorate(func() *A { return &A{Value: "decorated"} }),
			fx.Invoke(func(a *A) {
				assert.Equal(t, "decorated", a.Value)
			}),
		).RequireStart().RequireStop()
	})

	t.Run("replaced field is the only field of the parameter object", func(t *testing.T) {
		t.Parallel()

		type params struct {
			fx.In

			A *A
		}

		fxtest.New(t,
			fx.Provide(func() *A { return &A{Value: "provided"} }),
			fx.Replace(&A{Value: "replaced"}),
			fx.Decorate(func(p params) *A {
				return &A{Value: p.A.Value + "+decorated"}
			}),
			fx.Invoke(func(a *A) {
				assert.Equal(t, "replaced+decorated", a.Value)
			}),
		).RequireStart().RequireStop()
	})
}

func TestTransformChainAnnotations(t *testing.T) {
	t.Parallel()

	type A struct{ Value string }

	t.Run("annotated replace and decorate with matching tags", func(t *testing.T) {
		t.Parallel()

		fxtest.New(t,
			fx.Provide(fx.Annotate(
				func() *A { return &A{Value: "provided"} },
				fx.ResultTags(`name:"a"`),
			)),
			fx.Replace(fx.Annotate(
				&A{Value: "replaced"},
				fx.ResultTags(`name:"a"`),
			)),
			fx.Decorate(fx.Annotate(
				func(a *A) *A { return &A{Value: a.Value + "+decorated"} },
				fx.ParamTags(`name:"a"`),
				fx.ResultTags(`name:"a"`),
			)),
			fx.Invoke(fx.Annotate(
				func(a *A) { assert.Equal(t, "replaced+decorated", a.Value) },
				fx.ParamTags(`name:"a"`),
			)),
		).RequireStart().RequireStop()
	})

	t.Run("parameter and result objects share the chain", func(t *testing.T) {
		t.Parallel()

		type B struct{ Value string }

		type params struct {
			fx.In

			A *A
			B *B
		}

		type results struct {
			fx.Out

			A *A
		}

		fxtest.New(t,
			fx.Provide(func() *A { return &A{Value: "provided"} }),
			fx.Provide(func() *B { return &B{Value: "b"} }),
			fx.Replace(&A{Value: "replaced"}),
			fx.Decorate(func(p params) results {
				// The replacement applies before the decoration, other
				// parameters are untouched.
				assert.Equal(t, "b", p.B.Value)
				return results{A: &A{Value: p.A.Value + "+decorated"}}
			}),
			fx.Invoke(func(a *A) {
				assert.Equal(t, "replaced+decorated", a.Value)
			}),
		).RequireStart().RequireStop()
	})

	t.Run("replace with fx.As feeds a decorator of the interface", func(t *testing.T) {
		t.Parallel()

		type writer interface{ Write([]byte) (int, error) }

		fxtest.New(t,
			fx.Provide(func() writer { return nopWriter(0) }),
			fx.Replace(fx.Annotate(nopWriter(1), fx.As(new(writer)))),
			fx.Decorate(func(w writer) writer {
				return nopWriter(2)
			}),
			fx.Invoke(func(w writer) {
				assert.Equal(t, nopWriter(2), w)
			}),
		).RequireStart().RequireStop()
	})

	t.Run("multi-key replacement keeps uncovered keys", func(t *testing.T) {
		t.Parallel()

		// The replacement produces both nopWriter and io.Writer. The
		// decoration covers only io.Writer; the concrete type must
		// still be replaced.
		fxtest.New(t,
			fx.Provide(func() nopWriter { return nopWriter(0) }),
			fx.Provide(func() io.Writer { return nopWriter(0) }),
			fx.Replace(fx.Annotate(
				nopWriter(1),
				fx.As(new(io.Writer)),
				fx.As(fx.Self()),
			)),
			fx.Decorate(func(w io.Writer) io.Writer {
				return nopWriter(2)
			}),
			fx.Invoke(func(w io.Writer, n nopWriter) {
				assert.Equal(t, nopWriter(2), w, "decorated interface")
				assert.Equal(t, nopWriter(1), n, "replaced concrete type")
			}),
		).RequireStart().RequireStop()
	})
}

type nopWriter int

func (nopWriter) Write(p []byte) (int, error) { return len(p), nil }

func TestTransformChainGroups(t *testing.T) {
	t.Parallel()

	t.Run("replace and decorate a value group in one module", func(t *testing.T) {
		t.Parallel()

		fxtest.New(t,
			fx.Provide(fx.Annotate(
				func() []string { return []string{"provided"} },
				fx.ResultTags(`group:"g,flatten"`),
			)),
			fx.Replace(fx.Annotate(
				[]string{"replaced"},
				fx.ResultTags(`group:"g"`),
			)),
			fx.Decorate(fx.Annotate(
				func(ss []string) []string { return append(ss, "decorated") },
				fx.ParamTags(`group:"g"`),
				fx.ResultTags(`group:"g"`),
			)),
			fx.Invoke(fx.Annotate(
				func(ss []string) {
					assert.Equal(t, []string{"replaced", "decorated"}, ss)
				},
				fx.ParamTags(`group:"g"`),
			)),
		).RequireStart().RequireStop()
	})
}

func TestTransformChainFailure(t *testing.T) {
	t.Parallel()

	type A struct{ Value string }

	t.Run("duplicate replacements of one type still error", func(t *testing.T) {
		t.Parallel()

		app := NewForTest(t,
			fx.Provide(func() *A { return &A{Value: "provided"} }),
			fx.Replace(&A{Value: "one"}),
			fx.Replace(&A{Value: "two"}),
		)
		err := app.Err()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "*fx_test.A already decorated")
	})

	t.Run("duplicate decorations of one type still error", func(t *testing.T) {
		t.Parallel()

		app := NewForTest(t,
			fx.Provide(func() *A { return &A{Value: "provided"} }),
			fx.Decorate(func(a *A) *A { return a }),
			fx.Decorate(func(a *A) *A { return a }),
		)
		err := app.Err()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "*fx_test.A already decorated")
	})

	t.Run("replacement and decoration of one type do not conflict", func(t *testing.T) {
		t.Parallel()

		app := NewForTest(t,
			fx.Provide(func() *A { return &A{Value: "provided"} }),
			fx.Replace(&A{Value: "replaced"}),
			fx.Decorate(func(a *A) *A { return &A{Value: a.Value + "+decorated"} }),
			fx.Invoke(func(a *A) {
				assert.Equal(t, "replaced+decorated", a.Value)
			}),
		)
		require.NoError(t, app.Err())
	})

	t.Run("replace without a provider still fails at injection", func(t *testing.T) {
		t.Parallel()

		type B struct{ Value string }

		app := NewForTest(t,
			fx.Replace(&B{Value: "replaced"}),
			fx.Invoke(func(b *B) {
				assert.Fail(t, "this should never run")
			}),
		)
		err := app.Err()
		require.Error(t, err)
		assert.Contains(t, err.Error(), "missing type: *fx_test.B")
	})

	t.Run("a failed chain leaves the graph unmodified", func(t *testing.T) {
		t.Parallel()

		// The second decoration is invalid, so the whole chain for this
		// module must be rejected before anything is registered: no
		// successful Decorated event may be emitted for the first,
		// otherwise-valid decoration.
		app, spy := NewSpied(
			fx.Provide(func() *A { return &A{Value: "provided"} }),
			fx.Decorate(func(a *A) *A { return &A{Value: a.Value + "+decorated"} }),
			fx.Decorate("not a function"),
		)
		err := app.Err()
		require.Error(t, err)

		for _, e := range spy.Events().SelectByTypeName("Decorated") {
			dec, ok := e.(*fxevent.Decorated)
			require.True(t, ok)
			assert.Error(t, dec.Err,
				"no decoration may be applied when the chain fails: %+v", dec)
		}
	})

	t.Run("a retry after a failed chain starts clean", func(t *testing.T) {
		t.Parallel()

		good := fx.Decorate(func(a *A) *A { return &A{Value: a.Value + "+decorated"} })

		app := NewForTest(t,
			fx.Provide(func() *A { return &A{Value: "provided"} }),
			good,
			fx.Decorate("not a function"),
		)
		require.Error(t, app.Err())

		// Retrying with a corrected chain must not observe any state
		// left behind by the failed attempt.
		fxtest.New(t,
			fx.Provide(func() *A { return &A{Value: "provided"} }),
			good,
			fx.Invoke(func(a *A) {
				assert.Equal(t, "provided+decorated", a.Value)
			}),
		).RequireStart().RequireStop()
	})
}
