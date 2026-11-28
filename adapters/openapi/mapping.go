package openapi

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"

	configv1alpha1 "bearing.example/gen/go/bearing/config/v1alpha1"
	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
	"bearing.example/pkg/vocab"
)

var (
	kindName    = regexp.MustCompile(`^[A-Z][A-Za-z0-9]*$`)
	termName    = regexp.MustCompile(`^[a-z][a-z0-9_]*$`)
	keyNSName   = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)
	placeholder = regexp.MustCompile(`\{([^{}]*)\}`)
)

// mapping is an AdapterMapping that passed validation, with every path parsed
// and every name resolved, so the engine never re-reads the proto.
type mapping struct {
	pb      *configv1alpha1.AdapterMapping
	ns      string
	version string
	keyNS   string
	kinds   []*kind
	byName  map[string]*kind
}

type kind struct {
	name   string
	full   string
	routes []*route
	// keyType and key build the record's key.
	keyType string
	key     []keyPart
	fields  []*field
	refs    []*ref
	// read lists the paths of an item the mapping reads, for any reason: a
	// leaf under one of them is not a dropped field.
	read []fieldPath
	// provides lists the paths other kinds' routes take their parameters
	// from, which a sync collects as it reads this kind.
	provides []fieldPath
	// attrs and rels are the terms an observation of the kind may carry,
	// by full name.
	attrs map[string]*field
	rels  map[string]*ref
}

type route struct {
	method string
	named  bool // a POST the mapping names
	path   string
	pb     *configv1alpha1.Route
	items  fieldPath
	params []param
	paging *configv1alpha1.Paging
	next   fieldPath
	// listParam indexes the one param whose values are a list, or -1.
	listParam int
	// schema is the set of paths the pinned spec describes for an item,
	// built once on first use.
	schemaOnce sync.Once
	schema     schemaPaths
}

type param struct {
	name   string
	value  string
	config string
	from   *kind
	field  fieldPath
}

type keyPart struct {
	field  fieldPath
	config string
	value  string
}

type field struct {
	path   fieldPath // empty: declared for middleware
	name   string
	full   string
	vtype  modelv1alpha1.ValueType
	card   modelv1alpha1.Cardinality
	policy modelv1alpha1.ConflictPolicy
	reason string
}

type ref struct {
	name       string
	full       string
	field      fieldPath // empty: declared for middleware
	target     *kind
	embedded   bool
	card       modelv1alpha1.Cardinality
	policy     modelv1alpha1.ConflictPolicy
	qualifiers map[string]bool
}

// hasReason reports whether a reason says something: empty and TODO are
// missing (ADR 14).
func hasReason(s string) bool {
	s = strings.TrimSpace(s)
	return s != "" && !strings.EqualFold(s, "todo")
}

// compile validates m and resolves it. file names the mapping in errors.
func compile(file string, m *configv1alpha1.AdapterMapping) (*mapping, error) {
	c := &compiler{file: file, shapes: map[string]string{}}
	mp, err := c.compile(m)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", file, err)
	}
	return mp, nil
}

type compiler struct {
	file string
	// shapes holds the shape of each term name used so far, so a name used by
	// two kinds has one shape (ADR 13).
	shapes map[string]string
}

