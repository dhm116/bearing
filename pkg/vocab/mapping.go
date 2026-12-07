package vocab

// MappingPredicate is how a mapping relates its subject to its object: the
// SKOS names, plus derives for a rule (ADR 13).
type MappingPredicate string

// The mapping predicates.
const (
	Broader    MappingPredicate = "broader"
	ExactMatch MappingPredicate = "exact_match"
	CloseMatch MappingPredicate = "close_match"
	Derives    MappingPredicate = "derives"
)

// Mapping is one version of a mapping or derives rule. Subject and Object
// are stored names; a derives rule's Subject is the kind it reads and its
// Object the relation it makes. Editing a mapping is a new version: an id and
// version name one body for good.
type Mapping struct {
	ID        string
	Version   int
	Subject   string
	Predicate MappingPredicate
	Object    string
	// Rule is a derives rule's body; nil for the other predicates.
	Rule          *Rule
	Author        string
	Justification string
	// Proposed marks a suggestion that waits for a person's decision; the
	// settings' mappings are asserted.
	Proposed bool
}

// SettingsAuthor is the Author of the mappings the operator's settings hold,
// and of the broader rows kinds' extends become. Only editing the settings
// changes them: a person's decision is refused.
const SettingsAuthor = "settings"

// Rule is what a derives rule makes from an observation of its subject: a
// relation to the record of TargetKind whose key Key renders.
type Rule struct {
	// TargetKind is a stored kind name.
	TargetKind string
	// Key is a Go template over the observation's fields.
	Key string
	// Guess marks a rule that guesses: its facts are only proposed (ADR 2).
	Guess bool
}
