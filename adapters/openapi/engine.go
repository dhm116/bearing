package openapi

import (
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/types/known/structpb"

	eventv1alpha1 "bearing.example/gen/go/bearing/event/v1alpha1"
	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/model"
)

// ProposedPPM is the confidence of a relation the adapter only guesses: the
// same as the Kubernetes adapter gives a repository read from an image. Such a
// relation also carries the qualifier AttrProposed, so a reader need not know
// the number.
const ProposedPPM = 300000

// AttrProposed is the qualifier on a proposed relation.
const AttrProposed = "proposed"

// IsProposed reports whether a relation went out as a proposal (ADR 2).
func IsProposed(r *modelv1alpha1.Relation) bool {
	v, ok := r.GetAttributes()[AttrProposed]
	return ok && v.GetBoolValue()
}

// Item is one raw item of a list, as the source returned it, with the kind
// it belongs to.
type Item struct {
	// Kind is the kind's name in the mapping, without the namespace.
	Kind string
	// Raw is the decoded JSON object. A handler may read any of it, even a
	// secret, to parse it; what it puts in the observation is checked.
	Raw map[string]any
}

// Handler turns an item into an observation. A nil observation drops the
// item.
type Handler func(ctx context.Context, it Item) (*modelv1alpha1.ObservationData, error)

// Middleware wraps a Handler, in the style of Go HTTP middleware: call next
// to get the observation the mapping builds, then add relations or
// attributes, or return nil to drop the item. It names terms in the
// mapping's namespace, by Adapter.Term.
type Middleware func(next Handler) Handler

// Use registers middleware for a kind, by its name in the mapping. The first
// registered is the outermost. Use before serving.
func (a *Adapter) Use(kindName string, m Middleware) error {
	if a.m.byName[kindName] == nil {
		return fmt.Errorf("openapi: Use: %q is not a kind of the mapping", clip(kindName))
	}
	a.mw[kindName] = append(a.mw[kindName], m)
	return nil
}

// Term returns the full name of one of the mapping's terms, which middleware
// uses for the attributes and relations it adds: Term("depends_on") is
// "io.k8s:depends_on" in the io.k8s namespace.
func (a *Adapter) Term(name string) string { return a.m.ns + ":" + name }

// built is what the mapping itself made of one item.
type built struct {
	// key is the key the mapping built; a handler cannot change it.
	key string
	// evidence and snapshots are the mapping's own copies, since a handler is
	// given the observation itself and could rewrite them.
	evidence  *modelv1alpha1.Evidence
	snapshots []*modelv1alpha1.SnapshotScope
	// trusted holds the relations the mapping built, which the final check
	// leaves as they are.
	trusted map[*modelv1alpha1.Relation]bool
	dropped map[string]int
}

// observe builds the observation for one item, runs the kind's middleware and
// checks the result. It returns nil for an item with no key or one a handler
// dropped. dropped counts, by label, the fields that did not leave.
func (a *Adapter) observe(ctx context.Context, k *kind, r *route, cfg *Config, item map[string]any, at time.Time, evidence string) (*eventv1alpha1.Observation, map[string]int, error) {
	b := &built{trusted: map[*modelv1alpha1.Relation]bool{}, dropped: map[string]int{}}
	sp := a.labels(r)
	base := func(context.Context, Item) (*modelv1alpha1.ObservationData, error) {
		return a.build(k, cfg, item, evidence, b, sp), nil
	}
	h := Handler(base)
	mws := a.mw[k.name]
	for i := len(mws) - 1; i >= 0; i-- {
		h = mws[i](h)
	}
	data, err := h(ctx, Item{Kind: k.name, Raw: item})
	if err != nil {
		return nil, nil, fmt.Errorf("%s: %w", k.name, err)
	}
	if data == nil || b.key == "" {
		return nil, nil, nil
	}
	b.countUnread(k, item, sp)
	ob := model.NewObservation(Source, at, a.check(k, data, b))
	ob.ModuleVersion = a.m.version
	return ob, b.dropped, nil
}

