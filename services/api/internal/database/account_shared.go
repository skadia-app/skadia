package database

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/skadia-app/skadia/services/api/internal/accesssql"
)

// SharedAccountRules supplies the database register with the same visibility
// predicates as application queries. Within each expression t is the row.
// Opening an object includes changing its scope, publication or binding.
func SharedAccountRules() ([]byte, error) {
	const me = "(SELECT NULLIF(current_setting('app.current_user_id', true), '')::uuid)"
	const admin = "(SELECT u.is_admin AND current_setting('app.admin', true) = 'on' FROM users u WHERE u.id = " + me + ")"
	scopes := func(principal string) string {
		return "ARRAY(SELECT oas.id FROM object_access_scopes oas WHERE " + accesssql.OpenAccessScopeSQL("oas", "", principal) + ")"
	}
	const elsewhere = "(oag.principal_kind = 'link_token' AND oag.link_token_hash = (SELECT NULLIF(current_setting('app.link_token_hash', true), '')))"
	links, open := scopes(elsewhere), scopes(accesssql.UserPrincipalSQL(me)+" OR "+elsewhere)

	type rule struct {
		Read  string `json:"read"`
		Write string `json:"write"`
		// Open is required in addition to Write for unclassified columns.
		Open  string `json:"open,omitempty"`
		Scope string `json:"scope,omitempty"`
		// Content is what Write alone may change.
		Content []string `json:"content,omitempty"`
		// Closing names the change of a column that takes something away from others, which Write alone may do.
		Closing map[string]string `json:"closing,omitempty"`
		// Initial keys may be supplied on creation but are not editable content.
		Initial []string `json:"initial,omitempty"`
		// Original supplies the JSON values that an inserted copy must match.
		Original string `json:"original,omitempty"`
		// Check must hold for the resulting row on insert and update.
		Check string `json:"check,omitempty"`
		// Add and Remove replace Open for a new row and for the removal of one.
		Add    string `json:"add,omitempty"`
		Remove string `json:"remove,omitempty"`
		// Whose the row is never changes in the work of an account.
		Fixed []string `json:"fixed,omitempty"`
		// Append only: rows of a record stay as they are, apart from columns filled in once.
		Append bool     `json:"append,omitempty"`
		Once   []string `json:"once,omitempty"`
	}
	private := func(more map[string]string) map[string]string {
		all := map[string]string{"visibility": "NEW.visibility = 'private'", "access_scope_id": "NEW.access_scope_id IS NULL"}
		maps.Copy(all, more)
		return all
	}
	const archived = "OLD.archived_at IS NULL AND NEW.archived_at IS NOT NULL"
	type object func(alias string) rule
	ownedScope := func(column, owner string) string {
		return "(" + column + " IS NULL OR EXISTS (SELECT FROM object_access_scopes os WHERE os.id = " + column + " AND os.owner_kind = 'user' AND os.owner_user_id = " + owner + "))"
	}
	segment := func(a string) rule {
		return rule{
			Scope: ownedScope(a+".access_scope_id", a+".created_by"),
			Read:  accesssql.ReadableSegmentSQL(a, me, admin, "true", links),
			Write: fmt.Sprintf("(%[1]s.created_by = %[2]s OR %[3]s OR %[4]s)", a, me, admin, accesssql.GovernanceTargetVisibleSQL("'course'", a+".id", me)),
			Open:  fmt.Sprintf("(%s.created_by = %s OR %s)", a, me, admin),
			Content: []string{"name", "description", "sport_group", "segment_type", "segment_type_meta", "source_activity_id", "osm_lift_id", "distance_m", "elevation_gain_m",
				"route_hash", "terrain_type", "climb_type", "bidirectional", "allowed_predicates", "elevation_kind", "course_kind"},
			Closing: private(map[string]string{"zone_hidden_at": "NEW.zone_hidden_at IS NOT NULL"}),
			Fixed:   []string{"id", "created_by", "created_at", "effort_count", "athlete_count"},
			Check: `(TG_OP <> 'INSERT' OR (t.effort_count=0 AND t.athlete_count=0)) AND
				(t.source_activity_id IS NULL OR (TG_OP='UPDATE' AND t.source_activity_id=OLD.source_activity_id)
				OR EXISTS (SELECT FROM activities x WHERE x.id=t.source_activity_id AND x.user_id=` + me + "))",
		}
	}
	// The permission of a role in force on an object, as targetUpdateRightsTx and CanEditTarget ask for it.
	permitted := func(permission, kind, id string) string {
		return "'" + permission + "' = ANY(" + accesssql.GovernanceEffectivePermissionsSQL(kind, id, me) + ")"
	}
	sharedObject := func(kind string) object {
		return func(a string) rule {
			r := rule{
				Read:  accesssql.TargetAccessSQL(a, accesssql.TargetKindLiteral(kind), a+".id", me, admin, "true", open),
				Write: fmt.Sprintf("(%s.owner_user_id = %s OR %s OR %s)", a, me, admin, accesssql.GovernanceTargetVisibleSQL(accesssql.TargetKindLiteral(kind), a+".id", me)),
				Scope: ownedScope(a+".access_scope_id", a+".owner_user_id"),
			}
			r.Open = fmt.Sprintf("(%s.owner_user_id = %s OR %s OR %s)", a, me, admin, permitted("publish", kind, a+".id"))
			r.Remove = fmt.Sprintf("(%s.owner_user_id = %s OR %s)", a, me, admin)
			r.Content = []string{"name", "description", kind + "_kind", "external_ref_kind", "external_ref_id", "external_ref", "metadata", "updated_at"}
			if kind == "collection" {
				r.Content = append(r.Content, "display_style", "default_sort")
			} else {
				r.Content = append(r.Content, "geom")
			}
			r.Closing = private(map[string]string{"archived_at": archived, "external_ref_visibility": "NEW.external_ref_visibility = 'private'"})
			r.Fixed = []string{"id", "owner_user_id", "lifecycle_owner_kind", "lifecycle_owner_ref", "origin_key", "created_by", "created_at"}
			return r
		}
	}
	// Notes, reports and observations: the writer, and whoever the note is shared with.
	overlay := func(writer string) object {
		return func(a string) rule {
			own := fmt.Sprintf("%s.%s = %s OR %s", a, writer, me, admin)
			return rule{
				Read:  "(" + admin + " OR " + accesssql.OverlayAccessSQL(a, writer, me, open, "true") + ")",
				Write: "(" + own + ")", Fixed: []string{writer, "subject_id", "overlay_subject_kind"},
				Scope: "(" + a + ".access_scope_id IS NULL OR " + accesssql.OverlayScopeSQL(a+".access_scope_id", a+"."+writer, accesssql.GovernanceTargetOwnerSQL(a+".overlay_subject_kind", a+".subject_id", true)) + ")",
			}
		}
	}
	// Whoever looks after the object also handles the private reports on it (CanManageTargetReports).
	report := func(a string) rule {
		manages := accesssql.GovernanceTargetOwnerSQL(a+".overlay_subject_kind", a+".subject_id", false) + " = " + me + " OR " + accesssql.GovernanceTargetVisibleSQL(a+".overlay_subject_kind", a+".subject_id", me)
		o := overlay("author_user_id")(a)
		return rule{Read: "(" + o.Read + " OR " + manages + ")", Write: "(" + o.Write + " OR " + manages + ")", Open: o.Write, Add: o.Write, Scope: o.Scope,
			Content: []string{"valid_until", "updated_at"}, Closing: private(map[string]string{"moderation_state": "true", "resolver_effect": "true"}),
			Check: `(TG_OP='INSERT' AND t.moderation_state='visible' AND t.resolver_effect='none') OR
                (TG_OP='UPDATE' AND ((t.moderation_state,t.resolver_effect) IS NOT DISTINCT FROM (OLD.moderation_state,OLD.resolver_effect)
                OR (t.author_user_id=` + me + ` AND t.moderation_state='redacted' AND t.resolver_effect IS NOT DISTINCT FROM OLD.resolver_effect)
                OR ` + admin + " OR " + accesssql.GovernanceTargetOwnerSQL("t.overlay_subject_kind", "t.subject_id", true) + "=" + me +
				" OR 'manage_reports'=ANY(" + accesssql.GovernanceReportPermissionsExprSQL("t.overlay_subject_kind", "t.subject_id", me) + ")))",
			Fixed: append(o.Fixed, "id", "created_at")}
	}
	scope := func(a string) rule {
		owner := accesssql.GovernanceScopeOwnerSQL(a) + " = " + me
		return rule{
			Read:  "(" + owner + " OR " + admin + " OR " + accesssql.GovernanceUserRoleSQL(a, me, false) + ")",
			Write: "(" + owner + " OR " + admin + " OR (" + accesssql.GovernanceScopeActiveSQL(a) + " AND " + accesssql.GovernanceUserRoleSQL(a, me, true) + "))",
			Fixed: []string{"id", "owner_user_id", "owner_scope", "owner_ref", "created_by"},
		}
	}
	// Published is what the writer may show: an own snapshot, on a course he may change.
	publication := func(a string) rule {
		s := segment("s")
		on := "EXISTS (SELECT FROM segments s WHERE s.id = " + a + ".course_segment_id AND %s)"
		via := "(" + a + ".actor_user_id = " + me + " OR " + admin + " OR " + on + ")"
		return rule{
			Read: "(" + a + ".actor_user_id = " + me + " OR " + admin + " OR " + fmt.Sprintf(on, s.Write) + " OR (" + a + ".publication_state = 'published' AND " + a + ".retired_at IS NULL AND " + fmt.Sprintf(on, s.Read) + "))", Write: fmt.Sprintf(via, s.Write),
			Scope:   ownedScope(a+".access_scope_id_snapshot", a+".actor_user_id"),
			Open:    "(" + admin + " OR (" + fmt.Sprintf(on, s.Open) + " AND " + a + ".actor_user_id = " + me + " AND EXISTS (SELECT FROM planned_route_snapshots o WHERE o.id = " + a + ".route_snapshot_id AND o.user_id = " + me + ")))",
			Content: []string{"metadata", "compatibility_evidence"},
			Closing: map[string]string{"retired_at": "OLD.retired_at IS NULL AND NEW.retired_at IS NOT NULL", "publication_state": "NEW.publication_state <> 'published'"},
			Fixed:   []string{"id", "actor_user_id", "operation_id", "created_at"},
		}
	}
	snapshot := func(a string) rule {
		s := segment("s")
		own := a + ".user_id = " + me + " OR " + admin
		return rule{
			Read:  "(" + own + " OR " + a + ".id IN (SELECT c.route_snapshot_id FROM route_course_publications c JOIN segments s ON s.id = c.course_segment_id WHERE c.publication_state = 'published' AND c.retired_at IS NULL AND " + s.Read + "))",
			Write: "(" + own + ")",
			Fixed: []string{"user_id"},
		}
	}
	// A row that hangs on a shared object follows it. Whoever is named in the row reads it too; writing takes the right to the object, because the writer puts his name there himself.
	via := func(table, column string, parent object, also ...string) object {
		return func(a string) rule {
			alias := "parent_" + a
			p, or := parent(alias), ""
			for _, x := range also {
				or += a + "." + x + " = " + me + " OR "
			}
			q := "EXISTS (SELECT FROM " + table + " " + alias + " WHERE " + alias + ".id = " + a + "." + column + " AND %s))"
			r := rule{Read: fmt.Sprintf("("+or+q, p.Read), Write: fmt.Sprintf("("+q, p.Write)}
			if p.Open != "" {
				r.Open = fmt.Sprintf("("+q, p.Open)
				r.Add, r.Remove = "true", "true"
			}
			return r
		}
	}
	only := func(column string, once ...string) object { // records of what an account did; nobody else reads them, administrators included
		return func(a string) rule {
			r := fmt.Sprintf("(%s.%s = %s)", a, column, me)
			return rule{Read: r, Write: r, Append: true, Once: once}
		}
	}
	record := func(o object) object {
		return func(a string) rule {
			r := o(a)
			r.Append = true
			return r
		}
	}
	// A copy follows its original, whatever it says itself: byKind chooses the original.
	copyOf := func(kindColumn, idColumn string, of map[string]object, tables map[string]string) object {
		return func(a string) rule {
			read, write, publish := "", "", ""
			for _, k := range slices.Sorted(maps.Keys(of)) {
				p := of[k]("p")
				q := " WHEN '" + k + "' THEN EXISTS (SELECT FROM " + tables[k] + " p WHERE p.id = " + a + "." + idColumn + " AND %s)"
				read += fmt.Sprintf(q, p.Read)
				write += fmt.Sprintf(q, p.Write)
				publish += fmt.Sprintf(q, p.Open)
			}
			c := "(CASE " + a + "." + kindColumn + "%s ELSE false END)"
			return rule{Read: fmt.Sprintf(c, read), Write: fmt.Sprintf(c, write), Open: fmt.Sprintf(c, publish), Add: "true", Remove: "true"}
		}
	}
	originals := map[string]string{"place": "target_places", "region": "target_regions", "collection": "target_collections", "course": "segments", "segment": "segments", "route_publication": "route_course_publications"}
	// Whoever binds a role to an object opens it for the holders of the role, so it must be his to open (userCanManageGovernanceBindingTarget).
	binding := func(a string) rule {
		r := via("governance_scopes", "scope_id", scope)(a)
		rights := []string{admin, accesssql.GovernanceTargetOwnerSQL(a+".target_kind", a+".target_id", true) + " = " + me}
		for _, k := range []string{"place", "region", "collection"} {
			rights = append(rights, "("+a+".target_kind = "+accesssql.TargetKindLiteral(k)+" AND "+permitted("manage_roles", k, a+".target_id")+")")
		}
		r.Open = "(" + strings.Join(rights, " OR ") + ")"
		r.Add = "(" + r.Open + " AND " + a + ".created_by = " + me + ")"
		r.Content = []string{"source", "binding_reason", "audit_event_id", "metadata"}
		r.Closing = map[string]string{
			"revoked_at":        "OLD.revoked_at IS NULL AND NEW.revoked_at IS NOT NULL",
			"valid_from":        "NEW.valid_from IS NOT NULL AND (OLD.valid_from IS NULL OR NEW.valid_from > OLD.valid_from)",
			"valid_until":       "NEW.valid_until IS NOT NULL AND (OLD.valid_until IS NULL OR NEW.valid_until < OLD.valid_until)",
			"permissions_scope": "OLD.permissions_scope = 'full'",
		}
		r.Remove = "true" // on top of the right to change the scope
		r.Fixed = []string{"id", "scope_id", "target_kind", "target_id", "created_by", "created_at"}
		return r
	}
	// Members meant for the keeper alone stay with those who keep the collection.
	member := func(a string) rule {
		c := sharedObject("collection")("p")
		q := "EXISTS (SELECT FROM target_collections p WHERE p.id = " + a + ".collection_id AND %s)"
		return rule{Read: "(" + fmt.Sprintf(q, "("+a+".membership_visibility <> 'owner_only' AND "+c.Read+" OR "+c.Write+")") + ")", Write: "(" + fmt.Sprintf(q, c.Write) + ")",
			// What only the keeper sees is shown by whoever may open the collection or has added it.
			Open: "(" + a + ".added_by = " + me + " OR " + fmt.Sprintf(q, c.Open) + ")", Add: "true", Remove: "true",
			Content: []string{"member_ref", "binding_mode", "pinned_target_version_id", "pinned_snapshot_id", "member_owner_scope", "origin_key",
				"role", "sort_order", "display_name_override", "metadata", "valid_from", "valid_until", "removed_at"},
			Closing: map[string]string{"membership_visibility": "NEW.membership_visibility = 'owner_only'"},
			Fixed:   []string{"id", "collection_id", "member_id", "member_kind", "member_visibility_snapshot", "added_by", "added_at"}}
	}
	bySegment := via("segments", "segment_id", segment)

	tables := map[string]object{
		"segments":                                       segment,
		"segment_versions":                               bySegment,
		"course_version_controls":                        bySegment,
		"checkpoint_course_projection":                   bySegment,
		"segment_version_revisions":                      record(bySegment),
		"segment_zone_confirmations":                     bySegment,
		"segment_leaderboard_equivalence_groups":         bySegment,
		"segments_legacy_sub_type_hints":                 bySegment,
		"segment_recalculation_segment_state":            bySegment,
		"segment_recalculation_runs":                     via("segments", "segment_id", segment, "actor_user_id"),
		"segment_leaderboard_equivalence_group_versions": via("segment_leaderboard_equivalence_groups", "group_id", bySegment),
		"target_places":                                  sharedObject("place"),
		"target_regions":                                 sharedObject("region"),
		"target_collections":                             sharedObject("collection"),
		"target_collection_members":                      member,
		"target_object_search_projection":                copyOf("object_kind", "object_id", map[string]object{"place": sharedObject("place"), "region": sharedObject("region")}, originals),
		"target_collection_summary_projection":           via("target_collections", "collection_id", sharedObject("collection")),
		"target_course_eligibility_projection":           copyOf("target_kind", "target_id", map[string]object{"segment": segment}, originals),
		"target_overlay_summary_projection": func(a string) rule { // numbers from the notes of all accounts; only the application's own step for them writes it
			r := copyOf("overlay_subject_kind", "subject_id", map[string]object{"course": segment, "route_publication": publication, "place": sharedObject("place"), "region": sharedObject("region"), "collection": sharedObject("collection")}, originals)(a)
			r.Write = "false"
			return r
		},
		"target_user_content":          overlay("user_id"),
		"target_activity_observations": overlay("user_id"),
		"target_reports":               report,
		"target_report_status_events":  record(via("target_reports", "report_id", report, "actor_user_id")),
		"target_change_events":         only("actor_user_id", "before_snapshot_id", "after_snapshot_id"),
		"target_revision_snapshots":    only("created_by"),
		"governance_scopes":            scope,
		"governance_actor_roles": func(a string) rule {
			r := via("governance_scopes", "scope_id", scope, "actor_user_id")(a)
			r.Fixed = []string{"id", "scope_id", "actor_type", "actor_user_id", "actor_ref", "created_by", "created_at"}
			r.Write += " AND (EXISTS (SELECT FROM governance_scopes s WHERE s.id = " + a + ".scope_id AND " + accesssql.GovernanceScopeOwnerSQL("s") + " = " + me + ") OR (" + a + ".created_by = " + me + " AND " + a + ".actor_user_id IS DISTINCT FROM " + me + " AND NOT 'manage_roles' = ANY(" + a + ".permissions)))"
			r.Add = a + ".created_by = " + me
			return r
		},
		"governance_scope_target_bindings": binding,
		"governance_actor_target_projection": func(a string) rule { // the effect of roles and bindings; only the database itself writes it
			r := via("governance_scopes", "scope_id", scope, "actor_user_id")(a)
			r.Write = "false"
			return r
		},
		"object_access_scopes": func(a string) rule {
			own := fmt.Sprintf("%[1]s.owner_user_id = %[2]s OR %[1]s.created_by = %[2]s OR %[3]s", a, me, admin)
			return rule{Read: "(" + own + " OR " + a + ".id = ANY(" + open + "))", Write: fmt.Sprintf("(%s.owner_user_id = %s OR %s)", a, me, admin), Fixed: []string{"id", "owner_kind", "owner_user_id", "created_by"}}
		},
		"object_access_grants": func(a string) rule {
			of := func(who string) string {
				return fmt.Sprintf("%s OR %s.access_scope_id IN (SELECT o.id FROM object_access_scopes o WHERE %s)", admin, a, who)
			}
			own, made := "o.owner_user_id = "+me, " OR o.created_by = "+me
			return rule{Read: fmt.Sprintf("(%[1]s OR %[2]s.principal_user_id = %[3]s OR %[4]s)", of(own+made), a, me, strings.ReplaceAll(elsewhere, "oag.", a+".")), Write: "(" + of(own) + ")",
				Fixed: []string{"id", "access_scope_id", "principal_kind", "principal_user_id", "principal_ref", "link_token_hash"}}
		},
		"planned_route_snapshots": snapshot,
		"route_profile_snapshots": via("planned_route_snapshots", "route_snapshot_id", snapshot),
		"route_publication_privacy_reviews": via("planned_route_snapshots", "route_snapshot_id", func(a string) rule {
			r := "(" + a + ".user_id = " + me + " OR " + admin + ")"
			return rule{Read: r, Write: r}
		}),
		"route_course_publications": publication,
		"route_course_profile_projection": func(a string) rule {
			own := "EXISTS (SELECT FROM planned_route_snapshots p WHERE p.id = " + a + ".route_snapshot_id AND p.user_id = " + me + ") OR " + admin
			pub := publication("pub")
			course := "(" + a + ".subject_kind = 'published_course' AND EXISTS (SELECT FROM route_course_publications pub WHERE pub.id = " + a + ".publication_id AND pub.course_segment_id = " + a + ".subject_id AND pub.route_snapshot_id = " + a + ".route_snapshot_id AND %s))"
			return rule{Read: "(" + own + " OR " + fmt.Sprintf(course, pub.Read) + ")", Write: "(" + own + " OR " + fmt.Sprintf(course, pub.Write) + ")", Open: "(" + own + " OR " + fmt.Sprintf(course, pub.Open) + ")"}
		},
		"route_course_relationships": func(a string) rule {
			p := publication("p")
			end := func(column, condition string) string {
				return "EXISTS (SELECT FROM route_course_publications p WHERE p.id = " + a + "." + column + " AND " + condition + ")"
			}
			return rule{
				Read:  "(" + a + ".actor_user_id = " + me + " OR " + end("source_publication_id", p.Read) + " OR " + end("target_publication_id", p.Read) + ")",
				Write: "(" + end("source_publication_id", p.Write) + " AND " + end("target_publication_id", p.Write) + ")",
				Open:  "(" + end("source_publication_id", p.Open) + " AND " + end("target_publication_id", p.Open) + ")",
				Add:   "true", Remove: "true", Content: []string{"metadata", "relation_type"},
			}
		},
		"route_publication_events": only("actor_user_id"),
		"route_relationships": func(a string) rule {
			mine := func(column string) string {
				return "EXISTS (SELECT FROM planned_routes r WHERE r.id = " + a + "." + column + " AND r.user_id = " + me + ")"
			}
			return rule{
				Read:  "(" + a + ".actor_user_id = " + me + " OR " + admin + " OR " + mine("source_route_id") + " OR " + mine("target_route_id") + ")",
				Write: "(" + admin + " OR (" + mine("source_route_id") + " AND " + mine("target_route_id") + "))",
			}
		},
	}
	texts := map[string]rule{}
	plain := func(s string) string { return strings.Join(strings.Fields(s), " ") }
	for table, o := range tables {
		r := o("t")
		// Derived rows distinguish initial keys from editable payload.
		switch table {
		case "checkpoint_course_projection":
			r.Initial = strings.Fields("segment_id active_segment_version_id")
			r.Check = "EXISTS (SELECT FROM segment_versions v WHERE v.id=t.active_segment_version_id AND v.segment_id=t.segment_id)"
			r.Content = []string{"control_count", "required_control_count", "max_hit_radius_m", "display_bounds", "control_summary", "control_map_features"}
		case "course_version_controls":
			r.Initial = strings.Fields("id segment_id segment_version_id sequence_index")
			r.Content = []string{"label", "role", "primitive", "geometry_shape", "geom", "hit_radius_m", "area_radius_m", "required"}
		case "route_course_profile_projection":
			r.Initial = strings.Fields("subject_kind subject_id subject_version_id subject_version_key publication_id route_snapshot_id profile_snapshot_id source_hash generated_at")
			r.Original = `CASE WHEN t.subject_kind='planned_route_snapshot' THEN '{"visibility":"private"}'::jsonb
                ELSE (SELECT jsonb_build_object('visibility',p.visibility_snapshot,'access_scope_id',p.access_scope_id_snapshot)
                    FROM route_course_publications p WHERE p.id=t.publication_id) END`
			r.Content = []string{"sport_type", "sub_type", "is_electric", "is_indoor", "is_virtual", "is_commute", "distance_m", "elevation_gain_m", "elevation_loss_m",
				"sac_max_rank", "sac_dominant_rank", "sac_weighted_mean_rank", "mtb_max_rank", "mtb_dominant_rank", "mtb_weighted_mean_rank",
				"via_ferrata_max_rank", "via_ferrata_dominant_rank", "via_ferrata_weighted_mean_rank", "forest_pct", "protected_pct", "primary_surface", "primary_way_type"}
			r.Scope = ownedScope("t.access_scope_id", "(SELECT c.actor_user_id FROM route_course_publications c WHERE c.id = t.publication_id)")
		case "route_course_relationships":
			r.Initial = strings.Fields("id source_publication_id target_publication_id source_course_segment_id source_course_segment_version_id target_course_segment_id target_course_segment_version_id actor_user_id operation_id operation_input_hash")
		case "segment_leaderboard_equivalence_group_versions":
			r.Initial = strings.Fields("group_id segment_version_id leaderboard_surface")
			r.Content = []string{"join_reason"}
		case "segment_leaderboard_equivalence_groups":
			r.Initial = strings.Fields("id segment_id change_key policy_key policy_version created_by")
			r.Content = []string{"reason", "metadata", "equivalence_kind"}
		case "segment_recalculation_runs":
			r.Initial = strings.Fields("id segment_id actor_user_id operation_key_hash idempotency_key generation requested_from_at requested_until_at")
			r.Content = []string{"reason", "metadata", "total_activities", "processed_activities", "superseded_efforts", "inserted_efforts", "failed_activities"}
		case "segment_version_revisions":
			r.Initial = strings.Fields("id segment_id actor_user_id operation reason snapshot_schema_key snapshot_schema_version before_snapshot after_snapshot before_snapshot_sha256 after_snapshot_sha256 affected_from_at affected_until_at recalculation_run_id rollback_of_revision_id operation_input_hash target_version_id expected_before_snapshot_sha256")
		case "segment_versions":
			r.Closing = map[string]string{"eligibility_visibility": "NEW.eligibility_visibility = 'private'"}
			r.Initial = strings.Fields("id segment_id version_number valid_from created_by matching_contract_key matching_contract_version valid_from_at valid_until_at validity_basis published_at")
			r.Content = []string{"change_note", "track", "start_point", "end_point", "eligibility_segment_type", "eligibility_sport_group",
				"eligibility_allowed_predicates", "eligibility_allowed_predicates_set", "eligibility_bidirectional", "eligibility_elevation_kind", "segment_type_meta", "reversed"}
		case "segment_zone_confirmations":
			r.Initial = strings.Fields("segment_id segment_version_id confirmed_by")
		case "segments_legacy_sub_type_hints":
			r.Initial = []string{"segment_id"}
			r.Content = []string{"original_sport_types", "original_sub_types"}
		case "segment_recalculation_segment_state":
			r.Initial = []string{"segment_id"}
		case "target_collection_members":
			r.Initial = r.Fixed
			r.Add = "t.added_by=" + me
		case "target_collection_summary_projection":
			r.Write = "false"
			r.Content = []string{"name", "collection_kind", "owner_member_count", "owner_counts_by_kind", "owner_counts_by_role"}
			r.Scope = ownedScope("t.access_scope_id", accesssql.GovernanceTargetOwnerSQL("'collection'", "t.collection_id", false))
		case "target_course_eligibility_projection":
			r.Write = "false"
			r.Content = []string{"compatibility_preset", "activity_group", "leaderboard_partition_template", "deny_reason_code"}
		case "target_object_search_projection":
			r.Initial = strings.Fields("object_id object_kind")
			r.Original = `CASE t.object_kind WHEN 'place' THEN (SELECT to_jsonb(p) FROM target_places p WHERE p.id=t.object_id)
				WHEN 'region' THEN (SELECT to_jsonb(p) FROM target_regions p WHERE p.id=t.object_id) END`
			r.Content = []string{"name", "object_subkind", "geom", "bounds", "centroid", "external_ref_kind"}
			r.Scope = ownedScope("t.access_scope_id", accesssql.GovernanceTargetOwnerSQL("t.object_kind", "t.object_id", false))
		case "target_report_status_events":
			r.Initial = strings.Fields("id report_id actor_user_id status reason")
			r.Add = "t.actor_user_id=" + me
		}
		r.Original, r.Check = plain(r.Original), plain(r.Check)
		r.Read, r.Write, r.Open, r.Add, r.Remove = plain(r.Read), plain(r.Write), plain(r.Open), plain(r.Add), plain(r.Remove)
		texts[table] = r
	}
	return json.Marshal(texts)
}
