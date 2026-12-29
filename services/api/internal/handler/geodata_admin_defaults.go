package handler

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"

	"github.com/skadia-app/skadia/services/api/internal/geodata"
	"github.com/skadia-app/skadia/services/api/internal/httputil"
	"github.com/skadia-app/skadia/services/api/internal/middleware"
	"github.com/skadia-app/skadia/services/api/internal/publicerr"
	"github.com/skadia-app/skadia/services/api/internal/settings"
)

// defaults returns the effective server standard for new areas, restricted
// to the features this server offers.
func (g *GeodataHandler) defaults() geodata.Defaults {
	var raw string
	if g.Settings != nil {
		raw = g.Settings.Get(geodata.DefaultsKey).Value
	}
	return g.defaultsFrom(raw)
}

// defaultsFrom returns the server standard a stored geodata.defaults value
// gives, restricted to the features this server offers; the built-in
// default when the value is missing or invalid.
func (g *GeodataHandler) defaultsFrom(raw string) geodata.Defaults {
	offered := g.offered()
	if d, err := geodata.ParseDefaults(raw, offered); err == nil {
		return d
	}
	d, _ := geodata.ParseDefaults(settings.DefaultGeodataDefaults, offered)
	return d
}

// geodataDefaultsView is the body of GET/PUT /defaults: the server
// standard for new areas, the stored derived data policy, whether the
// cluster can build segments, and the policy values offered.
type geodataDefaultsView struct {
	Features       []string `json:"features"`
	AutoUpdate     bool     `json:"auto_update"`
	DerivedRebuild string   `json:"derived_rebuild"`
	BRouterMode    string   `json:"brouter_mode"`
	// SegmentBuild is the segment build capability the geodata workers
	// recorded: available only when every geodata worker seen within a week
	// can build, and build is offered only then. workers lists them. A
	// stored build stays stored when it is not; the segment step then fails
	// its cells with build_unavailable.
	SegmentBuild geodata.SegmentBuildState `json:"segment_build"`
	Offered      geodataDefaultsOffered    `json:"offered"`
}

// geodataDefaultsOffered are the values the policy settings accept, and the
// combinations of them not accepted together (each value of a pair is
// offered on its own).
type geodataDefaultsOffered struct {
	DerivedRebuild []string                     `json:"derived_rebuild"`
	BRouterMode    []string                     `json:"brouter_mode"`
	Excluded       []settings.GeodataPolicyPair `json:"excluded"`
}

// geodataDefaultsUpdate is the body of PUT /defaults. Every field is
// optional; offered is read-only and ignored.
type geodataDefaultsUpdate struct {
	Features       []string        `json:"features"`
	AutoUpdate     *bool           `json:"auto_update"`
	DerivedRebuild *string         `json:"derived_rebuild"`
	BRouterMode    *string         `json:"brouter_mode"`
	Offered        json.RawMessage `json:"offered"`
}

func (g *GeodataHandler) defaultsView(ctx context.Context) (geodataDefaultsView, error) {
	d := g.defaults()
	p := g.policyReader()()
	build, err := geodata.ReadSegmentBuild(ctx, g.DB)
	if err != nil {
		return geodataDefaultsView{}, err
	}
	return geodataDefaultsView{
		Features:       geodata.FeatureStrings(d.Features),
		AutoUpdate:     d.AutoUpdate,
		DerivedRebuild: p.DerivedRebuild,
		BRouterMode:    p.BRouterMode,
		SegmentBuild:   build,
		Offered: geodataDefaultsOffered{
			DerivedRebuild: geodata.DerivedRebuildOffered(),
			BRouterMode:    geodata.BRouterModesOffered(build.Available),
			Excluded:       geodata.PolicyExclusions(build.Available),
		},
	}, nil
}

// writeDefaults answers with the defaults view.
func (g *GeodataHandler) writeDefaults(w http.ResponseWriter, r *http.Request) {
	v, err := g.defaultsView(r.Context())
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	httputil.WriteJSON(w, http.StatusOK, v)
}

