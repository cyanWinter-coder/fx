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
	"reflect"
	"strings"
)

// This file implements the unified candidate-value transformation chain
// for a module.
//
// For each module, the values in the dependency graph flow through a
// single, deterministic pipeline:
//
//	provide -> replace -> decorate -> inject
//
//   - Replacements (fx.Replace) apply after the original candidates have
//     been determined and before any decoration or injection. A
//     replacement only affects its target type.
//   - Decorations (fx.Decorate) apply after replacements. Within a scope,
//     a decorator observes the replaced value for a key if one exists;
//     across scopes, a decorator observes the final value of its scope's
//     ancestors. Values never leak across sibling scopes.
//   - The chain is validated and composed in full before anything is
//     registered with the container, so a failure at any step leaves the
//     dependency graph unmodified and a later retry never observes
//     half-applied results.
//
// Because dig allows only one decorator per key per scope, replacements
// and decorations targeting the same key in the same module are composed
// into a single dig decorator that feeds the replaced value into the
// decorator.

// transformKey identifies a single value in the graph that a
// transformation step consumes or produces.
type transformKey struct {
	t     reflect.Type // element type for value groups
	name  string
	group string
}

func (k transformKey) String() string {
	if k.name != "" {
		return fmt.Sprintf("%v[name=%q]", k.t, k.name)
	}
	if k.group != "" {
		return fmt.Sprintf("%v[group=%q]", k.t, k.group)
	}
	return k.t.String()
}

// paramLeaf is a single consumed value in a transformation step's
// signature.
type paramLeaf struct {
	key      transformKey
	typ      reflect.Type // type as it appears in the signature ([]T for groups)
	optional bool
	arg      int   // index of the function argument
	path     []int // field path inside an fx.In struct; nil for direct params
}

// resultLeaf is a single produced value in a transformation step's
// signature.
type resultLeaf struct {
	key  transformKey
	typ  reflect.Type // type as it appears in the signature ([]T for groups)
	arg  int          // index of the function result
	path []int        // field path inside an fx.Out struct; nil for direct results
}

// transformSignature is the parsed shape of a transformation step:
// the values it consumes and the values it produces.
type transformSignature struct {
	ftype    reflect.Type
	params   []paramLeaf
	results  []resultLeaf
	hasError bool
}

// parseTransformSignature decomposes a function type into the individual
// graph values it consumes and produces, walking fx.In/fx.Out structs and
// honoring name/group/optional tags so that annotated and unannotated
// steps are matched by the same keys.
func parseTransformSignature(ft reflect.Type) (transformSignature, error) {
	sig := transformSignature{ftype: ft}
	if ft.Kind() != reflect.Func {
		return sig, fmt.Errorf("expected a function, got %v", ft)
	}
	for i := 0; i < ft.NumIn(); i++ {
		t := ft.In(i)
		if t == _typeOfError {
			return sig, fmt.Errorf("cannot depend on error: %v", ft)
		}
		if isIn(t) {
			if err := walkInFields(&sig, t, i, nil); err != nil {
				return sig, err
			}
			continue
		}
		sig.params = append(sig.params, paramLeaf{
			key: transformKey{t: t},
			typ: t,
			arg: i,
		})
	}
	numOut := ft.NumOut()
	for i := 0; i < numOut; i++ {
		t := ft.Out(i)
		if t == _typeOfError {
			if i != numOut-1 {
				return sig, fmt.Errorf("only the last result can be an error: %v", ft)
			}
			sig.hasError = true
			continue
		}
		if isOut(t) {
			walkOutFields(&sig, t, i, nil)
			continue
		}
		sig.results = append(sig.results, resultLeaf{
			key: transformKey{t: t},
			typ: t,
			arg: i,
		})
	}
	return sig, nil
}

// groupKeyName extracts the group name from a group tag value,
// dropping any options (e.g. `group:"server,flatten"` -> "server").
func groupKeyName(tag string) string {
	if i := strings.IndexByte(tag, ','); i >= 0 {
		return tag[:i]
	}
	return tag
}

