package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/skadia-app/skadia/services/api/internal/agent"
	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/model"
)

func insertGearWithAttrsAndReview(t *testing.T, fx gearToolFixture, name, typeKey, scope, review string, attrs map[string]any) string {
	t.Helper()
	attrsJSON, err := json.Marshal(attrs)
	if err != nil {
		t.Fatal(err)
	}
	var id string
	if err := fx.pool.QueryRow(t.Context(), `
		INSERT INTO gear (user_id, name, type, scope, status, review_status, attributes)
		VALUES ($1, $2, $3, $4, 'active', $5, $6::jsonb)
		RETURNING id::text`,
		fx.userID, name, typeKey, scope, review, string(attrsJSON),
	).Scan(&id); err != nil {
		t.Fatalf("insert gear: %v", err)
	}
	return id
}

func runConfirmedGearMetadataUpdate(t *testing.T, envelope *ExecutionEnvelope, userID, callID, args string) (any, *PreparedAction, error) {
	t.Helper()
	ctx := t.Context()
	sess := uuid.NewString()
	prepared, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
		Caller: CallerContext{Access: agent.Assistant()},
		UserID: userID, SessionID: sess, ToolCallID: callID,
		ToolName: "update_gear_metadata", Args: json.RawMessage(args),
	})
	if err != nil {
		return nil, nil, err
	}
	confirmEnvelopeTool(t, envelope, sess, callID)
	res, err := envelope.ExecuteConfirmedAction(ctx, prepared.ActionID, userID)
	return res, prepared, err
}

func TestUpdateGearMetadataLegacyKeepsSerialAndOtherAttributes(t *testing.T) {
	fx := newGearToolFixture(t)
	tankID := insertGearWithAttrsAndReview(t, fx, "Dive Tank", "dive_tank", "diving", "none", map[string]any{
		"serial_number": "SN-LEGACY-101",
		"material":      "steel",
		"volume":        map[string]any{"value": 10.0, "unit": "l"},
	})
	envelope := gearWriteEnvelope(t, fx, "update_gear_metadata")
	args := fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"volume":{"value":12,"unit":"l"}}}}`, tankID)

	_, prepared, err := runConfirmedGearMetadataUpdate(t, envelope, fx.userID, "legacy-vol", args)
	if err != nil {
		t.Fatalf("update failed: %v", err)
	}
	if strings.Contains(prepared.Summary, "SN-LEGACY-101") || strings.Contains(prepared.Summary, "steel") {
		t.Fatalf("summary leaked stored attribute value: %q", prepared.Summary)
	}
	previewRaw, _ := json.Marshal(prepared.Preview)
	if strings.Contains(string(previewRaw), "SN-LEGACY-101") || strings.Contains(string(previewRaw), "steel") {
		t.Fatalf("preview leaked stored attribute value: %s", previewRaw)
	}

	g, err := fx.db.GetGear(t.Context(), tankID)
	if err != nil {
		t.Fatal(err)
	}
	if g.Attributes["serial_number"] != "SN-LEGACY-101" {
		t.Fatalf("serial_number = %#v, want SN-LEGACY-101", g.Attributes["serial_number"])
	}
	if g.Attributes["material"] != "steel" {
		t.Fatalf("material = %#v, want steel", g.Attributes["material"])
	}
	vol, _ := g.Attributes["volume"].(map[string]any)
	if vol["value"] != float64(12) || vol["unit"] != "l" {
		t.Fatalf("volume = %#v, want {12, l}", g.Attributes["volume"])
	}
}

func TestUpdateGearMetadataProposalAfterTakeoverKeepsSerialAndRollsBackOnAuditError(t *testing.T) {
	fx := switchedGearToolFixture(t)
	ctx := t.Context()
	proposalID := insertGearWithAttrsAndReview(t, fx, "Proposed Tank", "dive_tank", "diving", "pending_review", map[string]any{
		"serial_number": "SN-PROP-202",
		"material":      "steel",
		"volume":        map[string]any{"value": 10.0, "unit": "l"},
	})
	envelope := gearWriteEnvelope(t, fx, "update_gear_metadata")

	// First: verify audit completion failure rolls back the gear change completely (same tx, no journal).
	exec := func(sql string) {
		t.Helper()
		if _, err := fx.pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE FUNCTION test_prop_audit_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 IF NEW.user_id='` + fx.userID + `' AND NEW.result_status='executed' THEN RAISE EXCEPTION 'audit write failed'; END IF;
 RETURN NEW; END $$`)
	exec(`CREATE TRIGGER test_prop_audit_fail BEFORE UPDATE ON agent_audit_log FOR EACH ROW EXECUTE FUNCTION test_prop_audit_fail()`)
	dropTrigger := func() {
		exec(`DROP TRIGGER IF EXISTS test_prop_audit_fail ON agent_audit_log`)
		exec(`DROP FUNCTION IF EXISTS test_prop_audit_fail`)
	}
	defer dropTrigger()

	args := fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"volume":{"value":15,"unit":"l"}}}}`, proposalID)
	if _, _, err := runConfirmedGearMetadataUpdate(t, envelope, fx.userID, "prop-rollback", args); err == nil {
		t.Fatal("expected audit failure error")
	}
	g, err := fx.db.GetGear(ctx, proposalID)
	if err != nil {
		t.Fatal(err)
	}
	if vol, _ := g.Attributes["volume"].(map[string]any); vol["value"] != float64(10) {
		t.Fatalf("proposal change was not rolled back on audit error: volume=%#v", g.Attributes["volume"])
	}
	if n := fx.journal(t, "edit"); n != 0 {
		t.Fatalf("proposal wrote %d journal edits, want 0", n)
	}

	// Now drop the trigger and apply the proposal update cleanly.
	dropTrigger()
	if _, _, err := runConfirmedGearMetadataUpdate(t, envelope, fx.userID, "prop-ok", args); err != nil {
		t.Fatalf("proposal update failed: %v", err)
	}
	g, err = fx.db.GetGear(ctx, proposalID)
	if err != nil {
		t.Fatal(err)
	}
	if g.Attributes["serial_number"] != "SN-PROP-202" || g.Attributes["material"] != "steel" {
		t.Fatalf("proposal lost attributes: %#v", g.Attributes)
	}
	if vol, _ := g.Attributes["volume"].(map[string]any); vol["value"] != float64(15) {
		t.Fatalf("proposal volume = %#v, want 15", g.Attributes["volume"])
	}
	if n := fx.journal(t, "edit"); n != 0 {
		t.Fatalf("proposal wrote %d journal edits, want 0", n)
	}
}

func TestUpdateGearMetadataNotesAllowedWithInvalidLegacyAttributeButAttributeChangesValidateAll(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := t.Context()
	secretOldVal := "OLD-SECRET-BAD-VAL-77"
	tankID := insertGearWithAttrsAndReview(t, fx, "Legacy Tank", "dive_tank", "diving", "none", map[string]any{
		"serial_number": "SN-OLD-303",
		"volume":        map[string]any{"value": 10.0, "unit": secretOldVal},
	})
	envelope := gearWriteEnvelope(t, fx, "update_gear_metadata")

	// Notes-only change succeeds despite invalid legacy attribute.
	notesArgs := fmt.Sprintf(`{"gear_id":"%s","fields":{"notes":"Fresh hydro check"}}`, tankID)
	if _, _, err := runConfirmedGearMetadataUpdate(t, envelope, fx.userID, "notes-only", notesArgs); err != nil {
		t.Fatalf("notes-only update on gear with invalid old attribute failed: %v", err)
	}
	g, err := fx.db.GetGear(ctx, tankID)
	if err != nil || g.Notes == nil || *g.Notes != "Fresh hydro check" {
		t.Fatalf("notes = %#v, err = %v", g.Notes, err)
	}

	// Updating any attribute validates the whole attribute set and never leaks stored value.
	attrArgs := fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"material":"steel"}}}`, tankID)
	_, err = envelope.PrepareAction(ctx, ConfirmableActionRequest{
		Caller: CallerContext{Access: agent.Assistant()},
		UserID: fx.userID, SessionID: uuid.NewString(), ToolCallID: "attr-fail",
		ToolName: "update_gear_metadata", Args: json.RawMessage(attrArgs),
	})
	inputErr, ok := errors.AsType[agent.ToolInputError](err)
	if !ok {
		t.Fatalf("err = %T (%v), want ToolInputError", err, err)
	}
	if !strings.Contains(inputErr.Error(), "volume") {
		t.Fatalf("error %q does not name failing key volume", inputErr.Error())
	}
	if strings.Contains(inputErr.Error(), secretOldVal) || strings.Contains(inputErr.Error(), "SN-OLD-303") {
		t.Fatalf("error leaked stored value: %q", inputErr.Error())
	}
}

