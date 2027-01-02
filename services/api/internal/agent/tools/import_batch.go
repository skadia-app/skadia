package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/agentimport"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/routing"
	"github.com/skadia-app/skadia/services/api/internal/sport"
)

type importRequest struct {
	Source  string
	Entries []json.RawMessage
}

type offeredFile struct {
	ExternalID                string `json:"external_id"`
	FileID                    string `json:"file_id"`
	Title, Description, Sport string
	SubType                   string `json:"sub_type"`
	Tags                      []string
	EvenIfSimilar             bool `json:"even_if_similar"`
	Line                      int
}

type importBatch struct {
	source     database.ImportSource
	access     string
	usesTags   bool
	recordings []database.ImportEntry
	routes     *agentimport.RouteBatch
	positions  []int
	results    []importResult
}

// Include selectable sports in the schema help while preserving the per-entry
// invalid_sport result for a bad sport or a mismatched subtype.
func importSports() string {
	var names []string
	for _, def := range sport.AllSports() {
		if def.Selectable {
			names = append(names, def.SportType)
		}
	}
	return strings.Join(names, ", ")
}

func importTool(routes bool) *Tool {
	name, group, area, limit := "import_recordings", GroupActivities, agent.ScopeActivities, 50
	description := "Submit up to 50 recordings for background import now. The recording supplies its date. Follow progress with get_import_status."
	fields, required := "", ""
	var timeout time.Duration
	if routes {
		name, group, area, limit = "import_routes", GroupRouting, agent.ScopeRoutes, 20
		fields = `,"line":{"type":"integer","minimum":1,"description":"Line number from 1 to line_count. Required for multiple lines. A refusal lists point counts and distances for the first 100."}`
		required = `,"title","sport"`
		description = "Create up to 20 planned routes from GPX files now. Include any date in the description."
		timeout = time.Minute
	}
	description += " Use file_id from the upload and a stable external_id per source. Only existing, readable, non-system tags by name. Set even_if_similar only at the user's request. It bypasses similarity, never exact matches. Results follow input order."
	item := json.RawMessage(`{"type":"object","properties":{
 "external_id":{"type":"string","minLength":1,"maxLength":200},
 "file_id":{"type":"string","minLength":1},
 "title":{"type":"string","minLength":1,"maxLength":` + fmt.Sprint(routing.MaxGPXNameRunes) + `},
 "description":{"type":"string"},"sport":{"type":"string","minLength":1,"description":"Sport values include: ` + importSports() + `"},"sub_type":{"type":"string","minLength":1},
 "tags":{"type":"array","maxItems":20,"items":{"type":"string","minLength":1}},
 "even_if_similar":{"type":"boolean"}` + fields + `},"required":["external_id","file_id"` + required + `],"additionalProperties":false}`)
	schema := func(items json.RawMessage) json.RawMessage {
		return fmt.Appendf(nil, `{"type":"object","properties":{"source":{"type":"string","minLength":1,"maxLength":64},"entries":{"type":"array","minItems":1,"maxItems":%d,"items":%s}},"required":["source","entries"],"additionalProperties":false}`, limit, items)
	}
	return &Tool{
		Name: name, Group: group, Audience: AudienceExternal, Rights: rightsIn(area), ForeignText: ForeignTextNone,
		Description: description, ExternalDescription: description, InputSchema: schema(item),
		Permission: PermissionWriteSafe, AuditMode: AuditWrite, Impact: Impact{Objects: ObjectsMany}, Timeout: timeout, RunsAlone: routes,
		ExternalWrite: ExternalWritePolicy{Mode: ExternalDirect, CreateBatch: schema(json.RawMessage("{}"))},
		PrepareWrite: func(ctx context.Context, deps *Deps, user string, raw json.RawMessage) (*PreparedWrite, error) {
			var req importRequest
			if err := json.Unmarshal(raw, &req); err != nil {
				return nil, err
			}
			if deps.services == nil || deps.services.prepareImports == nil {
				return nil, agent.ErrFunctionUnavailable
			}
			return deps.services.prepareImports(area, item, req)
		},
		ExecuteWrite: executeImports,
	}
}

