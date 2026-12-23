package vocab

import (
	"errors"
	"fmt"

	modelv1alpha1 "bearing.example/gen/go/bearing/model/v1alpha1"
)

// Bounds on an adapter module, as on the operator's, so a mistaken or hostile
// Describe cannot exhaust memory or flood a log.
const (
	// MaxModuleTerms bounds a module's terms, and an adapter's suggestions.
	MaxModuleTerms   = 5000
	maxNamespace     = 253 // a DNS name's length
	maxTermName      = 64
	maxDomainEntries = 64
)

// SelfReported is the check an adapter module's source records: none ran,
// so the repo and commit are only what the adapter says.
const SelfReported = "self-reported"

// Check refuses a module an adapter sent that cannot be stored as it is: a
// source of the wrong shape (as an operator pin's, without its file); a
// namespace that is not a reverse domain, or is the core's or ends in core
// (it would define core terms); no version; and a term with a malformed or
// repeated name, or a shape its type does not take. Domain and range names
// are left to the registry, which knows the kinds.
func (m Module) Check() error {
	switch {
	case len(m.Namespace) > maxNamespace || !ValidNamespace(m.Namespace):
		return fmt.Errorf("namespace %q must be a reverse domain such as io.k8s", clip(m.Namespace))
	case m.Namespace == CoreNamespace || CoreLast(m.Namespace):
		return fmt.Errorf("namespace %s: a module may not define core terms, and a namespace ending in core is reserved for %s", clip(m.Namespace), CoreNamespace)
	case m.Version == "" || len(m.Version) > 64:
		return errors.New("version is required, at most 64 bytes")
	case len(m.Terms) > MaxModuleTerms:
		return fmt.Errorf("more than %d terms", MaxModuleTerms)
	}
	if m.Source.Repo != "" || m.Source.Path != "" || m.Source.Commit != "" || m.Source.SHA256 != "" {
		if err := checkOrigin(m.Source.Repo, m.Source.Path, m.Source.Commit, m.Source.SHA256); err != nil {
			return fmt.Errorf("source: %w", err)
		}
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
	switch {
	case len(t.Name) > maxTermName:
		return fmt.Errorf("a name is at most %d bytes", maxTermName)
	case len(t.Domain) > maxDomainEntries || len(t.Range) > maxDomainEntries:
		return fmt.Errorf("a domain or range lists at most %d kinds", maxDomainEntries)
	}
	const (
		kind      = modelv1alpha1.TermType_TERM_TYPE_KIND
		relation  = modelv1alpha1.TermType_TERM_TYPE_RELATION
		attribute = modelv1alpha1.TermType_TERM_TYPE_ATTRIBUTE
	)
	if t.Identity {
		return errors.New("only the core and operator modules set identity")
	}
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
