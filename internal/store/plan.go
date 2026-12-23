package store

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
)

// StoredTool is what PlanCatalog compares a listed tool with: the entry
// as the catalog stores it.
type StoredTool struct {
	// ContentHash is the entry's content hash, which alone decides
	// re-embedding.
	ContentHash []byte
	// DefinitionHash is the hash of Definition as the row stores it. It is
	// nil for a row from before the column, which SeedToolVersions has not
	// backfilled; PlanCatalog then hashes Definition itself.
	DefinitionHash []byte
	// Definition is the entry's definition, its exact stored bytes.
	Definition json.RawMessage
}

// CatalogPlan is what a successful sync writes to make a connector's stored
// catalog its new tool list. Every list is sorted by name.
type CatalogPlan struct {
	// Insert is the tools not stored yet.
	Insert []Tool
	// Update is the changed tools whose content hash changed: their
	// embedded text did, so their embedding is stale and must be cleared.
	Update []Tool
	// Touch is the listed tools that are stored with the same content
	// hash, whether their definition changed or not. Their definition and
	// its hash are rewritten, since a change of definition alone keeps the
	// embedded text (outputSchema, required, annotations), and call_tool
	// validates against the definition; their embedding is kept.
	Touch []Tool
	// Delete is the stored tool names not in the new list.
	Delete []string
	// Diff is what executing the plan changes, for ApplySync to return.
	// Its previous classes are empty here: only the definition history
	// knows them, so ApplySync fills them with TakePreviousClasses.
	Diff CatalogDiff
}

// CatalogDiff is what one committed sync changed in a connector's catalog,
// all that an event needs, so that none of it is read back after the sync.
type CatalogDiff struct {
	Connector string
	Added     []ToolChange // sorted by name
	Changed   []ToolChange // sorted by name
	Removed   []ToolChange // sorted by name
}

// ToolChange is one tool a sync added, changed, or removed. On Added
// only the current fields are set; on Removed only the previous ones.
type ToolChange struct {
	Name                   string
	Class                  ToolClass
	DefinitionHash         []byte
	PreviousClass          ToolClass
	PreviousDefinitionHash []byte
	// Changed is what differed, for a change: zero or more of the
	// Change constants, in a fixed order. Empty for an addition and a
	// removal.
	Changed []string
}

// What a change of definition differed in. ChangeOther covers a field
// outside the named ones, and bytes that differ while none of them does.
const (
	ChangeTitle        = "title"
	ChangeDescription  = "description"
	ChangeInputSchema  = "input_schema"
	ChangeRequired     = "required"
	ChangeAnnotations  = "annotations"
	ChangeOutputSchema = "output_schema"
	ChangeOther        = "other"
)

// TakePreviousClasses sets the previous class of each Changed and Removed
// entry from classes, which is the definition history's class by definition
// hash as a byte string. A hash no version holds leaves the class empty,
// as a definition replaced before the history existed does.
func (d *CatalogDiff) TakePreviousClasses(classes map[string]ToolClass) {
	for _, changes := range [][]ToolChange{d.Changed, d.Removed} {
		for i := range changes {
			changes[i].PreviousClass = classes[string(changes[i].PreviousDefinitionHash)]
		}
	}
}

// PlanCatalog plans the write that makes tools connector's complete catalog,
// given existing, the connector's stored catalog by tool name, and classifies
// every listed tool against it by the definition (ADR 0027): a tool is added
// when it isn't stored, changed when either its content hash or its
// definition hash differs, and removed when it is stored and not listed.
// Every driver's ApplySync executes the plan, so they agree on what changed.
//
// It rejects a list it cannot store: a definition NewTool cannot parse
// (the parsed fields are derived from it on every read), a tool whose Name
// is not its definition's name, a tool whose Class is not one of the three
// (the store keeps the class with each version and cannot class a tool
// itself), or two tools with one name.
func PlanCatalog(connector string, existing map[string]StoredTool, tools []Tool) (CatalogPlan, error) {
	seen := make(map[string]bool, len(tools))

	for _, t := range tools {
		parsed, err := NewTool(connector, t.Definition, t.ContentHash)

		if err != nil {
			return CatalogPlan{}, fmt.Errorf("tool %q: %w", t.Name, err)
		}

		if parsed.Name != t.Name {
			return CatalogPlan{}, fmt.Errorf("tool %q: definition name is %q", t.Name, parsed.Name)
		}

		if !t.Class.Valid() {
			return CatalogPlan{}, fmt.Errorf("tool %q: class %q is not a tool class", t.Name, t.Class)
		}

		if seen[t.Name] {
			return CatalogPlan{}, fmt.Errorf("duplicate tool %q", t.Name)
		}

		seen[t.Name] = true
	}

	sorted := append([]Tool(nil), tools...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })

	p := CatalogPlan{Diff: CatalogDiff{Connector: connector}}

	for _, t := range sorted {
		old, ok := existing[t.Name]

		if !ok {
			p.Insert = append(p.Insert, t)
			p.Diff.Added = append(p.Diff.Added, ToolChange{Name: t.Name, Class: t.Class, DefinitionHash: DefinitionHash(t.Definition)})

			continue
		}

		previous, hash := storedHash(old), DefinitionHash(t.Definition)

		switch {
		case !bytes.Equal(old.ContentHash, t.ContentHash):
			p.Update = append(p.Update, t)
			p.Diff.Changed = append(p.Diff.Changed, changeOf(old, t, previous, hash))
		case !bytes.Equal(previous, hash):
			p.Touch = append(p.Touch, t)
			p.Diff.Changed = append(p.Diff.Changed, changeOf(old, t, previous, hash))
		default:
			p.Touch = append(p.Touch, t)
		}
	}

	for name, old := range existing {
		if !seen[name] {
			p.Delete = append(p.Delete, name)
			p.Diff.Removed = append(p.Diff.Removed, ToolChange{Name: name, PreviousDefinitionHash: storedHash(old)})
		}
	}

	sort.Strings(p.Delete)
	sort.Slice(p.Diff.Removed, func(i, j int) bool { return p.Diff.Removed[i].Name < p.Diff.Removed[j].Name })

	return p, nil
}