// GetDefaults returns the server standard for new areas, the stored derived
// data policy, the recorded segment build capability of the cluster and the
// values offered.
// GET /api/v1/admin/geodata/defaults
func (g *GeodataHandler) GetDefaults(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	g.writeDefaults(w, r)
}

// writeNotOffered answers 422 value_not_offered for a policy value this
// server does not offer.
func writeNotOffered(w http.ResponseWriter, field, value string, err error) {
	httputil.WriteMachineError(w, http.StatusUnprocessableEntity, geodataErrValueNotOffered, publicerr.Text(err),
		map[string]any{"field": field, "value": value})
}

// PutDefaults stores the fields given: the server standard for new areas
// (a field left out keeps its stored value; the features must be offered
// by this server and include their requirements) and the policy settings
// (only offered values, and only combinations offered together: a policy
// field left out counts with its stored value; build only when the cluster
// can build segments, see geodataDefaultsView.SegmentBuild). The stored
// values are read and written in one settings write, so two concurrent
// requests neither lose a change nor store a combination the rules refuse;
// the generic settings route applies the same rules (geodata.PolicyError).
// PUT /api/v1/admin/geodata/defaults → 200 defaults; 422 rules,
// value_not_offered (details.field names the setting) or
// value_combination_not_offered (details.derived_rebuild,
// details.brouter_mode name the combination).
func (g *GeodataHandler) PutDefaults(w http.ResponseWriter, r *http.Request) {
	if !g.ready(w) {
		return
	}
	var req geodataDefaultsUpdate
	if !decodeGeodataBody(w, r, &req, false) {
		return
	}
	var fs []geodata.Feature
	if req.Features != nil {
		var err error
		if fs, err = geodata.ValidateFeatures(req.Features, g.Configured); err != nil {
			writeGeodataError(w, r, err)
			return
		}
	}
	if req.DerivedRebuild != nil {
		if err := geodata.CheckDerivedRebuild(*req.DerivedRebuild); err != nil {
			writeNotOffered(w, "derived_rebuild", *req.DerivedRebuild, err)
			return
		}
	}
	if req.BRouterMode != nil {
		if err := geodata.CheckBRouterMode(*req.BRouterMode); err != nil {
			writeNotOffered(w, "brouter_mode", *req.BRouterMode, err)
			return
		}
	}
	if g.Settings == nil {
		httputil.WriteMachineError(w, http.StatusServiceUnavailable, geodataErrSettingsMissing,
			"the settings store is not available", nil)
		return
	}
	_, err := g.Settings.Update(r.Context(), middleware.GetUserID(r.Context()),
		func(cur settings.Current) (map[string]*string, error) {
			updates := map[string]*string{}
			if req.Features != nil || req.AutoUpdate != nil {
				d := g.defaultsFrom(cur(geodata.DefaultsKey))
				if req.Features != nil {
					d.Features = fs
				}
				if req.AutoUpdate != nil {
					d.AutoUpdate = *req.AutoUpdate
				}
				raw, err := json.Marshal(struct {
					Features   []string `json:"features"`
					AutoUpdate bool     `json:"auto_update"`
				}{geodata.FeatureStrings(d.Features), d.AutoUpdate})
				if err != nil {
					return nil, err
				}
				value := string(raw)
				updates[geodata.DefaultsKey] = &value
			}
			if req.DerivedRebuild != nil {
				updates[geodata.DerivedRebuildKey] = req.DerivedRebuild
			}
			if req.BRouterMode != nil {
				updates[geodata.BRouterModeKey] = req.BRouterMode
			}
			return updates, nil
		})
	if pe, ok := errors.AsType[*geodata.PolicyError](err); ok {
		httputil.WriteMachineError(w, http.StatusUnprocessableEntity, pe.Code, pe.Error(), pe.Params)
		return
	}
	if err != nil {
		writeGeodataError(w, r, err)
		return
	}
	g.writeDefaults(w, r)
}
