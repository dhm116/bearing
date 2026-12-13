package vocab

import (
	"errors"
	"fmt"

	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
)

// maxModuleTerms bounds an adapter module, as maxOperatorTerms does the
// operator's.
const maxModuleTerms = 5000

// Check refuses a module an adapter sent that cannot be stored as it is: a
// namespace that is not a reverse domain, or is the core's or ends in core
// (it would define core terms); no version; and a term with a malformed or
// repeated name, or a shape its type does not take. Domain and range names
// are left to the registry, which knows the kinds.
func (m Module) Check() error {
	switch {
	case !ValidNamespace(m.Namespace):
		return fmt.Errorf("namespace %q must be a reverse domain such as io.k8s", clip(m.Namespace))
	case m.Namespace == CoreNamespace || CoreLast(m.Namespace):
		return fmt.Errorf("namespace %s: a module may not define core terms, and a namespace ending in core is reserved for %s", m.Namespace, CoreNamespace)
	case m.Version == "" || len(m.Version) > 64:
		return errors.New("version is required, at most 64 bytes")
	case len(m.Terms) > maxModuleTerms:
		return fmt.Errorf("more than %d terms", maxModuleTerms)
	}
	seen := map[string]bool{}
	for _, t := range m.Terms {
		if seen[t.Name] {
			return fmt.Errorf("term %s: defined twice", clip(t.Name))
		}
		seen[t.Name] = true
		if err := t.check(); err != nil {
			return fmt.Errorf("term %s: %w", clip(t.Name), err)
		}
	}
	return nil
}

func (t Term) check() error {
	const (
		kind      = modelv1alpha1.TermType_TERM_TYPE_KIND
		relation  = modelv1alpha1.TermType_TERM_TYPE_RELATION
		attribute = modelv1alpha1.TermType_TERM_TYPE_ATTRIBUTE
	)
	switch t.Type {
	case kind:
		if !kindName.MatchString(t.Name) {
			return errors.New("a kind is named with a capital letter, then letters and digits")
		}
		if t.ValueType != 0 || t.Cardinality != 0 || t.Conflict != 0 || len(t.Domain) > 0 || len(t.Range) > 0 {
			return errors.New("a kind has no type, cardinality, conflict, domain or range")
		}
		return nil
	case relation, attribute:
	default:
		return errors.New("type must be a kind, a relation or an attribute")
	}
	switch {
	case !predName.MatchString(t.Name):
		return errors.New("an attribute or relation is named with lower-case letters, digits and _")
	case t.Cardinality == 0 || t.Conflict == 0:
		return errors.New("an attribute or relation needs a cardinality and a conflict policy")
	case (t.Type == attribute) != (t.ValueType != 0):
		return errors.New("an attribute needs a value type, and a relation has none")
	case t.Type == attribute && len(t.Range) > 0:
		return errors.New("an attribute has no range")
	}
	return nil
}