func TestUpdateGearMetadataRefusesRejectedAndConvertedAfterTakeover(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := t.Context()
	rejectedID := insertGearWithAttrsAndReview(t, fx, "Rejected Tank", "dive_tank", "diving", "rejected", map[string]any{"material": "steel"})
	convertedID := insertGearWithAttrsAndReview(t, fx, "Converted Tank", "dive_tank", "diving", "converted", map[string]any{"material": "steel"})
	if res, err := fx.db.RunWorkshopTakeover(ctx, fx.userID, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v %v", res, err)
	}
	envelope := gearWriteEnvelope(t, fx, "update_gear_metadata")

	for name, id := range map[string]string{"rejected": rejectedID, "converted": convertedID} {
		args := fmt.Sprintf(`{"gear_id":"%s","fields":{"notes":"blocked"}}`, id)
		if _, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
			Caller: CallerContext{Access: agent.Assistant()},
			UserID: fx.userID, SessionID: uuid.NewString(), ToolCallID: "refuse-" + name,
			ToolName: "update_gear_metadata", Args: json.RawMessage(args),
		}); err == nil {
			t.Fatalf("%s gear accepted at prepare", name)
		}
		var notes *string
		if err := fx.pool.QueryRow(ctx, `SELECT notes FROM gear WHERE id = $1`, id).Scan(&notes); err != nil {
			t.Fatal(err)
		}
		if notes != nil {
			t.Fatalf("%s gear was modified: notes=%q", name, *notes)
		}
	}
}

func TestUpdateGearMetadataRefusesProposalRejectedAfterPrepare(t *testing.T) {
	fx := switchedGearToolFixture(t)
	ctx := t.Context()
	proposalID := insertGearWithAttrsAndReview(t, fx, "Proposed Tank", "dive_tank", "diving", "pending_review", map[string]any{"material": "steel"})
	envelope := gearWriteEnvelope(t, fx, "update_gear_metadata")
	sess, call := uuid.NewString(), "rejected-after-prepare"
	prepared, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
		Caller: CallerContext{Access: agent.Assistant()},
		UserID: fx.userID, SessionID: sess, ToolCallID: call, ToolName: "update_gear_metadata",
		Args: json.RawMessage(fmt.Sprintf(`{"gear_id":"%s","fields":{"notes":"blocked"}}`, proposalID)),
	})
	if err != nil {
		t.Fatalf("PrepareAction: %v", err)
	}
	tx, err := fx.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT set_config('skadia.workshop_projection_owner', $1, true)`, fx.userID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `UPDATE gear SET review_status = 'rejected' WHERE id = $1`, proposalID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	confirmEnvelopeTool(t, envelope, sess, call)
	if _, err := envelope.ExecuteConfirmedAction(ctx, prepared.ActionID, fx.userID); err == nil {
		t.Fatal("rejected proposal was updated")
	}
	var notes *string
	if err := fx.pool.QueryRow(ctx, `SELECT notes FROM gear WHERE id = $1`, proposalID).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	if notes != nil {
		t.Fatalf("rejected proposal was modified: notes=%q", *notes)
	}
}

func TestUpdateGearMetadataWorkshopKeepsSerialAndTemplateFieldsAndUpdatesSerialOnce(t *testing.T) {
	fx := switchedGearToolFixture(t)
	ctx := t.Context()

	// Create a template-backed workshop gear (apparel.jacket with removable_liner template field) + serial_number.
	view, err := fx.db.WorkshopView(ctx, fx.userID, database.WorkshopQuery{Section: "items", Limit: 20})
	if err != nil {
		t.Fatal(err)
	}
	createData, err := json.Marshal(map[string]any{
		"identity": map[string]any{
			"name":         "Shell Jacket",
			"typeKey":      "apparel.jacket",
			"templateKey":  "apparel",
			"serialNumber": "SN-WK-404",
			"attributes":   map[string]any{"apparel.removable_liner": "yes"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := database.WorkshopRequest{
		RequestID: uuid.NewString(),
		Revision:  view.Revision,
		Changes: []database.WorkshopChange{{
			Kind:   "create",
			At:     time.Now().UTC().Add(-time.Hour),
			Target: database.WorkshopRef{Kind: "gear", LocalRef: "jacket"},
			Data:   createData,
		}},
	}
	preview, err := fx.db.PreviewWorkshop(ctx, fx.userID, req)
	if err != nil {
		t.Fatalf("PreviewWorkshop: %v", err)
	}
	req.Digest = preview.Digest
	res, err := fx.db.CommitWorkshop(ctx, fx.userID, req)
	if err != nil {
		t.Fatalf("CommitWorkshop: %v", err)
	}
	jacketID := res.References["jacket"].ID

	envelope := gearWriteEnvelope(t, fx, "update_gear_metadata")

	// Update GTIN while preserving serial_number and template attribute apparel.removable_liner.
	args := fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"gtin":"96385074"}}}`, jacketID)
	if _, _, err := runConfirmedGearMetadataUpdate(t, envelope, fx.userID, "wk-gtin", args); err != nil {
		t.Fatalf("workshop gtin update: %v", err)
	}
	g, err := fx.db.GetGear(ctx, jacketID)
	if err != nil {
		t.Fatal(err)
	}
	if g.Attributes["serial_number"] != "SN-WK-404" || g.Attributes["apparel.removable_liner"] != "yes" || g.Attributes["gtin"] != "96385074" {
		t.Fatalf("workshop attributes after gtin update = %#v", g.Attributes)
	}

	// Unchanged update succeeds without creating a new journal entry.
	editsBefore := fx.journal(t, "edit")
	resUnchanged, _, err := runConfirmedGearMetadataUpdate(t, envelope, fx.userID, "wk-same", args)
	if err != nil {
		t.Fatalf("workshop unchanged update: %v", err)
	}
	if resUnchanged.(map[string]any)["unchanged"] != true {
		t.Fatalf("unchanged result = %#v, want unchanged=true", resUnchanged)
	}
	if editsAfter := fx.journal(t, "edit"); editsAfter != editsBefore {
		t.Fatalf("unchanged update created journal edit (%d -> %d)", editsBefore, editsAfter)
	}

	// Change serial_number: keeps other attributes, stores serial_number once, redacts from summary/preview/audit.
	newSerial := "SN-WK-NEW-999"
	serialArgs := fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"serial_number":"%s"}}}`, jacketID, newSerial)
	_, prepared, err := runConfirmedGearMetadataUpdate(t, envelope, fx.userID, "wk-serial", serialArgs)
	if err != nil {
		t.Fatalf("workshop serial update: %v", err)
	}
	if strings.Contains(prepared.Summary, newSerial) {
		t.Fatalf("summary leaked serial number: %q", prepared.Summary)
	}
	previewJSON, _ := json.Marshal(prepared.Preview)
	if strings.Contains(string(previewJSON), newSerial) {
		t.Fatalf("preview leaked serial number: %s", previewJSON)
	}
	auditID, err := parseActionID(prepared.ActionID)
	if err != nil {
		t.Fatal(err)
	}
	var auditArgs string
	if err := fx.pool.QueryRow(ctx, `SELECT args::text FROM agent_audit_log WHERE id = $1`, auditID).Scan(&auditArgs); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(auditArgs, newSerial) || !strings.Contains(auditArgs, "[redacted]") {
		t.Fatalf("audit args leaked serial number or missed redaction: %s", auditArgs)
	}

	// Check stored identity in workshop journal: serialNumber is set, attributes does NOT duplicate serial_number.
	var journalSerial string
	var hasAttrSerial bool
	if err := fx.pool.QueryRow(ctx, `
		SELECT COALESCE(payload->'identity'->>'serialNumber', ''),
		       (payload->'identity'->'attributes' ? 'serial_number')
		FROM workshop_operations
		WHERE user_id = $1 AND kind = 'edit' AND target_id = $2
		ORDER BY sequence DESC LIMIT 1`, fx.userID, jacketID).Scan(&journalSerial, &hasAttrSerial); err != nil {
		t.Fatal(err)
	}
	if journalSerial != newSerial || hasAttrSerial {
		t.Fatalf("journal serialNumber=%q duplicatedInAttrs=%v, want %q/false", journalSerial, hasAttrSerial, newSerial)
	}
	g, err = fx.db.GetGear(ctx, jacketID)
	if err != nil {
		t.Fatal(err)
	}
	if g.Attributes["serial_number"] != newSerial || g.Attributes["apparel.removable_liner"] != "yes" || g.Attributes["gtin"] != "96385074" {
		t.Fatalf("projected attributes = %#v", g.Attributes)
	}
}

func TestUpdateGearMetadataMergesConcurrentAppChangesBeforeConfirmation(t *testing.T) {
	for _, workshopMode := range []bool{false, true} {
		t.Run(fmt.Sprintf("workshop=%t", workshopMode), func(t *testing.T) {
			fx := newGearToolFixture(t)
			ctx := t.Context()
			tankID := insertGearWithAttrsAndReview(t, fx, "Tank Alpha", "dive_tank", "diving", "none", map[string]any{
				"serial_number": "SN-CONC-505",
				"material":      "steel",
				"volume":        map[string]any{"value": 10.0, "unit": "l"},
			})
			if workshopMode {
				if res, err := fx.db.RunWorkshopTakeover(ctx, fx.userID, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
					t.Fatalf("takeover: %+v %v", res, err)
				}
			}
			envelope := gearWriteEnvelope(t, fx, "update_gear_metadata")
			sess, call := uuid.NewString(), "concurrent-vol"
			args := fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"volume":{"value":15,"unit":"l"}}}}`, tankID)
			prepared, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
				Caller: CallerContext{Access: agent.Assistant()},
				UserID: fx.userID, SessionID: sess, ToolCallID: call,
				ToolName: "update_gear_metadata", Args: json.RawMessage(args),
			})
			if err != nil {
				t.Fatalf("PrepareAction: %v", err)
			}

			// Before confirmation, the app renames the gear and changes both material and volume.
			newName := "Tank Renamed"
			if _, err := fx.db.UpdateGear(ctx, tankID, &model.GearUpdate{
				Name: &newName,
				Attributes: map[string]any{
					"serial_number": "SN-CONC-505",
					"material":      "aluminum",
					"volume":        map[string]any{"value": 12.0, "unit": "l"},
				},
			}); err != nil {
				t.Fatalf("app UpdateGear: %v", err)
			}

			confirmEnvelopeTool(t, envelope, sess, call)
			if _, err := envelope.ExecuteConfirmedAction(ctx, prepared.ActionID, fx.userID); err != nil {
				t.Fatalf("ExecuteConfirmedAction: %v", err)
			}

			g, err := fx.db.GetGear(ctx, tankID)
			if err != nil {
				t.Fatal(err)
			}
			if g.Name != "Tank Renamed" {
				t.Fatalf("name = %q, want Tank Renamed", g.Name)
			}
			if g.Attributes["material"] != "aluminum" {
				t.Fatalf("material = %#v, want aluminum (app change preserved)", g.Attributes["material"])
			}
			if g.Attributes["serial_number"] != "SN-CONC-505" {
				t.Fatalf("serial_number = %#v, want SN-CONC-505", g.Attributes["serial_number"])
			}
			if vol, _ := g.Attributes["volume"].(map[string]any); vol["value"] != float64(15) {
				t.Fatalf("volume = %#v, want confirmed 15", g.Attributes["volume"])
			}
		})
	}
}