func (c *compiler) compile(m *configv1alpha1.AdapterMapping) (*mapping, error) {
	if m.GetApiVersion() != "bearing/v1alpha1" || m.GetKind() != "AdapterMapping" {
		return nil, fmt.Errorf("want apiVersion bearing/v1alpha1 and kind AdapterMapping, got %q and %q", clip(m.GetApiVersion()), clip(m.GetKind()))
	}
	s := m.GetSpec()
	mp := &mapping{pb: m, ns: s.GetNamespace(), version: s.GetVersion(), keyNS: s.GetKeyNamespace(), byName: map[string]*kind{}}
	if !vocab.ValidNamespace(mp.ns) || mp.ns == vocab.CoreNamespace || strings.HasSuffix(mp.ns, ".core") || mp.ns == "core" {
		return nil, fmt.Errorf("spec.namespace %q must be a reverse domain such as io.k8s, and never the core's", clip(mp.ns))
	}
	if mp.version == "" {
		return nil, fmt.Errorf("spec.version is required")
	}
	if !keyNSName.MatchString(mp.keyNS) {
		return nil, fmt.Errorf("spec.key_namespace %q must be lowercase letters, digits and hyphens", clip(mp.keyNS))
	}
	if len(s.GetKinds()) == 0 {
		return nil, fmt.Errorf("spec.kinds is empty")
	}
	// Names first, so a route or reference may point at any kind.
	for _, k := range s.GetKinds() {
		if !kindName.MatchString(k.GetName()) {
			return nil, fmt.Errorf("kind %q must start with a capital letter and hold letters and digits", clip(k.GetName()))
		}
		if mp.byName[k.GetName()] != nil {
			return nil, fmt.Errorf("kind %s is listed twice", k.GetName())
		}
		kd := &kind{name: k.GetName(), full: vocab.Full(mp.ns, k.GetName()), attrs: map[string]*field{}, rels: map[string]*ref{}}
		mp.kinds = append(mp.kinds, kd)
		mp.byName[kd.name] = kd
	}
	for i, k := range s.GetKinds() {
		if err := c.kind(mp, mp.kinds[i], k, i); err != nil {
			return nil, fmt.Errorf("kind %s: %w", k.GetName(), err)
		}
	}
	for i, k := range s.GetKinds() {
		if err := c.references(mp, mp.kinds[i], k); err != nil {
			return nil, fmt.Errorf("kind %s: %w", k.GetName(), err)
		}
	}
	for _, sg := range s.GetSuggestions() {
		if sg.GetPredicate() == configv1alpha1.MappingPredicate_MAPPING_PREDICATE_UNSPECIFIED || sg.GetObject() == "" || strings.Contains(sg.GetObject(), ":") {
			return nil, fmt.Errorf("suggestion for %q needs a predicate and a bare core term", clip(sg.GetTerm()))
		}
		if _, ok := c.shapes[sg.GetTerm()]; !ok && mp.byName[sg.GetTerm()] == nil {
			return nil, fmt.Errorf("suggestion names %q, which is not a term of this mapping", clip(sg.GetTerm()))
		}
	}
	return mp, nil
}

func (c *compiler) kind(mp *mapping, kd *kind, k *configv1alpha1.MappedKind, index int) error {
	if len(k.GetRoutes()) == 0 {
		return fmt.Errorf("routes is empty")
	}
	for _, r := range k.GetRoutes() {
		rt, err := c.route(mp, index, r)
		if err != nil {
			return fmt.Errorf("route %s: %w", clip(r.GetPath()), err)
		}
		kd.routes = append(kd.routes, rt)
	}
	if err := c.key(kd, k.GetKey()); err != nil {
		return err
	}
	for _, f := range k.GetFields() {
		fl, err := c.field(mp, kd, f)
		if err != nil {
			return fmt.Errorf("field %s: %w", clip(f.GetPath()+f.GetName()), err)
		}
		kd.fields = append(kd.fields, fl)
	}
	return nil
}

// references compiles a kind's references, once every kind's key is known.
func (c *compiler) references(mp *mapping, kd *kind, k *configv1alpha1.MappedKind) error {
	for _, r := range k.GetReferences() {
		rf, err := c.ref(mp, kd, r)
		if err != nil {
			return fmt.Errorf("reference %s: %w", clip(r.GetName()), err)
		}
		kd.refs = append(kd.refs, rf)
	}
	return nil
}

