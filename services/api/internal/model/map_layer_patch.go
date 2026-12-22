package model

import (
	"errors"
	"slices"
)

// ErrMapLayerChanged is returned by MapLayerPatch.Apply when somebody else
// changed the address after it was checked.
var ErrMapLayerChanged = errors.New("map layer address changed by another request")

var (
	// mapLayerServerFields decide which server a layer loads from, and who asks
	// it.
	mapLayerServerFields = []string{"source_kind", "url_template", "style_url", "proxy_through_backend"}
	// mapLayerTargetFields decide which server a layer loads from and what is
	// sent to it. That server is checked before the row is locked.
	mapLayerTargetFields = append([]string{"auth_header", mapLayerSecretField}, mapLayerServerFields...)
)

// MapLayerPatch is a partial update of a layer. PrepareMapLayerPatch checks the
// server of a changed address, which can take seconds, before the row is
// locked. Apply checks the rules on the locked row, so two updates that are fine
// on their own cannot together store a layer that breaks a rule.
type MapLayerPatch struct {
	scope  MapLayerScope
	values map[string]any
	// read is the layer whose address was checked, nil if the update sets none.
	read           *MapLayerFields
	changesAddress bool
	// unchecked is set when the update changes the address and breaks a rule, so
	// that the address was not looked up.
	unchecked bool
}

// PrepareMapLayerPatch prepares an update with values, a decoded JSON object. If
// they set the address, it reads the layer and checks a changed address with
// validator. A broken rule is left to Apply, which knows whether the layer has
// changed meanwhile; the address is not looked up then.
func PrepareMapLayerPatch(scope MapLayerScope, values map[string]any, read func() (MapLayerFields, error), validator LayerAddressValidator) (*MapLayerPatch, error) {
	p := &MapLayerPatch{scope: scope, values: values}
	if !slices.ContainsFunc(mapLayerTargetFields, func(field string) bool { _, sent := values[field]; return sent }) {
		return p, nil
	}
	stored, err := read()
	if err != nil {
		return nil, err
	}
	p.read = &stored
	merged := stored
	if err := p.edit(&merged); err != nil {
		return nil, err
	}
	changed := merged.changedSince(stored)
	p.changesAddress = containsAny(changed, mapLayerTargetFields)
	p.unchecked = p.changesAddress && merged.checkRules(scope, changed) != nil
	// Removing the key works for a server that is gone, too.
	sendsNothingNew := !containsAny(changed, mapLayerServerFields) && !merged.Secret.IsSet()
	if p.changesAddress && !p.unchecked && !sendsNothingNew {
		if err := merged.checkAddresses(validator); err != nil {
			return nil, err
		}
	}
	return p, nil
}

// ChangesAddress reports whether the update changes the server the layer loads
// from or the key for it. It is false for an update that breaks a rule, which Apply refuses.
func (p *MapLayerPatch) ChangesAddress() bool { return p.changesAddress && !p.unchecked }

// Apply changes the locked layer and checks the result. It returns
// ErrMapLayerChanged when the patch sets the address and the layer no longer has
// the one PrepareMapLayerPatch saw, or no longer breaks the rule for which the
// address was not looked up.
func (p *MapLayerPatch) Apply(layer *MapLayerFields) error {
	if p.read != nil && containsAny(layer.changedSince(*p.read), mapLayerTargetFields) {
		return ErrMapLayerChanged
	}
	before := *layer
	if err := p.edit(layer); err != nil {
		return err
	}
	if err := layer.checkRules(p.scope, layer.changedSince(before)); err != nil {
		return err
	}
	if p.unchecked {
		return ErrMapLayerChanged
	}
	return nil
}

// edit sets the values. Its errors do not depend on the layer.
func (p *MapLayerPatch) edit(layer *MapLayerFields) error {
	if err := layer.apply(p.values); err != nil {
		return err
	}
	// Another kind of source drops the address of the previous one.
	if _, present := p.values["source_kind"]; present {
		switch layer.SourceKind {
		case "raster_tiles":
			layer.StyleURL = nil
		case "vector_style":
			layer.URLTemplate = nil
		}
	}
	return layer.dropTileSettings()
}
