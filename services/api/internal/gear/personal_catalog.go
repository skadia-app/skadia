package gear

import (
	"encoding/json"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// PersonalCatalog is the complete personal layer of one account's catalog.
// Each journal revision stores its own value. Omitting an entry removes it
// from that revision as long as no remaining entry references it.
type PersonalCatalog struct {
	GearTypes          []GearType                   `json:"gearTypes,omitempty"`
	ComponentTypes     []ComponentType              `json:"componentTypes,omitempty"`
	Templates          []WorkshopTemplate           `json:"templates,omitempty"`
	Attributes         []Attribute                  `json:"attributes,omitempty"`
	OptionSets         []OptionSet                  `json:"optionSets,omitempty"`
	OptionValues       map[string][]OptionValue     `json:"optionValues,omitempty"`
	GearOverrides      map[string]GearOverride      `json:"gearOverrides,omitempty"`
	ComponentOverrides map[string]ComponentOverride `json:"componentOverrides,omitempty"`
}

// VisitTasks visits every list of suggested tasks in the catalog.
func (c PersonalCatalog) VisitTasks(visit func([]catalog.TaskDefault)) {
	for _, t := range c.ComponentTypes {
		if t.Workshop != nil {
			visit(t.Workshop.Tasks)
		}
	}
	for _, o := range c.ComponentOverrides {
		if o.Workshop != nil {
			visit(o.Workshop.Tasks)
		}
	}
	for _, t := range c.Templates {
		t.VisitTasks(visit)
	}
}

type GearOverride struct {
	AttributeKeys     []string       `json:"attributeKeys,omitempty"`
	AttributeDefaults map[string]any `json:"attributeDefaults,omitempty"`
	Slots             []GearTypeSlot `json:"slots,omitempty"`
}

type ComponentOverride struct {
	AttributeKeys     []string       `json:"attributeKeys,omitempty"`
	AttributeDefaults map[string]any `json:"attributeDefaults,omitempty"`
	Workshop          *PartDefaults  `json:"workshop,omitempty"`
}

// AccountCatalog is the effective schema plus personal attribute defaults.
// Treat it and the source schema as immutable.
type AccountCatalog struct {
	GearSchema
	GearAttributeDefaults      map[string]map[string]any `json:"gearAttributeDefaults,omitempty"`
	ComponentAttributeDefaults map[string]map[string]any `json:"componentAttributeDefaults,omitempty"`
	registry                   catalog.Registry
}

// NewAccountCatalog returns the view of an account without a personal catalog.
// It indexes the schema once for all later lookups.
func NewAccountCatalog(base GearSchema) AccountCatalog {
	return AccountCatalog{GearSchema: base, registry: base.WorkshopCatalog()}
}

// WorkshopCatalog returns the validated catalog for this revision.
func (s AccountCatalog) WorkshopCatalog() catalog.Registry {
	if s.registry.GearTypes == nil {
		return s.GearSchema.WorkshopCatalog()
	}
	return s.registry
}

// With returns a view with changed definitions. The function may extend or
// replace the lists of the schema, but not the entries' own lists in place.
func (s AccountCatalog) With(change func(*GearSchema)) AccountCatalog {
	s.Templates = slices.Clone(s.Templates)
	s.OptionSets = slices.Clone(s.OptionSets)
	s.Attributes = slices.Clone(s.Attributes)
	s.GearTypes = slices.Clone(s.GearTypes)
	s.ComponentTypes = slices.Clone(s.ComponentTypes)
	change(&s.GearSchema)
	s.registry = s.GearSchema.WorkshopCatalog()
	return s
}

// AcceptsValue reports whether a value fits the definition of its field. An
// unknown field accepts any value.
func (s AccountCatalog) AcceptsValue(key string, value any) bool {
	i := slices.IndexFunc(s.Attributes, func(a Attribute) bool { return a.Key == key })
	return i < 0 || s.validateAttributeValue(s.Attributes[i], value) == nil
}

var personalKeyPattern = regexp.MustCompile(`^personal\.[a-z0-9][a-z0-9_-]*(\.[a-z0-9][a-z0-9_-]*)*$`)

func checkPersonalKey(kind, key string, exists bool) error {
	if !personalKeyPattern.MatchString(key) {
		return fmt.Errorf("%s %q requires a personal key", kind, key)
	}
	if exists {
		return fmt.Errorf("%s key %q already exists", kind, key)
	}
	return nil
}

// MergePersonalCatalog builds a complete account view. Validation rejects
// conflicts before the caller can publish a journal revision.
func MergePersonalCatalog(base GearSchema, personal PersonalCatalog) (AccountCatalog, error) {
	own, err := cloneCatalogValue(personal)
	if err != nil {
		return AccountCatalog{}, err
	}
	s := AccountCatalog{
		GearSchema:                 base,
		GearAttributeDefaults:      make(map[string]map[string]any),
		ComponentAttributeDefaults: make(map[string]map[string]any),
	}
	if err := s.mergePersonal(own); err != nil {
		return AccountCatalog{}, fmt.Errorf("personal catalog: %w", err)
	}
	return s, nil
}

func (s *AccountCatalog) mergePersonal(p PersonalCatalog) error {
	if err := s.mergeFields(p); err != nil {
		return err
	}
	if err := s.mergeTypes(p); err != nil {
		return err
	}
	templateKeys := map[string]bool{}
	for _, t := range s.Templates {
		templateKeys[t.Key] = true
	}
	s.Templates = slices.Clone(s.Templates)
	for _, t := range p.Templates {
		if err := checkPersonalKey("template", t.Key, templateKeys[t.Key]); err != nil {
			return err
		}
		templateKeys[t.Key] = true
		s.Templates = append(s.Templates, t)
	}

	r := s.WorkshopCatalog()
	if err := s.validatePersonalVisibility(r, p.Attributes); err != nil {
		return err
	}
	for _, key := range slices.Sorted(maps.Keys(r.GearTypes)) {
		if err := s.validateDefaults(r.GearTypes, key, s.GearAttributeDefaults[key]); err != nil {
			return err
		}
	}
	for _, key := range slices.Sorted(maps.Keys(r.ComponentTypes)) {
		if err := s.validateDefaults(r.ComponentTypes, key, s.ComponentAttributeDefaults[key]); err != nil {
			return err
		}
	}
	if err := r.Validate(); err != nil {
		return err
	}
	for _, t := range p.Templates {
		for _, slot := range t.Slots {
			if err := s.validateDefaults(r.ComponentTypes, slot.ComponentType, slot.AttributeDefaults); err != nil {
				return fmt.Errorf("template %q slot %q: %w", t.Key, slot.Key, err)
			}
		}
	}
	s.registry = r
	return nil
}

func (s *AccountCatalog) mergeFields(p PersonalCatalog) error {
	s.OptionSets = slices.Clone(s.OptionSets)
	s.Attributes = slices.Clone(s.Attributes)
	allAttrKeys := systemAttrKeys(s.GearSchema)
	setIndex := make(map[string]int, len(s.OptionSets))
	for i, set := range s.OptionSets {
		setIndex[set.Key] = i
	}
	for _, set := range p.OptionSets {
		_, exists := setIndex[set.Key]
		if err := checkPersonalKey("option set", set.Key, exists); err != nil {
			return err
		}
		setIndex[set.Key] = len(s.OptionSets)
		s.OptionSets = append(s.OptionSets, OptionSet{Key: set.Key})
		if err := addPersonalOptions(&s.OptionSets[len(s.OptionSets)-1], set.Options); err != nil {
			return err
		}
	}
	for _, key := range slices.Sorted(maps.Keys(p.OptionValues)) {
		i, ok := setIndex[key]
		if !ok {
			return fmt.Errorf("unknown option set %q", key)
		}
		if err := addPersonalOptions(&s.OptionSets[i], p.OptionValues[key]); err != nil {
			return err
		}
	}
	for _, a := range p.Attributes {
		_, exists := allAttrKeys[a.Key]
		if err := checkPersonalKey("attribute", a.Key, exists); err != nil {
			return err
		}
		if err := s.validatePersonalField(a, 0); err != nil {
			return err
		}
		collectAttrKeys(a, allAttrKeys)
		s.Attributes = append(s.Attributes, a)
	}
	return nil
}

func addPersonalOptions(set *OptionSet, options []OptionValue) error {
	set.Options = slices.Clone(set.Options)
	for _, value := range options {
		if err := checkPersonalKey("option", value.Key, hasOptionValue(*set, value.Key)); err != nil {
			return fmt.Errorf("option set %q: %w", set.Key, err)
		}
		if !validPersonalLabel(value.LabelDE, value.Labels) {
			return fmt.Errorf("option %q requires a label", value.Key)
		}
		set.Options = append(set.Options, value)
	}
	return nil
}

func validPersonalLabel(de string, labels LocalizedString) bool {
	if strings.TrimSpace(de) == "" && len(labels) == 0 {
		return false
	}
	for lang, label := range labels {
		if strings.TrimSpace(lang) == "" || strings.TrimSpace(label) == "" {
			return false
		}
	}
	return true
}

func cloneCatalogValue[T any](value T) (T, error) {
	var result T
	data, err := json.Marshal(value)
	if err != nil {
		return result, err
	}
	err = json.Unmarshal(data, &result)
	return result, err
}