func (req importRequest) prepare(ctx context.Context, db *database.DB, user string, area agent.ReadScope, item json.RawMessage) (*PreparedWrite, error) {
	source, err := database.NewImportSource(req.Source)
	if err != nil {
		return nil, agent.ToolInputError("invalid source")
	}
	b := &importBatch{access: agent.AccessFrom(ctx).ExternalID(), source: source, results: make([]importResult, len(req.Entries))}
	seen := map[string]bool{}
	tags := map[string]importTag{}
	var routes []agentimport.RouteEntry
	for i, raw := range req.Entries {
		f, rejection := b.parseEntry(ctx, seen, item, raw)
		if rejection.Reason != "" {
			b.results[i] = rejection
			continue
		}
		details, reason, err := f.details(ctx, db, user, tags)
		if err != nil {
			return nil, err
		}
		if reason != "" {
			b.results[i] = invalidImport(reason)
			continue
		}
		b.positions = append(b.positions, i)
		if area == agent.ScopeRoutes {
			routes = append(routes, agentimport.RouteEntry{ExternalID: f.ExternalID, FileID: f.FileID, Line: f.Line, Title: details.Title,
				Description: details.Description, Sport: details.Sport, SubType: details.SubType, TagIDs: details.TagIDs, EvenIfSimilar: details.EvenIfSimilar})
		} else {
			b.recordings = append(b.recordings, database.ImportEntry{ExternalID: f.ExternalID, FileID: f.FileID, Details: details})
		}
	}
	if len(b.positions) == 0 {
		return nil, noImports(b.results)
	}
	if area == agent.ScopeRoutes {
		b.routes, err = agentimport.PrepareRoutes(ctx, db, user, b.access, routes)
		if err != nil {
			return nil, err
		}
	}
	p := &PreparedWrite{imports: b, Summary: fmt.Sprintf("Recordings submitted for import (%d)", len(req.Entries)), SummaryParams: map[string]any{"count": len(req.Entries)}}
	if area == agent.ScopeRoutes {
		p.Summary = fmt.Sprintf("Routes submitted for import (%d)", len(req.Entries))
	}
	if b.usesTags {
		p.ExternalScopes = []agent.ReadScope{agent.ScopeTags}
	}
	return p, nil
}

func (b *importBatch) parseEntry(ctx context.Context, seen map[string]bool, item, raw json.RawMessage) (offeredFile, importResult) {
	var f offeredFile
	// Reserve the first occurrence even if another field of it is wrong.
	var id struct {
		ID string `json:"external_id"`
	}
	if json.Unmarshal(raw, &id) != nil {
		id.ID = ""
	}
	if err := database.ImportEntryError(seen, id.ID); err != nil {
		return f, refusedImport(err)
	}
	if validateArgs("import_entry", InputHelp{}, item, raw) != nil || json.Unmarshal(raw, &f) != nil || f.ExternalID != id.ID {
		return f, invalidImport("invalid_entry")
	}
	// The response can also disclose that a tag is missing or belongs
	// to the system. Keep that read right on replay even for refusals.
	if len(f.Tags) > 0 {
		if !agent.AccessRightsFrom(ctx).CanRead(agent.ScopeTags) {
			return f, invalidImport("tags_not_readable")
		}
		b.usesTags = true
	}

	return f, importResult{}
}

func (f offeredFile) details(ctx context.Context, db *database.DB, user string, tags map[string]importTag) (database.ImportDetails, string, error) {
	d := database.ImportDetails{Title: singleLineName(f.Title), Description: f.Description, Sport: f.Sport, SubType: f.SubType, EvenIfSimilar: f.EvenIfSimilar}
	if id, err := uuid.Parse(f.FileID); err != nil || id.String() != f.FileID {
		return d, "invalid_file_id", nil
	}
	if f.Title != "" && d.Title == "" || utf8.RuneCountInString(d.Title) > routing.MaxGPXNameRunes || !database.StorableText(f.Title, d.Description) {
		return d, "invalid_details", nil
	}
	if f.Sport != "" || f.SubType != "" {
		tuple, modifiers, err := sport.NormalizeSelectableSportTuple(f.Sport, f.SubType)
		if err != nil || modifiers != (sport.ModifierPatch{}) || tuple.SportType != f.Sport || tuple.SubType != f.SubType {
			return d, "invalid_sport", nil
		}
	}
	ids, reason, err := f.tagIDs(ctx, db, user, tags)
	d.TagIDs = ids
	return d, reason, err
}

type importTag struct{ id, reason string }

func resolveImportTag(ctx context.Context, db *database.DB, user, name string) (importTag, error) {
	if !database.StorableText(name) {
		return importTag{reason: "invalid_tag"}, nil
	}
	tag, err := database.FindTagByNameForAgent(ctx, db.Pool, user, name)
	switch {
	case errors.Is(err, database.ErrAmbiguousTagName):
		return importTag{reason: "ambiguous_tag"}, nil
	case err != nil:
		return importTag{}, err
	case tag == nil:
		return importTag{reason: "unknown_tag"}, nil
	case tag.IsSystem:
		return importTag{reason: "system_tag"}, nil
	default:
		return importTag{id: tag.ID}, nil
	}
}

func (f offeredFile) tagIDs(ctx context.Context, db *database.DB, user string, tags map[string]importTag) ([]string, string, error) {
	var ids []string
	for _, name := range f.Tags {

		tag, ok := tags[name]
		if !ok {
			var err error
			tag, err = resolveImportTag(ctx, db, user, name)
			if err != nil {
				return nil, "", err
			}
			tags[name] = tag
		}
		if tag.reason != "" {
			return nil, tag.reason, nil
		}
		if !slices.Contains(ids, tag.id) {
			ids = append(ids, tag.id)
		}
	}
	return ids, "", nil
}
