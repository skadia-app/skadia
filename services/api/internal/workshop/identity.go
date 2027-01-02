package workshop

import (
	"cmp"
	"encoding/json"
	"fmt"
	"math"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/skadia-app/skadia/services/api/internal/gear"
	"github.com/skadia-app/skadia/services/api/internal/gear/catalog"
)

// Review states of recorded equipment and parts. A proposal waits for a
// decision, a rejected one stays for reference, and a converted record
// lives on as the part or merged item its history names.
const (
	ReviewNone      = "none"
	ReviewConfirmed = "confirmed"
	ReviewPending   = "pending_review"
	ReviewRejected  = "rejected"
	ReviewConverted = "converted"
)

// Confirmed reports whether an item belongs to the account's equipment and
// can be the target of a change. Proposals, rejected and converted records
// cannot.
func Confirmed(review string) bool { return review == ReviewNone || review == ReviewConfirmed }

// ConfirmedSQL is Confirmed and ProposedSQL the condition for a pending or
// rejected proposal, for the review_status column of gear and
// gear_components. A converted record is neither; NotConvertedSQL is the
// condition for everything else.
const (
	ConfirmedSQL    = `review_status IN ('none','confirmed')`
	ProposedSQL     = `review_status IN ('pending_review','rejected')`
	NotConvertedSQL = `review_status<>'converted'`
)

// ProposalStatusSQL is the review_status of a proposal and NULL for all other
// records. An alias names their table in a join.
func ProposalStatusSQL(alias string) string {
	if alias != "" {
		alias += "."
	}
	return "CASE WHEN " + alias + ProposedSQL + " THEN " + alias + "review_status END"
}

// IdentityInput carries only user-entered metadata. References, opening
// balances, purchases and changes of location are separate journal facts.
type IdentityInput struct {
	Name                      string                      `json:"name"`
	TypeKey                   string                      `json:"typeKey"`
	Condition                 string                      `json:"condition,omitempty"`
	Scope                     string                      `json:"scope,omitempty"`
	TemplateKey               string                      `json:"templateKey,omitempty"`
	PresetGearTypeKey         string                      `json:"presetGearTypeKey,omitempty"`
	SubType                   string                      `json:"subType,omitempty"`
	Brand                     string                      `json:"brand,omitempty"`
	Model                     string                      `json:"model,omitempty"`
	PurchasedAt               string                      `json:"purchasedAt,omitempty"`
	Notes                     string                      `json:"notes,omitempty"`
	SerialNumber              string                      `json:"serialNumber,omitempty"`
	WeightG                   *int                        `json:"weightG,omitempty"`
	ApplicableSportPredicates []gear.GearDefaultPredicate `json:"applicableSportPredicates,omitzero"`
	Modifiers                 map[string]any              `json:"modifiers,omitempty"`
	Attributes                map[string]any              `json:"attributes,omitempty"`
	FreeFields                []FreeField                 `json:"freeFields,omitempty"`
	PreferredUnits            map[string]string           `json:"preferredUnits,omitempty"`
	Links                     []Link                      `json:"links,omitempty"`
	ApproveProposal           bool                        `json:"approveProposal,omitempty"`
}

// Link points to a web page about the item, such as where it was bought.
type Link struct {
	URL   string `json:"url"`
	Label string `json:"label,omitempty"`
}

const (
	maxIdentityLinks = 10
	maxLinkURL       = 2048
	maxLinkLabel     = 80
)

// validateLinks accepts up to ten absolute http(s) links with trimmed
// values.
func validateLinks(links []Link) error {
	if len(links) > maxIdentityLinks {
		return fmt.Errorf("too many links")
	}
	for _, l := range links {
		u, err := url.Parse(l.URL)
		if err != nil || l.URL != strings.TrimSpace(l.URL) || len(l.URL) > maxLinkURL ||
			u.Scheme != "http" && u.Scheme != "https" || u.Host == "" ||
			l.Label != strings.TrimSpace(l.Label) || utf8.RuneCountInString(l.Label) > maxLinkLabel {
			return fmt.Errorf("invalid link")
		}
	}
	return nil
}

// FreeField values are text, a boolean or a number with optional units.
// They never participate in slot selection or compatibility checks.
type FreeField struct {
	Key       string `json:"key"`
	Label     string `json:"label"`
	Value     any    `json:"value"`
	UnitGroup string `json:"unitGroup,omitempty"`
	Unit      string `json:"unit,omitempty"`
}