func walkInFields(sig *transformSignature, t reflect.Type, arg int, path []int) error {
	for j := 1; j < t.NumField(); j++ {
		f := t.Field(j)
		fieldPath := append(append([]int(nil), path...), j)
		if f.Anonymous && isIn(f.Type) {
			if err := walkInFields(sig, f.Type, arg, fieldPath); err != nil {
				return err
			}
			continue
		}
		key := transformKey{t: f.Type, name: f.Tag.Get(_nameTag)}
		if group := groupKeyName(f.Tag.Get(_groupTag)); group != "" {
			if f.Type.Kind() != reflect.Slice {
				return fmt.Errorf("cannot use a value group with a non-slice field %v (%v)", f.Name, f.Type)
			}
			key.t, key.group = f.Type.Elem(), group
		}
		sig.params = append(sig.params, paramLeaf{
			key:      key,
			typ:      f.Type,
			optional: f.Tag.Get("optional") == "true",
			arg:      arg,
			path:     fieldPath,
		})
	}
	return nil
}

func walkOutFields(sig *transformSignature, t reflect.Type, arg int, path []int) {
	for j := 1; j < t.NumField(); j++ {
		f := t.Field(j)
		fieldPath := append(append([]int(nil), path...), j)
		if f.Anonymous && isOut(f.Type) {
			walkOutFields(sig, f.Type, arg, fieldPath)
			continue
		}
		key := transformKey{t: f.Type, name: f.Tag.Get(_nameTag)}
		if group := groupKeyName(f.Tag.Get(_groupTag)); group != "" && f.Type.Kind() == reflect.Slice {
			key.t, key.group = f.Type.Elem(), group
		}
		sig.results = append(sig.results, resultLeaf{
			key:  key,
			typ:  f.Type,
			arg:  arg,
			path: fieldPath,
		})
	}
}

// chainStep is a single entry in a module's transformation chain.
type chainStep struct {
	dec   decorator // original decorator entry (for stack traces and events)
	built any       // function to register, with annotations applied
	sig   transformSignature
}

// resultKeys returns the graph keys this step produces.
func (s *chainStep) resultKeys() []transformKey {
	keys := make([]transformKey, len(s.sig.results))
	for i, r := range s.sig.results {
		keys[i] = r.key
	}
	return keys
}

// chainError reports a failure to build a module's transformation chain.
// It carries the offending step so the caller can log an event for it.
type chainError struct {
	step *chainStep
	err  error
}

func (e *chainError) Error() string { return e.err.Error() }
func (e *chainError) Unwrap() error { return e.err }

// plannedRegistration is a single dig.Decorate call derived from a
// module's transformation chain. It covers either a standalone step or
// one or more replacements composed with a decoration.
type plannedRegistration struct {
	target   any          // function to register with dig
	replaces []*chainStep // replacements covered by this registration, if any
	decorate *chainStep   // decoration covered by this registration, if any
}

// replaceBinding pairs a replacement with the key under which a
// decoration absorbs it.
type replaceBinding struct {
	replace *chainStep
	key     transformKey
}