// build makes the observation from the mapping alone, and records what it
// built in b.
func (a *Adapter) build(k *kind, cfg *Config, item map[string]any, evidence string, b *built, sp schemaPaths) *modelv1alpha1.ObservationData {
	key, ok := a.keyOf(k, cfg, item)
	if !ok {
		return nil
	}
	b.key = key
	d := &modelv1alpha1.ObservationData{
		Entity:   &modelv1alpha1.Entity{Kind: k.full, Key: key, Attributes: map[string]*structpb.Value{}},
		Evidence: &modelv1alpha1.Evidence{Url: evidence},
	}
	for _, f := range k.fields {
		if f.path == nil {
			continue
		}
		if v, ok := a.attribute(f, item, b, sp); ok {
			d.Entity.Attributes[f.full] = v
		}
	}
	for _, rf := range k.refs {
		if rf.field == nil {
			continue
		}
		for _, rel := range a.relations(k, rf, cfg, item) {
			d.Relations = append(d.Relations, rel)
			b.trusted[rel] = true
		}
	}
	if len(k.refs) > 0 {
		var preds []string
		for _, rf := range k.refs {
			preds = append(preds, rf.full)
		}
		slices.Sort(preds)
		d.Snapshots = []*modelv1alpha1.SnapshotScope{{Direction: modelv1alpha1.Direction_DIRECTION_OUT, Predicates: preds}}
	}
	b.evidence = proto.CloneOf(d.Evidence)
	for _, sn := range d.Snapshots {
		b.snapshots = append(b.snapshots, proto.CloneOf(sn))
	}
	return d
}

// keyOf builds the item's key from the mapping's key rule.
func (a *Adapter) keyOf(k *kind, cfg *Config, item map[string]any) (string, bool) {
	id, ok := keyID(k, cfg, item)
	if !ok {
		return "", false
	}
	return string(model.NewKey(a.m.keyNS, k.keyType, id)), true
}

// keyID joins the parts of a kind's key rule. A part that is missing, empty or
// holds a "/" gives no key.
func keyID(k *kind, cfg *Config, item map[string]any) (string, bool) {
	parts := make([]string, 0, len(k.key))
	for _, p := range k.key {
		var s string
		switch {
		case p.field != nil:
			vals := p.field.get(item)
			if len(vals) != 1 {
				return "", false
			}
			v, ok := scalarString(vals[0])
			if !ok {
				return "", false
			}
			s = v
		case p.config != "":
			s = cfg.Params[p.config]
		default:
			s = p.value
		}
		if s == "" || strings.Contains(s, "/") {
			return "", false
		}
		parts = append(parts, s)
	}
	return strings.Join(parts, "/"), true
}

// scalarString renders a string, or a whole number, as text.
func scalarString(v any) (string, bool) {
	switch x := v.(type) {
	case string:
		return x, x != ""
	case float64:
		if x == float64(int64(x)) {
			return strconv.FormatInt(int64(x), 10), true
		}
	}
	return "", false
}

// attribute reads one field of an item as its declared type. A value of the
// wrong type, or an object or list of objects with no reason to send it,
// counts as dropped and never leaves.
func (a *Adapter) attribute(f *field, item map[string]any, b *built, sp schemaPaths) (*structpb.Value, bool) {
	vals := f.path.get(item)
	if len(vals) == 0 {
		return nil, false
	}
	out := make([]*structpb.Value, 0, len(vals))
	for _, v := range vals {
		sv, ok := convert(f, v)
		if !ok {
			b.dropped[sp.label(f.path.keys())]++
			return nil, false
		}
		out = append(out, sv)
	}
	if f.card == modelv1alpha1.Cardinality_CARDINALITY_MANY {
		return structpb.NewListValue(&structpb.ListValue{Values: out}), true
	}
	return out[0], true
}

func convert(f *field, v any) (*structpb.Value, bool) {
	switch f.vtype {
	case modelv1alpha1.ValueType_VALUE_TYPE_STRING:
		if s, ok := v.(string); ok {
			return structpb.NewStringValue(s), true
		}
	case modelv1alpha1.ValueType_VALUE_TYPE_FLOAT:
		if n, ok := v.(float64); ok {
			return structpb.NewNumberValue(n), true
		}
	case modelv1alpha1.ValueType_VALUE_TYPE_BOOL:
		if t, ok := v.(bool); ok {
			return structpb.NewBoolValue(t), true
		}
	case modelv1alpha1.ValueType_VALUE_TYPE_TIME:
		if s, ok := v.(string); ok {
			if t, err := time.Parse(time.RFC3339Nano, s); err == nil {
				return model.TimeValue(t), true
			}
		}
	case modelv1alpha1.ValueType_VALUE_TYPE_JSON:
		if _, scalar := v.(map[string]any); scalar && !hasReason(f.reason) {
			return nil, false // a whole map needs a reason
		}
		if sv, err := structpb.NewValue(v); err == nil {
			return sv, true
		}
	}
	return nil, false
}