// Identity retains the definitions needed to display the recorded values
// even after a personal type, option or template has been removed.
type Identity struct {
	IdentityInput
	Definition AssemblyDefinition        `json:"definition"`
	LabelDE    string                    `json:"labelDe,omitempty"`
	Labels     gear.LocalizedString      `json:"labels,omitempty"`
	Fields     map[string]gear.Attribute `json:"fields,omitempty"`
	OptionSets map[string]gear.OptionSet `json:"optionSets,omitempty"`
	UnitGroups map[string]gear.UnitGroup `json:"unitGroups,omitempty"`
	// PresumedGearID is the gear a confirmed proposal names for the part. It
	// proves no mount, so the part's place stays unknown until recorded.
	PresumedGearID string `json:"presumedGearId,omitempty"`
	// RecordedType is the stored type text of a proposal while it is being
	// approved. The journal holds only the resolved type.
	RecordedType string `json:"-"`
}

// ResolveIdentity uses the effective catalog of the same account and revision
// as the command. The caller verifies pending document proposals separately.
func ResolveIdentity(c gear.AccountCatalog, target Target, input IdentityInput) (Identity, error) {
	input.Name = strings.TrimSpace(input.Name)
	input.Condition = cmp.Or(input.Condition, "new")
	if target.ID == "" || input.Name == "" || input.TypeKey == "" || (input.Condition != "new" && input.Condition != "used") {
		return Identity{}, fmt.Errorf("invalid workshop identity")
	}
	if input.PurchasedAt != "" {
		if date, err := time.Parse(time.DateOnly, input.PurchasedAt); err != nil || date.Year() == 0 {
			return Identity{}, fmt.Errorf("invalid purchase date")
		}
	}
	if input.WeightG != nil && (*input.WeightG < 0 || *input.WeightG > math.MaxInt32) {
		return Identity{}, fmt.Errorf("invalid weight")
	}
	if err := validateLinks(input.Links); err != nil {
		return Identity{}, err
	}
	r := c.WorkshopCatalog()
	item := Identity{IdentityInput: input, Definition: baseDefinition(r, target, input.TypeKey, input.Scope)}
	d := &item.Definition
	d.PresetGearTypeKey = input.PresetGearTypeKey
	if len(d.TypePath) == 0 {
		return Identity{}, fmt.Errorf("unknown %s type %q", target.Kind, input.TypeKey)
	}
	if input.TemplateKey != "" {
		t, ok := r.Templates[input.TemplateKey]
		if !ok || !d.accepts(r, t) {
			return Identity{}, fmt.Errorf("template %q does not apply to %q", input.TemplateKey, input.TypeKey)
		}
		d.Template = &t
	}
	if target.Kind == GearTarget {
		if err := item.resolveGear(c, r); err != nil {
			return Identity{}, err
		}
	} else {
		if err := item.resolvePart(c, r); err != nil {
			return Identity{}, err
		}
	}
	if err := item.snapshotFields(c); err != nil {
		return Identity{}, err
	}

	// Detach shared maps, nested defaults, slots and user-supplied values, and
	// normalize native numeric inputs to the same representation as JSON replay.
	data, err := json.Marshal(item)
	if err != nil {
		return Identity{}, err
	}
	var snapshot Identity
	if err = json.Unmarshal(data, &snapshot); err != nil {
		return Identity{}, err
	}
	if err = snapshot.validateFreeFields(r); err != nil {
		return Identity{}, err
	}
	snapshot.Definition.applyValues(c.Attributes, r, snapshot.Attributes)
	return snapshot, nil
}

func (i *Identity) resolveGear(c gear.AccountCatalog, r catalog.Registry) error {
	gt := r.GearTypes[i.TypeKey]
	// Free-form gear uses the generic type in a user-selected category.
	customScope := i.TypeKey == "other" && gear.IsValidScope(i.Scope)
	if i.PresetGearTypeKey != "" || i.Scope != "" && i.Scope != gt.Scope && !customScope {
		return fmt.Errorf("invalid gear scope or preset")
	}
	i.Scope = i.Definition.Scope
	if err := gear.ValidateModifiers(i.Modifiers); err != nil {
		return err
	}
	for k, v := range i.Modifiers {
		if _, ok := v.(bool); !ok {
			return fmt.Errorf("modifier %q expects a boolean", k)
		}
	}
	predicates := i.ApplicableSportPredicates
	var err error
	if predicates == nil {
		if predicates, err = i.usualSports(); err != nil {
			return err
		}
	}
	i.ApplicableSportPredicates, err = gear.NormalizeGearDefaultPredicates(predicates)
	if err != nil {
		return err
	}
	i.Attributes = c.GearAttributes(i.TypeKey, i.Attributes)
	return nil
}