// buildTransformChain validates a module's decorators and replacements
// and plans the registrations needed to apply them.
//
// The chain applies replacements (in declaration order) before
// decorations (in declaration order). Nothing is registered with the
// container here; callers apply the returned plan in order, so a
// validation failure leaves the dependency graph unmodified.
func buildTransformChain(decorators []decorator) ([]plannedRegistration, error) {
	// 1. Order the chain: all replacements, then all decorations, each
	//    in declaration order.
	var replaces, decorates []*chainStep
	for _, d := range decorators {
		step, err := newChainStep(d)
		if err != nil {
			return nil, &chainError{step: &chainStep{dec: d}, err: err}
		}
		if d.IsReplace {
			replaces = append(replaces, step)
		} else {
			decorates = append(decorates, step)
		}
	}

	// 2. Validate that no key is replaced or decorated twice in this
	//    scope.
	replacedBy := make(map[transformKey]*chainStep)
	for _, r := range replaces {
		for _, k := range r.resultKeys() {
			if prev, ok := replacedBy[k]; ok {
				return nil, &chainError{step: r, err: errAlreadyDecorated(prev, k)}
			}
			replacedBy[k] = r
		}
	}
	decoratedBy := make(map[transformKey]*chainStep)
	for _, d := range decorates {
		for _, k := range d.resultKeys() {
			if prev, ok := decoratedBy[k]; ok {
				return nil, &chainError{step: d, err: errAlreadyDecorated(prev, k)}
			}
			decoratedBy[k] = d
		}
	}

	// 3. Pair replacements with decorations of the same key. Each pair
	//    is composed into a single registration so that the decoration
	//    observes the replaced value.
	bindings := make(map[*chainStep][]replaceBinding) // decorate -> absorbed replacements
	absorbed := make(map[*chainStep][]transformKey)   // replace -> keys absorbed by compositions
	for _, d := range decorates {
		for _, k := range d.resultKeys() {
			r, ok := replacedBy[k]
			if !ok {
				continue
			}
			bindings[d] = append(bindings[d], replaceBinding{replace: r, key: k})
			absorbed[r] = append(absorbed[r], k)
		}
	}

	// 4. Plan registrations in chain order: replacements first, then
	//    decorations.
	var regs []plannedRegistration
	for _, r := range replaces {
		keys := absorbed[r]
		if len(keys) == 0 {
			regs = append(regs, plannedRegistration{target: r.built, replaces: []*chainStep{r}})
			continue
		}
		// A replacement absorbed by a composition still registers any
		// remaining keys it produces.
		pruned, err := pruneReplace(r, keys)
		if err != nil {
			return nil, &chainError{step: r, err: err}
		}
		if pruned != nil {
			regs = append(regs, plannedRegistration{target: pruned, replaces: []*chainStep{r}})
		}
	}
	for _, d := range decorates {
		bs := bindings[d]
		if len(bs) == 0 {
			regs = append(regs, plannedRegistration{target: d.built, decorate: d})
			continue
		}
		target, err := composeReplaceDecorate(d, bs)
		if err != nil {
			return nil, &chainError{step: d, err: err}
		}
		reg := plannedRegistration{target: target, decorate: d}
		for _, b := range bs {
			reg.replaces = append(reg.replaces, b.replace)
		}
		regs = append(regs, reg)
	}
	return regs, nil
}

// newChainStep builds a chain step from a decorator entry, applying any
// fx.Annotate annotations and parsing the resulting signature.
func newChainStep(d decorator) (*chainStep, error) {
	step := &chainStep{dec: d}
	target := d.Target
	if ann, ok := target.(annotated); ok {
		built, err := ann.Build()
		if err != nil {
			return nil, err
		}
		target = built
	}
	ft := reflect.TypeOf(target)
	if ft == nil || ft.Kind() != reflect.Func {
		return nil, fmt.Errorf("expected a function, got %v (%T)", target, target)
	}
	sig, err := parseTransformSignature(ft)
	if err != nil {
		return nil, err
	}
	step.built = target
	step.sig = sig
	return step, nil
}

// errAlreadyDecorated mirrors dig's duplicate-decoration error so that
// existing behavior for repeated replacements and decorations is
// preserved.
func errAlreadyDecorated(prev *chainStep, k transformKey) error {
	return fmt.Errorf("cannot decorate using function %v: %v already decorated",
		prev.sig.ftype, k)
}