// relations makes the relations a reference reads from an item.
func (a *Adapter) relations(k *kind, rf *ref, cfg *Config, item map[string]any) []*modelv1alpha1.Relation {
	var out []*modelv1alpha1.Relation
	seen := map[string]bool{}
	for _, v := range rf.field.get(item) {
		var to string
		if rf.embedded {
			obj, ok := v.(map[string]any)
			if !ok {
				continue
			}
			id, ok := keyID(rf.target, cfg, obj)
			if !ok {
				continue // an object without the target's key is not a reference
			}
			to = string(model.NewKey(a.m.keyNS, rf.target.keyType, id))
		} else {
			id, ok := scalarString(v)
			if !ok || strings.Contains(id, "/") {
				continue
			}
			to = string(model.NewKey(a.m.keyNS, rf.target.keyType, id))
		}
		if seen[to] {
			continue
		}
		seen[to] = true
		rel := &modelv1alpha1.Relation{Type: rf.full, End: &modelv1alpha1.Relation_To{To: to}}
		if !rf.embedded {
			propose(rel)
		}
		out = append(out, rel)
	}
	return out
}

// propose marks a relation as a guess.
func propose(r *modelv1alpha1.Relation) {
	r.ConfidencePpm = proto.Uint32(ProposedPPM)
	if r.Attributes == nil {
		r.Attributes = map[string]*structpb.Value{}
	}
	r.Attributes[AttrProposed] = structpb.NewBoolValue(true)
}

// check is the final field check, after every handler: only the terms the
// mapping declares leave, in the observation the mapping's key and kind name.
// What a handler adds that the mapping does not declare is removed and counted
// as dropped, except a relation, which goes out proposed.
func (a *Adapter) check(k *kind, got *modelv1alpha1.ObservationData, b *built) *modelv1alpha1.ObservationData {
	out := &modelv1alpha1.ObservationData{
		Entity:    &modelv1alpha1.Entity{Kind: k.full, Key: b.key, Attributes: map[string]*structpb.Value{}},
		Evidence:  b.evidence,
		Snapshots: b.snapshots,
	}
	for name, v := range got.GetEntity().GetAttributes() {
		if k.attrs[name] == nil {
			b.dropped["other"]++
			continue
		}
		out.Entity.Attributes[name] = v
	}
	// A handler may not widen the snapshot, claim aliases or linked IDs, add
	// attribute claims or rewrite times: none of those is a declared field.
	if e := got.GetEntity(); len(e.GetAliases())+len(e.GetLinkedIds()) > 0 || len(got.GetAttributeClaims()) > 0 || e.GetDeleted() {
		b.dropped["other"]++
	}
	for _, rel := range got.GetRelations() {
		if b.trusted[rel] {
			out.Relations = append(out.Relations, rel)
			continue
		}
		if r := a.handlerRelation(k, rel); r != nil {
			out.Relations = append(out.Relations, r)
		} else {
			b.dropped["other"]++
		}
	}
	return out
}

// handlerRelation checks a relation a handler added. Its type must be in the
// mapping's namespace, written in full or bare. It is asserted only when the
// kind declares it for middleware (a reference with no field); any other is a
// proposal. Its qualifiers are limited to the ones the reference lists.
func (a *Adapter) handlerRelation(k *kind, rel *modelv1alpha1.Relation) *modelv1alpha1.Relation {
	typ := rel.GetType()
	if !strings.Contains(typ, ":") {
		typ = a.Term(typ)
	}
	if !strings.HasPrefix(typ, a.m.ns+":") || (rel.GetTo() == "" && rel.GetFrom() == "") {
		return nil // never a term of another namespace, core's included
	}
	out := &modelv1alpha1.Relation{Type: typ, End: rel.GetEnd()}
	rf := k.rels[typ]
	for q, v := range rel.GetAttributes() {
		if rf != nil && rf.qualifiers[q] {
			if out.Attributes == nil {
				out.Attributes = map[string]*structpb.Value{}
			}
			out.Attributes[q] = v
		}
	}
	if rf == nil || rf.field != nil {
		propose(out)
	}
	return out
}

// countUnread adds to b.dropped one for each leaf of the item that nothing in
// the mapping reads: the fields that never leave. A leaf is labelled with the
// path the spec describes, or "other".
func (b *built) countUnread(k *kind, item map[string]any, sp schemaPaths) {
	var walk func(v any, keys []string)
	walk = func(v any, keys []string) {
		switch x := v.(type) {
		case map[string]any:
			for name, c := range x {
				walk(c, append(keys[:len(keys):len(keys)], name))
			}
		case []any:
			for _, c := range x {
				walk(c, keys)
			}
		case nil:
		default:
			if len(keys) > 0 && !covered(k, keys) {
				b.dropped[sp.label(keys)]++
			}
		}
	}
	walk(item, nil)
}

// covered reports whether the mapping reads the leaf at keys, or a path above
// it: listing a whole map lists each key in it.
func covered(k *kind, keys []string) bool {
	for _, p := range k.read {
		if len(p) <= len(keys) && slices.Equal(p.keys(), keys[:len(p)]) {
			return true
		}
	}
	return false
}