func TestUpdateGearMetadataApprovedProposalBeforeExecuteUsesWorkshopJournal(t *testing.T) {
	fx := switchedGearToolFixture(t)
	ctx := t.Context()

	var docID string
	if err := fx.pool.QueryRow(ctx, `
		INSERT INTO gear_documents (user_id, doc_type, original_filename, content_type, file_size_bytes)
		VALUES ($1, 'receipt', 'tank.pdf', 'application/pdf', 100)
		RETURNING id::text`, fx.userID).Scan(&docID); err != nil {
		t.Fatal(err)
	}
	var tankID string
	if err := fx.pool.QueryRow(ctx, `
		INSERT INTO gear (user_id, name, type, scope, status, review_status, source_document_id, attributes)
		VALUES ($1, 'Pending Tank', 'dive_tank', 'diving', 'active', 'pending_review', $2::uuid, '{"serial_number":"SN-APPR-606","material":"steel"}')
		RETURNING id::text`, fx.userID, docID).Scan(&tankID); err != nil {
		t.Fatal(err)
	}

	envelope := gearWriteEnvelope(t, fx, "update_gear_metadata")
	sess, call := uuid.NewString(), "approve-before-exec"
	args := fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"volume":{"value":12,"unit":"l"}}}}`, tankID)
	prepared, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
		Caller: CallerContext{Access: agent.Assistant()},
		UserID: fx.userID, SessionID: sess, ToolCallID: call,
		ToolName: "update_gear_metadata", Args: json.RawMessage(args),
	})
	if err != nil {
		t.Fatalf("PrepareAction: %v", err)
	}

	// Approve the proposal in the workshop before executing the confirmed chat action.
	if _, err := fx.db.UpdateGearReviewStatus(ctx, tankID, fx.userID, "confirmed"); err != nil {
		t.Fatalf("approve proposal: %v", err)
	}

	confirmEnvelopeTool(t, envelope, sess, call)
	if _, err := envelope.ExecuteConfirmedAction(ctx, prepared.ActionID, fx.userID); err != nil {
		t.Fatalf("ExecuteConfirmedAction after approval: %v", err)
	}
	if n := fx.journal(t, "edit"); n != 1 {
		t.Fatalf("journal edits = %d, want 1", n)
	}
	g, err := fx.db.GetGear(ctx, tankID)
	if err != nil {
		t.Fatal(err)
	}
	if g.Attributes["serial_number"] != "SN-APPR-606" || g.Attributes["material"] != "steel" {
		t.Fatalf("attributes = %#v", g.Attributes)
	}
	if vol, _ := g.Attributes["volume"].(map[string]any); vol["value"] != float64(12) {
		t.Fatalf("volume = %#v, want 12", g.Attributes["volume"])
	}
}

func TestUpdateGearMetadataWorkshopRetryAfterAuditFailAndConversionCountsAsSingleSuccess(t *testing.T) {
	fx := switchedGearToolFixture(t)
	ctx := t.Context()

	exec := func(sql string) {
		t.Helper()
		if _, err := fx.pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	markConverted := func(gearID string) {
		t.Helper()
		if err := fx.db.WithUserTx(ctx, fx.userID, func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `SELECT set_config('skadia.workshop_projection_owner', $1, true)`, fx.userID); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `UPDATE gear SET review_status = 'converted' WHERE id = $1 AND user_id = $2`, gearID, fx.userID)
			return err
		}); err != nil {
			t.Fatalf("mark converted: %v", err)
		}
	}

	t.Run("conversion between attempt 1 and attempt 2 of same call succeeds once", func(t *testing.T) {
		created, err := fx.db.CreateGear(ctx, fx.userID, &model.GearCreate{
			Name:       "Journal Tank",
			Type:       "dive_tank",
			Attributes: map[string]any{"serial_number": "SN-RETRY-708", "material": "steel"},
		})
		if err != nil {
			t.Fatal(err)
		}

		// Fail only the first audit completion UPDATE so ExecuteConfirmedAction
		// retries attempt 2 after the gear is converted.
		exec(`CREATE SEQUENCE test_gear_retry_seq`)
		exec(`CREATE FUNCTION test_gear_retry_fail_once() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 IF NEW.user_id='` + fx.userID + `' AND NEW.result_status='executed' AND nextval('test_gear_retry_seq')=1 THEN
   RAISE EXCEPTION 'simulated audit completion failure';
 END IF;
 RETURN NEW; END $$`)
		exec(`CREATE TRIGGER test_gear_retry_fail BEFORE UPDATE ON agent_audit_log FOR EACH ROW EXECUTE FUNCTION test_gear_retry_fail_once()`)
		defer func() {
			exec(`DROP TRIGGER IF EXISTS test_gear_retry_fail ON agent_audit_log`)
			exec(`DROP FUNCTION IF EXISTS test_gear_retry_fail_once`)
			exec(`DROP SEQUENCE IF EXISTS test_gear_retry_seq`)
		}()

		orig := UpdateGearMetadataTool()
		wrapped := *orig
		attempts := 0
		wrapped.ExecuteWrite = func(callCtx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
			attempts++
			res, err := orig.ExecuteWrite(callCtx, deps, userID, args)
			if err == nil && attempts == 1 {
				// Convert the gear right after attempt 1 commits its journal
				// entry and before the audit UPDATE rolls back.
				markConverted(created.ID)
			}
			return res, err
		}
		reg := NewRegistry()
		reg.Register(&wrapped)
		deps := actionDeps(t, fx.db, fx.userID)
		deps.Access = grantedAccess("update_gear_metadata")
		envelope := NewExecutionEnvelope(reg, deps)

		editsBefore := fx.journal(t, "edit")
		args := fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"volume":{"value":12,"unit":"l"}}}}`, created.ID)
		if _, _, err := runConfirmedGearMetadataUpdate(t, envelope, fx.userID, "retry-conv", args); err != nil {
			t.Fatalf("retry after conversion failed: %v", err)
		}
		if attempts != 2 {
			t.Fatalf("ExecuteWrite attempts = %d, want 2", attempts)
		}
		if got := fx.journal(t, "edit") - editsBefore; got != 1 {
			t.Fatalf("journal edits added = %d, want 1", got)
		}
	})

	t.Run("third completion attempt succeeds after two audit failures", func(t *testing.T) {
		created, err := fx.db.CreateGear(ctx, fx.userID, &model.GearCreate{
			Name:       "Attempt Three Tank",
			Type:       "dive_tank",
			Attributes: map[string]any{"material": "steel"},
		})
		if err != nil {
			t.Fatal(err)
		}
		// Fail attempts 1 and 2 of the audit completion UPDATE; attempt 3 succeeds.
		exec(`CREATE SEQUENCE test_gear_retry3_seq`)
		exec(`CREATE FUNCTION test_gear_retry_fail_twice() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 IF NEW.user_id='` + fx.userID + `' AND NEW.result_status='executed' AND nextval('test_gear_retry3_seq')<=2 THEN
   RAISE EXCEPTION 'simulated audit completion failure';
 END IF;
 RETURN NEW; END $$`)
		exec(`CREATE TRIGGER test_gear_retry3_fail BEFORE UPDATE ON agent_audit_log FOR EACH ROW EXECUTE FUNCTION test_gear_retry_fail_twice()`)
		defer func() {
			exec(`DROP TRIGGER IF EXISTS test_gear_retry3_fail ON agent_audit_log`)
			exec(`DROP FUNCTION IF EXISTS test_gear_retry_fail_twice`)
			exec(`DROP SEQUENCE IF EXISTS test_gear_retry3_seq`)
		}()

		editsBefore := fx.journal(t, "edit")
		envelope := gearWriteEnvelope(t, fx, "update_gear_metadata")
		args := fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"volume":{"value":15,"unit":"l"}}}}`, created.ID)
		if _, _, err := runConfirmedGearMetadataUpdate(t, envelope, fx.userID, "retry-attempt3", args); err != nil {
			t.Fatalf("attempt 3 update failed: %v", err)
		}
		if got := fx.journal(t, "edit") - editsBefore; got != 1 {
			t.Fatalf("journal edits added = %d, want 1", got)
		}
	})

	t.Run("cross-call replay with same workshop request cause succeeds after conversion", func(t *testing.T) {
		created, err := fx.db.CreateGear(ctx, fx.userID, &model.GearCreate{
			Name:       "Cross-Call Tank",
			Type:       "dive_tank",
			Attributes: map[string]any{"material": "steel"},
		})
		if err != nil {
			t.Fatal(err)
		}
		editsBefore := fx.journal(t, "edit")
		cause := "assistant-action:999999"
		patch := database.GearMetadataPatch{AttributeChanges: map[string]any{"volume": map[string]any{"value": 15.0, "unit": "l"}}}
		if err := fx.db.WithUserTx(ctx, fx.userID, func(tx pgx.Tx) error {
			_, err := fx.db.ApplyGearMetadataPatchAssistant(database.WithWorkshopRequest(ctx, cause), tx, fx.userID, created.ID, patch)
			return err
		}); err != nil {
			t.Fatalf("attempt 1: %v", err)
		}
		markConverted(created.ID)
		if err := fx.db.WithUserTx(ctx, fx.userID, func(tx pgx.Tx) error {
			_, err := fx.db.ApplyGearMetadataPatchAssistant(database.WithWorkshopRequest(ctx, cause), tx, fx.userID, created.ID, patch)
			return err
		}); err != nil {
			t.Fatalf("attempt 2 after conversion failed: %v", err)
		}
		if got := fx.journal(t, "edit") - editsBefore; got != 1 {
			t.Fatalf("journal edits added = %d, want 1", got)
		}
	})
}

func TestUpdateGearMetadataWorkshopUnchangedRetryPreservesConcurrentAppChange(t *testing.T) {
	fx := switchedGearToolFixture(t)
	ctx := t.Context()
	created, err := fx.db.CreateGear(ctx, fx.userID, &model.GearCreate{
		Name:       "Unchanged Retry Tank",
		Type:       "dive_tank",
		Attributes: map[string]any{"serial_number": "SN-UNCH-1", "material": "steel"},
	})
	if err != nil {
		t.Fatal(err)
	}

	exec := func(sql string) {
		t.Helper()
		if _, err := fx.pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`CREATE SEQUENCE test_gear_unch_retry_seq`)
	exec(`CREATE FUNCTION test_gear_unch_retry_fail() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN
 IF NEW.user_id='` + fx.userID + `' AND NEW.result_status='executed' AND nextval('test_gear_unch_retry_seq')=1 THEN
   RAISE EXCEPTION 'simulated audit completion failure';
 END IF;
 RETURN NEW; END $$`)
	exec(`CREATE TRIGGER test_gear_unch_retry_fail BEFORE UPDATE ON agent_audit_log FOR EACH ROW EXECUTE FUNCTION test_gear_unch_retry_fail()`)
	defer func() {
		exec(`DROP TRIGGER IF EXISTS test_gear_unch_retry_fail ON agent_audit_log`)
		exec(`DROP FUNCTION IF EXISTS test_gear_unch_retry_fail`)
		exec(`DROP SEQUENCE IF EXISTS test_gear_unch_retry_seq`)
	}()

	orig := UpdateGearMetadataTool()
	wrapped := *orig
	attempts := 0
	wrapped.ExecuteWrite = func(callCtx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
		attempts++
		res, err := orig.ExecuteWrite(callCtx, deps, userID, args)
		if err == nil && attempts == 1 {
			// Attempt 1 found the gear already matching "steel" (unchanged).
			// Before attempt 2 retries audit completion, the app changes the same key.
			if _, updErr := fx.db.UpdateGear(ctx, created.ID, &model.GearUpdate{
				Attributes: map[string]any{"serial_number": "SN-UNCH-1", "material": "aluminum"},
			}); updErr != nil {
				t.Fatalf("concurrent app update: %v", updErr)
			}
		}
		return res, err
	}
	reg := NewRegistry()
	reg.Register(&wrapped)
	deps := actionDeps(t, fx.db, fx.userID)
	deps.Access = grantedAccess("update_gear_metadata")
	envelope := NewExecutionEnvelope(reg, deps)

	args := fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"material":"steel"}}}`, created.ID)
	res, _, err := runConfirmedGearMetadataUpdate(t, envelope, fx.userID, "unch-retry", args)
	if err != nil {
		t.Fatalf("unchanged retry failed: %v", err)
	}
	if attempts != 2 {
		t.Fatalf("ExecuteWrite attempts = %d, want 2", attempts)
	}
	if m, _ := res.(map[string]any); m["status"] != "ok" || m["unchanged"] != true {
		t.Fatalf("result = %#v, want status=ok unchanged=true", res)
	}
	g, err := fx.db.GetGear(ctx, created.ID)
	if err != nil {
		t.Fatal(err)
	}
	if g.Attributes["material"] != "aluminum" {
		t.Fatalf("material = %#v, want app value aluminum preserved", g.Attributes["material"])
	}
}