func (c *compiler) route(mp *mapping, index int, r *configv1alpha1.Route) (*route, error) {
	rt := &route{pb: r, path: r.GetPath(), paging: r.GetPaging(), listParam: -1}
	switch r.GetMethod() {
	case configv1alpha1.HttpMethod_HTTP_METHOD_UNSPECIFIED, configv1alpha1.HttpMethod_HTTP_METHOD_GET:
		rt.method = "GET"
	case configv1alpha1.HttpMethod_HTTP_METHOD_QUERY:
		rt.method = "QUERY"
	case configv1alpha1.HttpMethod_HTTP_METHOD_POST:
		rt.method, rt.named = "POST", true
		if !hasReason(r.GetReason()) {
			return nil, fmt.Errorf("a POST needs a reason that says why it only reads")
		}
	}
	if !rt.named && r.GetReason() != "" {
		return nil, fmt.Errorf("a reason belongs on a POST only")
	}
	if rt.method == "GET" && r.GetRequestBody() != "" {
		return nil, fmt.Errorf("a GET has no request_body")
	}
	if !strings.HasPrefix(rt.path, "/") || strings.ContainsAny(rt.path, "?#\\") || strings.Contains(rt.path, "//") ||
		slices.Contains(strings.Split(rt.path, "/"), "..") || slices.Contains(strings.Split(rt.path, "/"), ".") {
		return nil, fmt.Errorf("path must start with / and hold no query, fragment or dot segments")
	}
	if r.GetItems() != "" {
		p, err := parsePath(r.GetItems())
		if err != nil {
			return nil, err
		}
		rt.items = p
	}
	placeholders := map[string]bool{}
	for _, m := range placeholder.FindAllStringSubmatch(rt.path, -1) {
		if !termName.MatchString(m[1]) {
			return nil, fmt.Errorf("parameter {%s} must be lowercase letters, digits and _", clip(m[1]))
		}
		placeholders[m[1]] = true
	}
	seen := map[string]bool{}
	for _, p := range r.GetParams() {
		if seen[p.GetName()] || !placeholders[p.GetName()] {
			return nil, fmt.Errorf("param %q is repeated or not in the path", clip(p.GetName()))
		}
		seen[p.GetName()] = true
		pm := param{name: p.GetName(), value: p.GetValue(), config: p.GetConfig()}
		set := 0
		for _, s := range []string{p.GetValue(), p.GetConfig(), p.GetFromKind()} {
			if s != "" {
				set++
			}
		}
		if set != 1 {
			return nil, fmt.Errorf("param %s needs exactly one of value, config and from_kind", p.GetName())
		}
		if p.GetConfig() != "" && !termName.MatchString(p.GetConfig()) {
			return nil, fmt.Errorf("param %s: config key %q must be lowercase letters, digits and _", p.GetName(), clip(p.GetConfig()))
		}
		if from := p.GetFromKind(); from != "" {
			src := mp.byName[from]
			if src == nil || indexOf(mp.kinds, src) >= index {
				return nil, fmt.Errorf("param %s: from_kind %q must be a kind listed before this one", p.GetName(), clip(from))
			}
			fp, err := parsePath(p.GetField())
			if err != nil || fp.many() {
				return nil, fmt.Errorf("param %s: field must be a path with no []", p.GetName())
			}
			if rt.listParam >= 0 {
				return nil, fmt.Errorf("a route may take values from one kind only")
			}
			pm.from, pm.field, rt.listParam = src, fp, len(rt.params)
			src.read = append(src.read, fp)
			src.provides = append(src.provides, fp)
		}
		rt.params = append(rt.params, pm)
	}
	for name := range placeholders {
		if !seen[name] {
			return nil, fmt.Errorf("path parameter {%s} has no param", name)
		}
	}
	if err := checkPaging(rt); err != nil {
		return nil, err
	}
	return rt, nil
}

func checkPaging(rt *route) error {
	pg := rt.paging
	switch pg.GetStyle() {
	case configv1alpha1.PagingStyle_PAGING_STYLE_TOKEN, configv1alpha1.PagingStyle_PAGING_STYLE_NEXT_URL:
		p, err := parsePath(pg.GetNext())
		if err != nil || p.many() {
			return fmt.Errorf("paging.next must be a response field path with no []")
		}
		rt.next = p
		if pg.GetStyle() == configv1alpha1.PagingStyle_PAGING_STYLE_TOKEN && !validQueryName(pg.GetParam()) {
			return fmt.Errorf("paging.param must name the query parameter that carries the token")
		}
	}
	if pg.GetSize() > 0 && !validQueryName(pg.GetSizeParam()) {
		return fmt.Errorf("paging.size needs paging.size_param")
	}
	if pg.GetSizeParam() != "" && !validQueryName(pg.GetSizeParam()) {
		return fmt.Errorf("paging.size_param is not a query parameter name")
	}
	return nil
}