// storedHash is the definition hash of a stored entry: the one its row
// stores, or, for a row from before the column, the hash of its bytes.
func storedHash(old StoredTool) []byte {
	if len(old.DefinitionHash) == 0 {
		return DefinitionHash(old.Definition)
	}

	return old.DefinitionHash
}

// changeOf is the diff entry for stored tool old, of definition hash
// previous, being replaced by t, of definition hash hash.
func changeOf(old StoredTool, t Tool, previous, hash []byte) ToolChange {
	return ToolChange{
		Name:                   t.Name,
		Class:                  t.Class,
		DefinitionHash:         hash,
		PreviousDefinitionHash: previous,
		Changed:                changedFields(old.Definition, t.Definition),
	}
}

// changedFields says what differs between the previous and the new
// definition of one tool, read as JSON rather than as bytes: the order of
// an object's keys and the spacing between its tokens count for nothing,
// and an absent field reads as a null one. The fields are reported in the
// order of the Change constants. other stands for a field outside the named
// ones, and for bytes that differ while none of the named fields does.
func changedFields(previous, next json.RawMessage) []string {
	var oldFields, newFields map[string]json.RawMessage

	if json.Unmarshal(previous, &oldFields) != nil || json.Unmarshal(next, &newFields) != nil {
		if bytes.Equal(previous, next) {
			return nil
		}

		return []string{ChangeOther}
	}

	same := func(name string) bool { return equalJSON(oldFields[name], newFields[name]) }

	var changed []string
	// note adds change when a field differs, so the list grows in the
	// order the fields are checked.
	note := func(differs bool, change string) {
		if differs {
			changed = append(changed, change)
		}
	}

	oldSchema, oldRequired := splitRequired(oldFields["inputSchema"])
	newSchema, newRequired := splitRequired(newFields["inputSchema"])

	note(!same("title"), ChangeTitle)
	note(!same("description"), ChangeDescription)
	note(!reflect.DeepEqual(oldSchema, newSchema), ChangeInputSchema)
	note(!reflect.DeepEqual(oldRequired, newRequired), ChangeRequired)
	note(!same("annotations"), ChangeAnnotations)
	note(!same("outputSchema"), ChangeOutputSchema)

	if otherDiffers(oldFields, newFields, same) || (len(changed) == 0 && !bytes.Equal(previous, next)) {
		changed = append(changed, ChangeOther)
	}

	return changed
}

// otherDiffers reports whether a top-level field outside the named ones
// differs between the two definitions.
func otherDiffers(oldFields, newFields map[string]json.RawMessage, same func(string) bool) bool {
	for key := range oldFields {
		if !namedField(key) && !same(key) {
			return true
		}
	}

	for key := range newFields {
		if !namedField(key) {
			if _, ok := oldFields[key]; !ok {
				return true
			}
		}
	}

	return false
}

// namedField reports whether key is one of the fields a change names.
func namedField(key string) bool {
	switch key {
	case "title", "description", "inputSchema", "annotations", "outputSchema":
		return true
	default:
		return false
	}
}

// splitRequired is an inputSchema in the two parts a change in it is
// reported as: the schema without its required list, and that list. Each is
// a decoded JSON value. A schema that is absent or is not a JSON object
// has no list to split off and is compared whole as the schema.
func splitRequired(raw json.RawMessage) (schema, required any) {
	value, _ := decodeJSON(raw)

	if object, ok := value.(map[string]any); ok {
		required = object["required"]
		delete(object, "required")

		return object, required
	}

	return value, nil
}

// equalJSON reports whether two field values are the same JSON: the same
// decoded value, an absent field being a null one. A value that does not
// decode is the same as nothing, itself included, so it reads as changed.
func equalJSON(a, b json.RawMessage) bool {
	x, okA := decodeJSON(a)
	y, okB := decodeJSON(b)

	return okA && okB && reflect.DeepEqual(x, y)
}

// decodeJSON is raw as a decoded JSON value; an absent field decodes as
// null.
func decodeJSON(raw json.RawMessage) (any, bool) {
	if len(raw) == 0 {
		return nil, true
	}

	var v any

	// Schema limits can differ by less than float64 can represent.
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber()

	if err := dec.Decode(&v); err != nil {
		return nil, false
	}

	return v, true
}