// pruneReplace returns a function that produces only the replacement's
// remaining keys once the given keys have been absorbed by composed
// decorations. It returns nil if no keys remain.
func pruneReplace(r *chainStep, absorbed []transformKey) (any, error) {
	var remaining []resultLeaf
	for _, res := range r.sig.results {
		if !containsKey(absorbed, res.key) {
			remaining = append(remaining, res)
		}
	}
	if len(remaining) == 0 {
		return nil, nil
	}

	// Synthesize a function returning the remaining values. A single
	// untagged result is returned directly; anything else is packed into
	// an fx.Out struct so that name and group tags are preserved.
	var outType reflect.Type
	direct := len(remaining) == 1 && remaining[0].key.name == "" && remaining[0].key.group == ""
	if direct {
		outType = remaining[0].typ
	} else {
		fields := []reflect.StructField{_outAnnotationField}
		for i, res := range remaining {
			fields = append(fields, reflect.StructField{
				Name: fmt.Sprintf("Field%d", i),
				Type: res.typ,
				Tag:  tagFor(res.key),
			})
		}
		outType = reflect.StructOf(fields)
	}
	ft := reflect.FuncOf(nil, []reflect.Type{outType}, false)
	rbuilt := reflect.ValueOf(r.built)
	fv := reflect.MakeFunc(ft, func([]reflect.Value) []reflect.Value {
		results := rbuilt.Call(nil)
		if direct {
			return []reflect.Value{extractResultValue(results, remaining[0])}
		}
		out := reflect.New(outType).Elem()
		for i, res := range remaining {
			out.Field(i + 1).Set(extractResultValue(results, res))
		}
		return []reflect.Value{out}
	})
	return fv.Interface(), nil
}

func containsKey(keys []transformKey, k transformKey) bool {
	for _, other := range keys {
		if other == k {
			return true
		}
	}
	return false
}

// tagFor renders the struct tag for a result field producing the given
// key.
func tagFor(k transformKey) reflect.StructTag {
	var tags []string
	if k.name != "" {
		tags = append(tags, fmt.Sprintf(`name:%q`, k.name))
	}
	if k.group != "" {
		tags = append(tags, fmt.Sprintf(`group:%q`, k.group))
	}
	return reflect.StructTag(strings.Join(tags, " "))
}

// extractResultValue pulls a single leaf value out of a function's
// results, following the leaf's argument index and fx.Out field path.
func extractResultValue(results []reflect.Value, leaf resultLeaf) reflect.Value {
	v := results[leaf.arg]
	for _, idx := range leaf.path {
		v = v.Field(idx)
	}
	return v
}