var queryName = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9_.\-\[\]]*$`)

func validQueryName(s string) bool { return queryName.MatchString(s) }

func indexOf(ks []*kind, k *kind) int { return slices.Index(ks, k) }

func (c *compiler) key(kd *kind, k *configv1alpha1.KeyRule) error {
	if !termName.MatchString(k.GetKeyType()) {
		return fmt.Errorf("key.key_type %q must be lowercase letters, digits and _", clip(k.GetKeyType()))
	}
	if len(k.GetParts()) == 0 {
		return fmt.Errorf("key.parts is empty")
	}
	kd.keyType = k.GetKeyType()
	for _, p := range k.GetParts() {
		kp := keyPart{config: p.GetConfig(), value: p.GetValue()}
		set := 0
		for _, s := range []string{p.GetField(), p.GetConfig(), p.GetValue()} {
			if s != "" {
				set++
			}
		}
		if set != 1 {
			return fmt.Errorf("a key part needs exactly one of field, config and value")
		}
		if p.GetField() != "" {
			fp, err := parsePath(p.GetField())
			if err != nil || fp.many() {
				return fmt.Errorf("key part field must be a path with no []")
			}
			kp.field = fp
			kd.read = append(kd.read, fp)
		}
		kd.key = append(kd.key, kp)
	}
	return nil
}

// claim records the shape of a term name and refuses a second, different one.
func (c *compiler) claim(name, shape string) error {
	if old, ok := c.shapes[name]; ok && old != shape {
		return fmt.Errorf("term %s is used with two shapes (%s and %s); a name has one shape", name, old, shape)
	}
	c.shapes[name] = shape
	return nil
}

func (c *compiler) field(mp *mapping, kd *kind, f *configv1alpha1.Field) (*field, error) {
	fl := &field{reason: f.GetReason(), vtype: f.GetType(), card: f.GetCardinality(), policy: f.GetConflict()}
	if f.GetPath() != "" {
		p, err := parsePath(f.GetPath())
		if err != nil {
			return nil, err
		}
		fl.path = p
		kd.read = append(kd.read, p)
	}
	fl.name = f.GetName()
	if fl.name == "" {
		if fl.path == nil {
			return nil, fmt.Errorf("a field with no path needs a name")
		}
		fl.name = defaultName(fl.path)
	}
	if !termName.MatchString(fl.name) {
		return nil, fmt.Errorf("name %q must be lowercase letters, digits and _", clip(fl.name))
	}
	if fl.vtype == modelv1alpha1.ValueType_VALUE_TYPE_UNSPECIFIED {
		fl.vtype = modelv1alpha1.ValueType_VALUE_TYPE_STRING
	}
	many := fl.path.many()
	switch {
	case fl.card == modelv1alpha1.Cardinality_CARDINALITY_UNSPECIFIED && many:
		fl.card = modelv1alpha1.Cardinality_CARDINALITY_MANY
	case fl.card == modelv1alpha1.Cardinality_CARDINALITY_UNSPECIFIED:
		fl.card = modelv1alpha1.Cardinality_CARDINALITY_ONE
	case fl.card == modelv1alpha1.Cardinality_CARDINALITY_ONE && many:
		return nil, fmt.Errorf("a path with [] reads a list, so its cardinality is many")
	}
	if fl.policy == modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_UNSPECIFIED {
		fl.policy = modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_ONE
		if fl.card == modelv1alpha1.Cardinality_CARDINALITY_MANY {
			fl.policy = modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_SET
		}
	}
	fl.full = vocab.Full(mp.ns, fl.name)
	if kd.attrs[fl.full] != nil {
		return nil, fmt.Errorf("attribute %s is listed twice", fl.name)
	}
	if err := c.claim(fl.name, fmt.Sprintf("attribute %s %s %s", fl.vtype, fl.card, fl.policy)); err != nil {
		return nil, err
	}
	kd.attrs[fl.full] = fl
	return fl, nil
}

// defaultName joins a path's keys: metadata.labels.team is metadata_labels_team.
func defaultName(p fieldPath) string {
	var b strings.Builder
	for i, k := range p.keys() {
		if i > 0 {
			b.WriteByte('_')
		}
		for _, r := range strings.ToLower(k) {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
				b.WriteRune(r)
			} else {
				b.WriteByte('_')
			}
		}
	}
	return b.String()
}

func (c *compiler) ref(mp *mapping, kd *kind, r *configv1alpha1.Reference) (*ref, error) {
	if !termName.MatchString(r.GetName()) {
		return nil, fmt.Errorf("name must be lowercase letters, digits and _")
	}
	target := mp.byName[r.GetTargetKind()]
	if target == nil {
		return nil, fmt.Errorf("target_kind %q is not a kind of this mapping", clip(r.GetTargetKind()))
	}
	rf := &ref{
		name: r.GetName(), full: vocab.Full(mp.ns, r.GetName()), target: target,
		embedded: r.GetStyle() != configv1alpha1.ReferenceStyle_REFERENCE_STYLE_GUESSED,
		card:     r.GetCardinality(), policy: r.GetConflict(), qualifiers: map[string]bool{},
	}
	if rf.card == modelv1alpha1.Cardinality_CARDINALITY_UNSPECIFIED {
		rf.card = modelv1alpha1.Cardinality_CARDINALITY_MANY
	}
	if rf.policy == modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_UNSPECIFIED {
		rf.policy = modelv1alpha1.ConflictPolicy_CONFLICT_POLICY_SET
	}
	for _, q := range r.GetQualifiers() {
		if !termName.MatchString(q) {
			return nil, fmt.Errorf("qualifier %q must be lowercase letters, digits and _", clip(q))
		}
		rf.qualifiers[q] = true
	}
	if r.GetField() != "" {
		p, err := parsePath(r.GetField())
		if err != nil || p.many() {
			return nil, fmt.Errorf("field must be a path with no []")
		}
		rf.field = p
		kd.read = append(kd.read, p)
		if !rf.embedded && (len(target.key) != 1 || target.key[0].field == nil) {
			return nil, fmt.Errorf("a guessed reference needs a target kind whose key is one field")
		}
	}
	if kd.rels[rf.full] != nil {
		return nil, fmt.Errorf("relation %s is listed twice", rf.name)
	}
	if err := c.claim(rf.name, fmt.Sprintf("relation %s %s", rf.card, rf.policy)); err != nil {
		return nil, err
	}
	kd.rels[rf.full] = rf
	return rf, nil
}