func TestUpdateGearMetadataInputValidationAndCompatibility(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := t.Context()
	tankID := insertGearWithAttrsAndReview(t, fx, "Tank Val", "dive_tank", "diving", "none", map[string]any{
		"serial_number": "SN-VAL-808",
		"material":      "steel",
	})
	envelope := gearWriteEnvelope(t, fx, "update_gear_metadata")

	t.Run("blank or null serial_number points to gear page before confirmation", func(t *testing.T) {
		for _, val := range []string{`""`, `"   "`, `null`} {
			args := fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"serial_number":%s}}}`, tankID, val)
			_, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
				Caller: CallerContext{Access: agent.Assistant()},
				UserID: fx.userID, SessionID: uuid.NewString(), ToolCallID: "sn-" + uuid.NewString(),
				ToolName: "update_gear_metadata", Args: json.RawMessage(args),
			})
			inputErr, ok := errors.AsType[agent.ToolInputError](err)
			if !ok || !strings.Contains(inputErr.Error(), "gear page") {
				t.Fatalf("serial_number=%s: err = %T (%v), want ToolInputError pointing to gear page", val, err, err)
			}
		}
	})

	t.Run("empty key, null attribute value, blank name, empty attribute_changes fail before confirmation", func(t *testing.T) {
		for _, tc := range []struct {
			args       string
			wantSubstr string
		}{
			{fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"":"x"}}}`, tankID), "must not be empty"},
			{fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"   ":"x"}}}`, tankID), "must not be empty"},
			{fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"material":null}}}`, tankID), "material cannot be null"},
			{fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{}}}`, tankID), "must not be empty"},
			{fmt.Sprintf(`{"gear_id":"%s","fields":{"name":"   "}}`, tankID), "must not be empty"},
		} {
			_, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
				Caller: CallerContext{Access: agent.Assistant()},
				UserID: fx.userID, SessionID: uuid.NewString(), ToolCallID: "bad-" + uuid.NewString(),
				ToolName: "update_gear_metadata", Args: json.RawMessage(tc.args),
			})
			inputErr, ok := errors.AsType[agent.ToolInputError](err)
			if !ok || !strings.Contains(inputErr.Error(), tc.wantSubstr) {
				t.Fatalf("args=%s: err = %T (%v), want ToolInputError containing %q", tc.args, err, err, tc.wantSubstr)
			}
		}
	})

	t.Run("TAG_NOT_FOUND attribute key never triggers tag creation question", func(t *testing.T) {
		runtime := NewAgentToolRuntime(NewGateway(envelope.Registry, envelope.Deps))
		for _, args := range []string{
			fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"TAG_NOT_FOUND":"x"}}}`, tankID),
			fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"TAG_NOT_FOUND":null}}}`, tankID),
		} {
			res, err := runtime.Execute(ctx, agent.ToolRuntimeRequest{
				UserID:     fx.userID,
				SessionID:  uuid.NewString(),
				ToolCallID: "tag-key-" + uuid.NewString(),
				ToolName:   "update_gear_metadata",
				Args:       json.RawMessage(args),
			}, nil)
			if res.AskUser {
				t.Fatalf("args=%s unexpectedly triggered AskUser (code=%q question=%q)", args, res.QuestionCode, res.Question)
			}
			if _, ok := errors.AsType[agent.ToolInputError](err); !ok {
				t.Fatalf("args=%s err = %T (%v), want ToolInputError", args, err, err)
			}
			if err == nil || strings.Contains(err.Error(), "TAG_NOT_FOUND") || strings.Contains(res.Summary, "TAG_NOT_FOUND") {
				t.Fatalf("args=%s echoed TAG_NOT_FOUND: err=%v summary=%q", args, err, res.Summary)
			}
		}
	})

	t.Run("strict gear_id UUID validation rejects wrapped, urn, and unhyphenated forms and normalizes uppercase", func(t *testing.T) {
		noHyphens := strings.ReplaceAll(tankID, "-", "")
		for _, badID := range []string{"{" + tankID + "}", "x" + tankID + "y", "urn:uuid:" + tankID, noHyphens, "not-a-uuid"} {
			args := fmt.Sprintf(`{"gear_id":"%s","fields":{"notes":"blocked"}}`, badID)
			_, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
				Caller: CallerContext{Access: agent.Assistant()},
				UserID: fx.userID, SessionID: uuid.NewString(), ToolCallID: "bad-gear-" + uuid.NewString(),
				ToolName: "update_gear_metadata", Args: json.RawMessage(args),
			})
			if inputErr, ok := errors.AsType[agent.ToolInputError](err); !ok || !strings.Contains(inputErr.Error(), "UUID") {
				t.Fatalf("bad gear_id=%q: err = %T (%v), want UUID ToolInputError", badID, err, err)
			}
		}

		// Uppercase gear_id is normalized in bound args and found in the workshop.
		wkFx := switchedGearToolFixture(t)
		wkGear, err := wkFx.db.CreateGear(ctx, wkFx.userID, &model.GearCreate{
			Name:       "Upper Tank",
			Type:       "dive_tank",
			Attributes: map[string]any{"material": "steel"},
		})
		if err != nil {
			t.Fatal(err)
		}
		wkEnv := gearWriteEnvelope(t, wkFx, "update_gear_metadata")
		sess, call := uuid.NewString(), "upper-wk-gear"
		upperArgs := fmt.Sprintf(`{"gear_id":"%s","fields":{"notes":"Found in workshop"}}`, strings.ToUpper(wkGear.ID))
		prepared, err := wkEnv.PrepareAction(ctx, ConfirmableActionRequest{
			Caller: CallerContext{Access: agent.Assistant()},
			UserID: wkFx.userID, SessionID: sess, ToolCallID: call,
			ToolName: "update_gear_metadata", Args: json.RawMessage(upperArgs),
		})
		if err != nil {
			t.Fatalf("uppercase workshop gear_id PrepareAction: %v", err)
		}
		pending, lookupErr := wkEnv.Deps.Confirm.PendingAction(t.Context(), prepared.ActionID)
		if lookupErr != nil {
			t.Fatal(lookupErr)
		}
		if pending == nil {
			t.Fatal("missing pending confirmation for uppercase workshop gear_id")
		}
		var bound updateGearMetadataArgs
		if err := json.Unmarshal(pending.Args, &bound); err != nil {
			t.Fatal(err)
		}
		if bound.GearID != wkGear.ID {
			t.Fatalf("bound gear_id = %q, want canonical %q", bound.GearID, wkGear.ID)
		}
		confirmEnvelopeTool(t, wkEnv, sess, call)
		if _, err := wkEnv.ExecuteConfirmedAction(ctx, prepared.ActionID, wkFx.userID); err != nil {
			t.Fatalf("uppercase workshop gear_id ExecuteConfirmedAction: %v", err)
		}
		got, err := wkFx.db.GetGear(ctx, wkGear.ID)
		if err != nil || got.Notes == nil || *got.Notes != "Found in workshop" {
			t.Fatalf("workshop gear notes = %#v, err = %v", got.Notes, err)
		}
	})

	t.Run("completed serial update rejects reuse of same call ID with a different serial number", func(t *testing.T) {
		serialTankID := insertGearWithAttrsAndReview(t, fx, "Serial Tank", "dive_tank", "diving", "none", map[string]any{
			"serial_number": "SN-INIT-0",
		})
		sess, call := uuid.NewString(), "serial-reuse"
		argsA := fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"serial_number":"SN-COMPLETED-A"}}}`, serialTankID)
		prepA, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
			Caller: CallerContext{Access: agent.Assistant()},
			UserID: fx.userID, SessionID: sess, ToolCallID: call,
			ToolName: "update_gear_metadata", Args: json.RawMessage(argsA),
		})
		if err != nil {
			t.Fatalf("PrepareAction A: %v", err)
		}
		confirmEnvelopeTool(t, envelope, sess, call)
		if _, err := envelope.ExecuteConfirmedAction(ctx, prepA.ActionID, fx.userID); err != nil {
			t.Fatalf("ExecuteConfirmedAction A: %v", err)
		}

		argsB := fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"serial_number":"SN-COMPLETED-B"}}}`, serialTankID)
		if _, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
			Caller: CallerContext{Access: agent.Assistant()},
			UserID: fx.userID, SessionID: sess, ToolCallID: call,
			ToolName: "update_gear_metadata", Args: json.RawMessage(argsB),
		}); err == nil || !strings.Contains(err.Error(), "different tool or arguments") {
			t.Fatalf("PrepareAction B err = %v, want different tool or arguments", err)
		}
		g, err := fx.db.GetGear(ctx, serialTankID)
		if err != nil {
			t.Fatal(err)
		}
		if g.Attributes["serial_number"] != "SN-COMPLETED-A" {
			t.Fatalf("serial_number = %#v, want SN-COMPLETED-A unchanged", g.Attributes["serial_number"])
		}
	})

	t.Run("old fields.attributes payload is rejected at prepare and on open action execute", func(t *testing.T) {
		oldArgs := json.RawMessage(fmt.Sprintf(`{"gear_id":"%s","fields":{"attributes":{"volume":{"value":12,"unit":"l"}}}}`, tankID))
		if _, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
			Caller: CallerContext{Access: agent.Assistant()},
			UserID: fx.userID, SessionID: uuid.NewString(), ToolCallID: "old-prepare",
			ToolName: "update_gear_metadata", Args: oldArgs,
		}); err == nil {
			t.Fatal("PrepareAction accepted removed fields.attributes")
		} else if _, ok := errors.AsType[agent.ToolInputError](err); !ok {
			t.Fatalf("old fields.attributes err = %T (%v), want ToolInputError", err, err)
		}

		// Simulate an open pending action created by an old process before upgrade.
		sess, call := uuid.NewString(), "old-open-action"
		_, row, err := envelope.Deps.Audit.ClaimPending(ctx, database.AgentAuditRow{
			UserID: fx.userID, SessionID: sess, ToolCallID: call,
			ToolName: "update_gear_metadata", Args: oldArgs,
		})
		if err != nil {
			t.Fatal(err)
		}
		actionID := formatActionID(row.ID)
		if _, err := envelope.Deps.Confirm.Register(ctx, &agent.PendingConfirm{
			UserID: fx.userID, ActionID: actionID, SessionID: sess, ToolCallID: call,
			Tool: "update_gear_metadata", Args: oldArgs, Summary: "Old summary", ExpiresAt: time.Now().Add(time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		confirmEnvelopeTool(t, envelope, sess, call)
		if _, err := envelope.ExecuteConfirmedAction(ctx, actionID, fx.userID); err == nil {
			t.Fatal("ExecuteConfirmedAction accepted old open action with fields.attributes")
		}
		g, err := fx.db.GetGear(ctx, tankID)
		if err != nil {
			t.Fatal(err)
		}
		if g.Attributes["serial_number"] != "SN-VAL-808" {
			t.Fatalf("old action mutated gear: %#v", g.Attributes)
		}
	})

	t.Run("prepared fields.attribute_changes payload is rejected by reconstructed legacy schema", func(t *testing.T) {
		// Reconstructed copy of the pre-change update_gear_metadata input schema
		// (using fields.attributes with additionalProperties: false).
		reconstructedLegacyUpdateGearSchema := json.RawMessage(`{
			"type": "object",
			"properties": {
				"gear_id": {"type": "string", "minLength": 1},
				"fields": {
					"type": "object",
					"properties": {
						"name": {"type": "string", "minLength": 1},
						"brand": {"type": "string"},
						"model_name": {"type": "string"},
						"notes": {"type": "string"},
						"attributes": {"type": "object"}
					},
					"additionalProperties": false,
					"minProperties": 1
				}
			},
			"required": ["gear_id", "fields"],
			"additionalProperties": false
		}`)
		// Positive control: old valid payload passes the reconstructed schema.
		oldValidArgs := json.RawMessage(fmt.Sprintf(`{"gear_id":"%s","fields":{"attributes":{"material":"aluminum"}}}`, tankID))
		if err := validateArgs("update_gear_metadata", explained, reconstructedLegacyUpdateGearSchema, oldValidArgs); err != nil {
			t.Fatalf("positive control failed on reconstructed legacy schema: %v", err)
		}

		// Actually prepared new arguments from PrepareAction are rejected with a concrete field error.
		prep, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
			Caller: CallerContext{Access: agent.Assistant()},
			UserID: fx.userID, SessionID: uuid.NewString(), ToolCallID: "prep-new-for-legacy",
			ToolName: "update_gear_metadata",
			Args:     json.RawMessage(fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"material":"aluminum"}}}`, tankID)),
		})
		if err != nil {
			t.Fatalf("PrepareAction: %v", err)
		}
		pending, lookupErr := envelope.Deps.Confirm.PendingAction(t.Context(), prep.ActionID)
		if lookupErr != nil {
			t.Fatal(lookupErr)
		}
		if pending == nil {
			t.Fatal("missing pending confirmation for prepared args")
		}
		err = validateArgs("update_gear_metadata", explained, reconstructedLegacyUpdateGearSchema, pending.Args)
		inputErr, ok := errors.AsType[agent.ToolInputError](err)
		if !ok || inputErr.Error() != "fields contains an unknown field" {
			t.Fatalf("reconstructed legacy schema err = %T (%v), want ToolInputError(%q)", err, err, "fields contains an unknown field")
		}
	})

	t.Run("declined, expired, revoked write right, and missing confirmation args make no changes", func(t *testing.T) {
		args := fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"material":"aluminum"}}}`, tankID)

		// Declined confirmation.
		sess1, call1 := uuid.NewString(), "decline-gear"
		prep1, err := envelope.PrepareAction(ctx, ConfirmableActionRequest{
			Caller: CallerContext{Access: agent.Assistant()},
			UserID: fx.userID, SessionID: sess1, ToolCallID: call1,
			ToolName: "update_gear_metadata", Args: json.RawMessage(args),
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := envelope.RecordDeclinedAction(ctx, prep1.ActionID, fx.userID, "declined"); err != nil {
			t.Fatal(err)
		}

		// Real expiry through GetActionStatus after the 5-minute deadline elapses.
		expEnv := gearWriteEnvelope(t, fx, "update_gear_metadata")
		sess2, call2 := uuid.NewString(), "expire-gear"
		prep2, err := expEnv.PrepareAction(ctx, ConfirmableActionRequest{
			UserID: fx.userID, SessionID: sess2, ToolCallID: call2,
			Caller:   CallerContext{Access: agent.Assistant(), Transport: "local_mcp"},
			ToolName: "update_gear_metadata", Args: json.RawMessage(args),
		})
		if err != nil {
			t.Fatal(err)
		}
		expEnv.Deps.Confirm = agent.NewConfirmationManager(time.Minute)
		expAuditID, err := parseActionID(prep2.ActionID)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := fx.pool.Exec(ctx, `UPDATE agent_audit_log SET requested_at = now() - interval '6 minutes' WHERE id = $1`, expAuditID); err != nil {
			t.Fatal(err)
		}
		status2, err := expEnv.GetActionStatus(ctx, prep2.ActionID, fx.userID)
		if err != nil || status2.Status != ActionStatusTimeout {
			t.Fatalf("expired action status = %+v, err = %v, want timeout", status2, err)
		}
		if res, err := expEnv.ExecuteConfirmedAction(ctx, prep2.ActionID, fx.userID); err != nil {
			t.Fatalf("expired action replay err = %v, want cached timeout status", err)
		} else if m, _ := res.(map[string]any); m["reason"] != "timeout" {
			t.Fatalf("expired action replay result = %#v, want timeout reason", res)
		}

		// Write right revoked before execute.
		revEnv := gearWriteEnvelope(t, fx, "update_gear_metadata")
		sess3, call3 := uuid.NewString(), "revoke-gear"
		prep3, err := revEnv.PrepareAction(ctx, ConfirmableActionRequest{
			Caller: CallerContext{Access: agent.Assistant()},
			UserID: fx.userID, SessionID: sess3, ToolCallID: call3,
			ToolName: "update_gear_metadata", Args: json.RawMessage(args),
		})
		if err != nil {
			t.Fatal(err)
		}
		confirmEnvelopeTool(t, revEnv, sess3, call3)
		revEnv.Deps.Access = grantedAccess()
		if _, err := revEnv.ExecuteConfirmedAction(ctx, prep3.ActionID, fx.userID); err == nil {
			t.Fatal("ExecuteConfirmedAction succeeded after write right was revoked")
		}

		// Missing confirmation args never fall back to audit row.Args and mark the audit row as error.
		missEnv := gearWriteEnvelope(t, fx, "update_gear_metadata")
		sess4, call4 := uuid.NewString(), "missing-confirm-args"
		_, row, err := missEnv.Deps.Audit.ClaimPending(ctx, database.AgentAuditRow{
			UserID: fx.userID, SessionID: sess4, ToolCallID: call4,
			ToolName: "update_gear_metadata", Args: json.RawMessage(args),
		})
		if err != nil {
			t.Fatal(err)
		}
		actionID4 := formatActionID(row.ID)
		if _, err := missEnv.Deps.Confirm.Register(ctx, &agent.PendingConfirm{
			UserID: fx.userID, ActionID: actionID4, SessionID: sess4, ToolCallID: call4,
			Tool: "update_gear_metadata", Args: nil, Summary: "Missing args", ExpiresAt: time.Now().Add(time.Minute),
		}); err != nil {
			t.Fatal(err)
		}
		confirmEnvelopeTool(t, missEnv, sess4, call4)
		if _, err := missEnv.ExecuteConfirmedAction(ctx, actionID4, fx.userID); err == nil {
			t.Fatal("ExecuteConfirmedAction fell back to audit row.Args when confirmation args were missing")
		}
		var missStatus string
		if err := fx.pool.QueryRow(ctx, `SELECT result_status FROM agent_audit_log WHERE id = $1`, row.ID).Scan(&missStatus); err != nil {
			t.Fatal(err)
		}
		if missStatus != string(ActionStatusError) {
			t.Fatalf("missing args audit result_status = %q, want %q", missStatus, ActionStatusError)
		}

		// Verify gear stayed completely untouched across all four cases.
		g, err := fx.db.GetGear(ctx, tankID)
		if err != nil {
			t.Fatal(err)
		}
		if g.Attributes["material"] != "steel" || g.Attributes["serial_number"] != "SN-VAL-808" {
			t.Fatalf("gear changed unexpectedly: %#v", g.Attributes)
		}
	})
}

func TestUpdateGearMetadataWorkshopValidationErrorHidesStoredValuesFromModelAndAudit(t *testing.T) {
	fx := newGearToolFixture(t)
	ctx := t.Context()
	sentinel := "STORED-SENTINEL-8842"

	tankID := insertGearWithAttrsAndReview(t, fx, "Sentinel Tank", "dive_tank", "diving", "none", map[string]any{
		"serial_number": "SN-SENTINEL-1",
		"volume":        map[string]any{"value": 10.0, "unit": sentinel},
	})
	if res, err := fx.db.RunWorkshopTakeover(ctx, fx.userID, database.WorkshopTakeoverOptions{}); err != nil || res.Outcome != database.WorkshopTakeoverActivated {
		t.Fatalf("takeover: %+v %v", res, err)
	}

	// Direct boundary check: a WorkshopInvalidError carrying the stored sentinel
	// is translated to a fixed, value-free error before leaving the tool layer.
	_, directErr := fx.db.UpdateGear(ctx, tankID, &model.GearUpdate{
		Attributes: map[string]any{
			"serial_number": "SN-SENTINEL-1",
			"material":      "steel",
			"volume":        map[string]any{"value": 10.0, "unit": sentinel},
		},
	})
	if !errors.Is(directErr, database.ErrWorkshopInvalid) || !strings.Contains(directErr.Error(), sentinel) {
		t.Fatalf("HTTP/database WorkshopInvalidError = %v, want ErrWorkshopInvalid keeping cause text", directErr)
	}
	mappedErr := mapGearMetadataPatchError(directErr)
	if _, ok := errors.AsType[agent.ToolInputError](mappedErr); !ok {
		t.Fatalf("mappedErr = %T (%v), want ToolInputError", mappedErr, mappedErr)
	}
	if strings.Contains(mappedErr.Error(), sentinel) {
		t.Fatalf("mappedErr leaked sentinel %q: %q", sentinel, mappedErr.Error())
	}

	// End-to-end check: prepare fails via AgentToolRuntime and execute fails when
	// the workshop validation error reaches the assistant boundary. Verify model
	// error and audit log row never contain the sentinel. The server log records
	// the same error values.
	envelope := gearWriteEnvelope(t, fx, "update_gear_metadata")
	runtime := NewAgentToolRuntime(NewGateway(envelope.Registry, envelope.Deps))

	// 1. Prepare-time failure through AgentToolRuntime.Execute.
	attrArgs := fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"material":"steel"}}}`, tankID)
	res, err := runtime.Execute(ctx, agent.ToolRuntimeRequest{
		UserID:     fx.userID,
		SessionID:  uuid.NewString(),
		ToolCallID: "sentinel-prepare",
		ToolName:   "update_gear_metadata",
		Args:       json.RawMessage(attrArgs),
	}, nil)
	if err == nil {
		t.Fatal("expected prepare-time validation error")
	}
	if strings.Contains(err.Error(), sentinel) || strings.Contains(res.Summary, sentinel) {
		t.Fatalf("prepare model output leaked sentinel: err=%v summary=%q", err, res.Summary)
	}

	// 2. Execute-time failure: prepare succeeds on notes-only, then a crafted
	// WorkshopInvalidError carrying the sentinel occurs at execute time.
	sess, call := uuid.NewString(), "sentinel-exec"
	orig := UpdateGearMetadataTool()
	wrapped := *orig
	wrapped.ExecuteWrite = func(callCtx context.Context, deps *WriteExecutionDeps, userID string, args json.RawMessage) (any, error) {
		return nil, mapGearMetadataPatchError(directErr)
	}
	reg := NewRegistry()
	reg.Register(&wrapped)
	execDeps := actionDeps(t, fx.db, fx.userID)
	execDeps.Access = grantedAccess("update_gear_metadata")
	execEnv := NewExecutionEnvelope(reg, execDeps)

	notesArgs := fmt.Sprintf(`{"gear_id":"%s","fields":{"notes":"Valid note"}}`, tankID)
	prepared, err := execEnv.PrepareAction(ctx, ConfirmableActionRequest{
		Caller: CallerContext{Access: agent.Assistant()},
		UserID: fx.userID, SessionID: sess, ToolCallID: call,
		ToolName: "update_gear_metadata", Args: json.RawMessage(notesArgs),
	})
	if err != nil {
		t.Fatalf("notes-only PrepareAction on workshop gear with outdated attribute failed: %v", err)
	}
	confirmEnvelopeTool(t, execEnv, sess, call)
	_, execErr := execEnv.ExecuteConfirmedAction(ctx, prepared.ActionID, fx.userID)
	if execErr == nil {
		t.Fatal("expected execute-time error")
	}
	if strings.Contains(execErr.Error(), sentinel) {
		t.Fatalf("execute error leaked sentinel: %v", execErr)
	}
	auditID, err := parseActionID(prepared.ActionID)
	if err != nil {
		t.Fatal(err)
	}
	var auditArgs, auditDetail string
	if err := fx.pool.QueryRow(ctx, `SELECT args::text, COALESCE(result_detail::text, '') FROM agent_audit_log WHERE id = $1`, auditID).Scan(&auditArgs, &auditDetail); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(auditArgs, sentinel) || strings.Contains(auditDetail, sentinel) {
		t.Fatalf("audit row leaked sentinel: args=%s detail=%s", auditArgs, auditDetail)
	}

	// 3. Real notes-only update on the workshop gear with outdated attribute succeeds end-to-end.
	if _, _, err := runConfirmedGearMetadataUpdate(t, envelope, fx.userID, "sentinel-notes-ok", notesArgs); err != nil {
		t.Fatalf("notes-only update on taken-over workshop gear with outdated attribute failed: %v", err)
	}
}