// usualSports returns the sports of the item's type. An own type has those of
// the closest type Skadia ships.
func (i *Identity) usualSports() ([]gear.GearDefaultPredicate, error) {
	key := i.TypeKey
	if at := slices.IndexFunc(i.Definition.TypePath, func(key string) bool { return !catalog.IsPersonal(key) }); at >= 0 {
		key = i.Definition.TypePath[at]
	}
	return gear.ComputeApplicableSportPredicates(key, i.Modifiers)
}

func (i *Identity) resolvePart(c gear.AccountCatalog, r catalog.Registry) error {
	if i.SubType != "" || len(i.Modifiers) > 0 || len(i.ApplicableSportPredicates) > 0 {
		return fmt.Errorf("equipment metadata on a part")
	}
	if i.Scope != "" && (!gear.IsValidScope(i.Scope) || !i.Definition.allowsScope(i.Scope)) {
		return fmt.Errorf("invalid part scope")
	}
	if i.PresetGearTypeKey != "" {
		t, ok := r.GearTypes[i.PresetGearTypeKey]
		if !ok || t.Role == "sensor" || t.Role == "consumable" || !i.Definition.allowsScope(t.Scope) || i.Scope != "" && t.Scope != i.Scope {
			return fmt.Errorf("incompatible preset gear type")
		}
	}
	i.Attributes = c.ComponentAttributes(i.TypeKey, i.Attributes)
	return nil
}

// LegacyDefinition classifies evidence without inventing field defaults or a
// template selection. Unrecognized types remain unresolved for review.
func LegacyDefinition(c gear.AccountCatalog, target Target, typeKey, scope string, attributes map[string]any) AssemblyDefinition {
	r := c.WorkshopCatalog()
	d := baseDefinition(r, target, typeKey, scope)
	d.applyValues(c.Attributes, r, attributes)
	return d
}

// accepts reports whether a template is made for the type of the item or a
// type above it.
func (d AssemblyDefinition) accepts(r catalog.Registry, t catalog.WorkshopTemplate) bool {
	required := t.ComponentType
	if d.Target.Kind == GearTarget {
		required = t.GearType
		gt := r.GearTypes[d.TypeKey]
		if gt.Role == "consumable" || gt.Role == "sensor" || gt.Scope != r.GearTypes[required].Scope {
			return false
		}
	}
	return slices.Contains(d.TypePath, required)
}

func baseDefinition(r catalog.Registry, target Target, typeKey, scope string) AssemblyDefinition {
	d := AssemblyDefinition{Target: target, TypeKey: typeKey, Scope: scope}
	types := r.GearTypes
	switch target.Kind {
	case PartTarget:
		types = r.ComponentTypes
		defaults, ok := r.Part(typeKey)
		if !ok {
			return d
		}
		frozen := FrozenDefaults(typeKey, defaults)
		d.Defaults = &frozen
	case GearTarget:
		d.Role = types[typeKey].Role
		d.Scope = cmp.Or(scope, types[typeKey].Scope)
	default:
		return d
	}
	d.TypePath = append(d.TypePath, catalog.Lineage(types, typeKey)...)
	return d
}

func (d *AssemblyDefinition) applyValues(fields []gear.Attribute, r catalog.Registry, attrs map[string]any) {
	d.Options = make(map[string]string)
	d.Numbers = make(map[string]float64)
	for _, a := range fields {
		k := a.Key
		v, provided := attrs[k]
		if !provided || a.ShowWhen != nil && attrs[a.ShowWhen.Field] != a.ShowWhen.Value {
			continue
		}
		switch a.ValueType {
		case "number":
			if n, ok := v.(float64); ok {
				d.Numbers[k] = n
			}
		case "enum", "search_enum", "enum_with_freetext":
			if s, ok := v.(string); ok && slices.Contains(r.OptionSets[a.OptionSetKey], s) {
				d.Options[k] = s
			}
		}
	}
}