// composeReplaceDecorate builds a single decorator function that feeds
// each replacement's value for the shared key into the decoration, so
// the decoration transforms the replaced values instead of the
// originally provided ones.
//
// The composed function's parameters are the decoration's parameters
// minus the replaced keys; its results are the decoration's results.
func composeReplaceDecorate(d *chainStep, bs []replaceBinding) (any, error) {
	dt := d.sig.ftype
	if dt.IsVariadic() {
		return nil, fmt.Errorf(
			"cannot combine fx.Replace with variadic decorator %v", dt)
	}

	// Locate the decoration's parameters for the replaced keys.
	// Bindings whose key the decoration does not consume are shadowed by
	// the decoration's own result for that key.
	type paramBinding struct {
		replace *chainStep
		leaf    *resultLeaf // the replacement's result for the shared key
	}
	removed := make(map[int][]paramBinding)   // direct params: arg -> binding
	removedIn := make(map[int][]paramBinding) // fx.In fields: arg -> bindings
	paths := make(map[int][][]int)            // fx.In fields: arg -> removed field paths
	for _, b := range bs {
		var rleaf *resultLeaf
		for i, res := range b.replace.sig.results {
			if res.key == b.key {
				rleaf = &b.replace.sig.results[i]
				break
			}
		}
		if rleaf == nil {
			return nil, fmt.Errorf("replacement for %v not found", b.key)
		}
		var target *paramLeaf
		for i, p := range d.sig.params {
			if p.key == b.key {
				target = &d.sig.params[i]
				break
			}
		}
		if target == nil {
			continue // shadowed by the decoration's own result
		}
		pb := paramBinding{replace: b.replace, leaf: rleaf}
		if target.path == nil {
			removed[target.arg] = append(removed[target.arg], pb)
		} else {
			removedIn[target.arg] = append(removedIn[target.arg], pb)
			paths[target.arg] = append(paths[target.arg], target.path)
		}
	}

	if len(removed) == 0 && len(removedIn) == 0 {
		// No consumed keys to substitute; register the decoration as-is.
		return d.built, nil
	}

	// Build the composed signature: the decoration's parameters with the
	// replaced keys removed.
	var ins []reflect.Type
	for i := 0; i < dt.NumIn(); i++ {
		if _, ok := removed[i]; ok {
			continue
		}
		if ps, ok := paths[i]; ok {
			ins = append(ins, reduceInType(dt.In(i), ps))
			continue
		}
		ins = append(ins, dt.In(i))
	}
	outs := make([]reflect.Type, dt.NumOut())
	for i := range outs {
		outs[i] = dt.Out(i)
	}
	composedType := reflect.FuncOf(ins, outs, false)

	dbuilt := reflect.ValueOf(d.built)
	fv := reflect.MakeFunc(composedType, func(args []reflect.Value) []reflect.Value {
		// Replacements apply first: their values become the candidates
		// for the shared keys.
		kvals := make(map[int][]reflect.Value) // arg -> replacement values, binding order
		for arg, pbs := range removed {
			for _, pb := range pbs {
				v := extractResultValue(reflect.ValueOf(pb.replace.built).Call(nil), *pb.leaf)
				kvals[arg] = append(kvals[arg], v)
			}
		}
		for arg, pbs := range removedIn {
			for _, pb := range pbs {
				v := extractResultValue(reflect.ValueOf(pb.replace.built).Call(nil), *pb.leaf)
				kvals[arg] = append(kvals[arg], v)
			}
		}

		// Rebuild the decoration's arguments, substituting the replaced
		// values for the shared keys.
		dargs := make([]reflect.Value, 0, dt.NumIn())
		ai := 0
		for i := 0; i < dt.NumIn(); i++ {
			switch {
			case len(removed[i]) > 0:
				dargs = append(dargs, kvals[i][0])
			case len(removedIn[i]) > 0:
				dargs = append(dargs, rebuildInValue(dt.In(i), args[ai], paths[i], kvals[i]))
				ai++
			default:
				dargs = append(dargs, args[ai])
				ai++
			}
		}
		return dbuilt.Call(dargs)
	})
	return fv.Interface(), nil
}

// reduceInType returns a copy of the fx.In struct type t with the fields
// at the given paths removed.
func reduceInType(t reflect.Type, paths [][]int) reflect.Type {
	fields := make([]reflect.StructField, 0, t.NumField())
	for j := 0; j < t.NumField(); j++ {
		f := t.Field(j)
		var suffixes [][]int
		drop := false
		for _, p := range paths {
			if p[0] != j {
				continue
			}
			if len(p) == 1 {
				drop = true
			} else {
				suffixes = append(suffixes, p[1:])
			}
		}
		if drop {
			continue
		}
		if len(suffixes) > 0 {
			f.Type = reduceInType(f.Type, suffixes)
		}
		fields = append(fields, f)
	}
	return reflect.StructOf(fields)
}

// rebuildInValue constructs a value of the original fx.In struct type t
// from a value of its reduced form, filling the removed fields at paths
// with the corresponding values from kvals.
func rebuildInValue(t reflect.Type, reduced reflect.Value, paths [][]int, kvals []reflect.Value) reflect.Value {
	v := reflect.New(t).Elem()
	ri := 0
	for j := 0; j < t.NumField(); j++ {
		var (
			suffixes [][]int
			subVals  []reflect.Value
			leafVal  reflect.Value
			isLeaf   bool
		)
		for pi, p := range paths {
			if p[0] != j {
				continue
			}
			if len(p) == 1 {
				isLeaf, leafVal = true, kvals[pi]
			} else {
				suffixes = append(suffixes, p[1:])
				subVals = append(subVals, kvals[pi])
			}
		}
		switch {
		case isLeaf:
			v.Field(j).Set(leafVal)
		case len(suffixes) > 0:
			v.Field(j).Set(rebuildInValue(t.Field(j).Type, reduced.Field(ri), suffixes, subVals))
			ri++
		default:
			v.Field(j).Set(reduced.Field(ri))
			ri++
		}
	}
	return v
}