func TestUpdateGearMetadataWritePathChangeWhileLockingAndRemovedRecordedDefinitions(t *testing.T) {
	t.Run("proposal confirmed while waiting on gear row lock aborts without journal or mutation", func(t *testing.T) {
		fx := switchedGearToolFixture(t)
		ctx := t.Context()
		proposalID := insertGearWithAttrsAndReview(t, fx, "Racing Proposal", "dive_tank", "diving", "pending_review", map[string]any{
			"serial_number": "SN-RACE-1",
			"material":      "steel",
		})

		// Lock the proposal row in a separate transaction so the proposal write path
		// passes its pre-lock status check, acquires shareWorkshop, and blocks on FOR UPDATE.
		blockerTx, err := fx.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer blockerTx.Rollback(ctx)
		var locked string
		if err := blockerTx.QueryRow(ctx, `SELECT id::text FROM gear WHERE id = $1 FOR UPDATE`, proposalID).Scan(&locked); err != nil {
			t.Fatal(err)
		}

		patch := database.GearMetadataPatch{AttributeChanges: map[string]any{"material": "aluminum"}}
		errCh := make(chan error, 1)
		go func() {
			errCh <- fx.db.WithUserTx(ctx, fx.userID, func(tx pgx.Tx) error {
				_, err := fx.db.ApplyGearMetadataPatchAssistant(ctx, tx, fx.userID, proposalID, patch)
				return err
			})
		}()

		// Wait until the goroutine is blocked waiting for blockerTx's row lock.
		deadline := time.Now().Add(5 * time.Second)
		blocked := false
		for time.Now().Before(deadline) {
			var waiting int
			if err := fx.pool.QueryRow(ctx, `
				SELECT COUNT(*) FROM pg_stat_activity
				WHERE datname = current_database()
				  AND wait_event_type = 'Lock'
				  AND query LIKE '%FROM gear WHERE id = $1 AND user_id = $2 FOR UPDATE%'`,
			).Scan(&waiting); err == nil && waiting > 0 {
				blocked = true
				break
			}
			time.Sleep(15 * time.Millisecond)
		}
		if !blocked {
			t.Fatal("timed out waiting for proposal write path to block on gear FOR UPDATE lock")
		}

		// Transition review_status to confirmed inside blockerTx and commit.
		if _, err := blockerTx.Exec(ctx, `SELECT set_config('skadia.workshop_projection_owner', $1, true)`, fx.userID); err != nil {
			t.Fatal(err)
		}
		if _, err := blockerTx.Exec(ctx, `UPDATE gear SET review_status = 'confirmed' WHERE id = $1 AND user_id = $2`, proposalID, fx.userID); err != nil {
			t.Fatal(err)
		}
		if err := blockerTx.Commit(ctx); err != nil {
			t.Fatal(err)
		}

		if err := <-errCh; !errors.Is(err, database.ErrGearWritePathChanged) {
			t.Fatalf("ApplyGearMetadataPatchAssistant err = %v, want ErrGearWritePathChanged", err)
		}
		if n := fx.journal(t, "edit"); n != 0 {
			t.Fatalf("journal edits = %d, want 0", n)
		}
		g, err := fx.db.GetGear(ctx, proposalID)
		if err != nil {
			t.Fatal(err)
		}
		if g.Attributes["material"] != "steel" {
			t.Fatalf("gear attribute mutated after write path changed: %#v", g.Attributes)
		}
	})

	t.Run("unchanged equality works after recorded personal type and attribute are removed from catalog", func(t *testing.T) {
		fx := switchedGearToolFixture(t)
		ctx := t.Context()
		at := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)

		commitChange := func(changes ...database.WorkshopChange) database.WorkshopResult {
			t.Helper()
			view, err := fx.db.WorkshopView(ctx, fx.userID, database.WorkshopQuery{Section: "items", Limit: 20})
			if err != nil {
				t.Fatal(err)
			}
			req := database.WorkshopRequest{RequestID: uuid.NewString(), Revision: view.Revision, Changes: changes}
			preview, err := fx.db.PreviewWorkshop(ctx, fx.userID, req)
			if err != nil {
				t.Fatalf("PreviewWorkshop: %v", err)
			}
			req.Digest = preview.Digest
			res, err := fx.db.CommitWorkshop(ctx, fx.userID, req)
			if err != nil {
				t.Fatalf("CommitWorkshop: %v", err)
			}
			return res
		}

		// Define a personal gear type and personal attribute, create gear with it,
		// then remove both from the active catalog.
		commitChange(database.WorkshopChange{
			Kind:   "catalog",
			At:     at,
			Target: database.WorkshopRef{Kind: "account"},
			Data: json.RawMessage(`{"catalog":{
				"attributes":[{"key":"personal.valve","labels":{"en":"Valve"},"valueType":"string"}],
				"gearTypes":[{"key":"personal.custom_tank","parentKey":"dive_tank","labels":{"en":"Custom Tank"},"scope":"diving","attributeKeys":["personal.valve"]}]
			}}`),
		})
		created := commitChange(database.WorkshopChange{
			Kind:   "create",
			At:     at.Add(time.Minute),
			Target: database.WorkshopRef{Kind: "gear", LocalRef: "custom_tank"},
			Data:   json.RawMessage(`{"identity":{"name":"Custom Tank","typeKey":"personal.custom_tank","attributes":{"personal.valve":"din"}}}`),
		})
		gearID := created.References["custom_tank"].ID

		commitChange(database.WorkshopChange{
			Kind:   "catalog",
			At:     at.Add(2 * time.Minute),
			Target: database.WorkshopRef{Kind: "account"},
			Data:   json.RawMessage(`{"catalog":{}}`),
		})

		editsBefore := fx.journal(t, "edit")
		envelope := gearWriteEnvelope(t, fx, "update_gear_metadata")
		args := fmt.Sprintf(`{"gear_id":"%s","fields":{"attribute_changes":{"personal.valve":"din"}}}`, gearID)
		res, _, err := runConfirmedGearMetadataUpdate(t, envelope, fx.userID, "removed-def-same", args)
		if err != nil {
			t.Fatalf("unchanged update with removed personal definition failed: %v", err)
		}
		if m, _ := res.(map[string]any); m["unchanged"] != true {
			t.Fatalf("result = %#v, want unchanged=true", res)
		}
		if got := fx.journal(t, "edit") - editsBefore; got != 0 {
			t.Fatalf("unchanged update added %d journal edits, want 0", got)
		}
	})
}
