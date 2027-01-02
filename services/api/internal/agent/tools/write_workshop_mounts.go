package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

var mountWorkshopPartsInputSchema = json.RawMessage(`{
  "type": "object",
  "properties": {
    "mounts": {
      "type": "array", "minItems": 1, "maxItems": 20,
      "items": {
        "type": "object",
        "properties": {
          "part_id": {"type": "string", "format": "uuid", "description": "A part in storage"},
          "holder_id": {"type": "string", "format": "uuid", "description": "The bike or the assembly that holds the place, as in workshop_places"},
          "holder_kind": {"type": "string", "enum": ["gear", "part"]},
          "slot": {"type": "string", "minLength": 1, "maxLength": 200, "description": "Place key from workshop_places. Optional if only one place fits."},
          "side": {"type": "string", "enum": ["front", "rear", "left", "right"]},
          "day": {"type": "string", "format": "date", "minLength": 10, "maxLength": 10, "description": "Installation day in the workshop time zone. Ask the user, do not use a purchase date."},
          "replaces": {
            "type": "array", "maxItems": 10,
            "description": "Every part that leaves the place, and what becomes of it",
            "items": {
              "type": "object",
              "properties": {
                "part_id": {"type": "string", "format": "uuid"},
                "then": {"type": "string", "enum": ["stored", "retired"]}
              },
              "required": ["part_id", "then"],
              "additionalProperties": false
            }
          },
          "sealant": {"type": "string", "enum": ["keep", "discard"], "description": "Required if replacing a part opens an assembly with sealant"},
          "continue_intervals": {"type": "boolean", "default": true, "description": "An unused part of a fitting type continues the recurring maintenance intervals of the old part, counted from the installation day"}
        },
        "required": ["part_id", "holder_id", "holder_kind", "day"],
        "additionalProperties": false
      }
    }
  },
  "required": ["mounts"],
  "additionalProperties": false
}`)

type mountWorkshopPartsArgs struct {
	Mounts []struct {
		Part       string `json:"part_id"`
		Holder     string `json:"holder_id"`
		HolderKind string `json:"holder_kind"`
		Slot       string `json:"slot"`
		Side       string `json:"side"`
		Day        string `json:"day"`
		Replaces   []struct {
			Part string `json:"part_id"`
			Then string `json:"then"`
		} `json:"replaces"`
		Sealant           string `json:"sealant"`
		ContinueIntervals *bool  `json:"continue_intervals"`
	} `json:"mounts"`
}

// identifiers lists every identifier of the request.
func (a mountWorkshopPartsArgs) identifiers() []string {
	var out []string
	for _, m := range a.Mounts {
		out = append(out, m.Part, m.Holder)
		for _, r := range m.Replaces {
			out = append(out, r.Part)
		}
	}
	return out
}

func (a mountWorkshopPartsArgs) placements() []database.WorkshopPlacement {
	states := map[string]string{"stored": workshop.StatusStored, "retired": workshop.StatusRetired}
	fills := map[string]string{"keep": workshop.KeepFill, "discard": workshop.DiscardFill}
	out := make([]database.WorkshopPlacement, 0, len(a.Mounts))
	for _, m := range a.Mounts {
		p := database.WorkshopPlacement{Part: m.Part, Holder: workshop.Target{Kind: m.HolderKind, ID: m.Holder}, Slot: m.Slot, Side: m.Side,
			Day: m.Day, Fill: fills[m.Sealant], FreshIntervals: m.ContinueIntervals != nil && !*m.ContinueIntervals}
		for _, r := range m.Replaces {
			p.Replaces = append(p.Replaces, database.WorkshopReplacement{Part: r.Part, State: states[r.Then]})
		}
		out = append(out, p)
	}
	return out
}

const mountWorkshopPartsText = "Install parts from storage on a bike or an assembly in one change, all or none. " +
	"Find the place with workshop_places first. To swap, name every part that leaves in replaces. " +
	"The user has to approve swaps, several parts at once and unclear cases in Skadia. " +
	"Parts that are already there since that day stay unchanged. " +
	"Moving mounted parts, rotations, pairs with an open side, and handlebar or frame swaps are only possible in the workshop in Skadia."

func MountWorkshopPartsTool() *Tool {
	return &Tool{
		Name:                 "mount_workshop_parts",
		Group:                GroupGear,
		Audience:             AudienceExternal,
		Rights:               rightsIn(agent.ScopeGear),
		ForeignText:          ForeignTextNone,
		Impact:               Impact{Objects: ObjectsMany, CountObjects: countWorkshopMounts},
		Requires:             []string{"workshop_places"},
		Description:          mountWorkshopPartsText,
		ExternalDescription:  mountWorkshopPartsText,
		InputSchema:          mountWorkshopPartsInputSchema,
		Permission:           PermissionWriteSafe,
		ExternalWrite:        ExternalWritePolicy{Mode: ExternalDirect, MayNeedApproval: true},
		Workshop:             true,
		RequiresConfirmation: true,
		AuditMode:            AuditWrite,
		IsUserOwned:          true,
		SummaryForUser:       summarizeMountWorkshopParts,
		SummaryParams:        []string{"count"},
		ExecuteWrite:         executeMountWorkshopParts,
	}
}

func parseMountWorkshopParts(raw json.RawMessage) (mountWorkshopPartsArgs, error) {
	var in mountWorkshopPartsArgs
	if err := validateArgs("mount_workshop_parts", InputHelp{}, mountWorkshopPartsInputSchema, raw); err != nil {
		return in, err
	}
	return in, json.Unmarshal(raw, &in)
}

func countWorkshopMounts(raw json.RawMessage) (int, error) {
	var in mountWorkshopPartsArgs
	err := json.Unmarshal(raw, &in)
	return len(in.Mounts), err
}

func summarizeMountWorkshopParts(_ context.Context, _ *Deps, _ string, raw json.RawMessage) (WriteSummary, error) {
	in, err := parseMountWorkshopParts(raw)
	if err != nil {
		return WriteSummary{}, err
	}
	return workshopSummary("mount_workshop_parts", map[string]any{"count": len(in.Mounts)}), nil
}

func executeMountWorkshopParts(ctx context.Context, deps *WriteExecutionDeps, _ string, raw json.RawMessage) (any, error) {
	in, err := parseMountWorkshopParts(raw)
	if err != nil {
		return nil, err
	}
	if deps.workshop == nil {
		return nil, agent.ErrToolForbidden
	}
	installed, err := deps.workshop.MountParts(ctx, in.placements())
	if err != nil {
		return nil, err
	}
	parts := make([]string, 0, len(in.Mounts))
	for _, m := range in.Mounts {
		parts = append(parts, m.Part)
	}
	out := map[string]any{"affected_id": parts[0], "part_ids": parts, "changed": len(installed) > 0, "status": "ok"}
	if len(installed) > 0 {
		out["affected_id"], out["installed_part_ids"] = installed[0], installed
	}
	return out, nil
}

func workshopMountError(e *database.WorkshopMountError) error {
	text := workshopMountRefusals[e.Reason] + strings.Join(e.Slots, ", ")
	if e.Index >= 0 {
		text = fmt.Sprintf("Entry %d of mounts: %s", e.Index+1, text)
	}
	return agent.ToolInputError(text)
}
