package tools

import (
	"cmp"
	"maps"

	"github.com/skadia-app/skadia/services/api/internal/database"
	"github.com/skadia-app/skadia/services/api/internal/workshop"
)

// Whitelist the fields of the read model. In particular, keep the metadata,
// journal, activity names, document titles and notes out of results.
func workshopResult(p *database.WorkshopPage, q database.WorkshopRead) map[string]any {
	rows := make([]map[string]any, 0, q.Limit)
	out := map[string]any{"revision": p.Revision, "as_of": p.Now, "zone": p.Zone}
	for key, t := range map[string]workshop.Target{"part": q.Part, "gear": q.Gear, "holder": q.Holder} {
		if t.ID != "" {
			out[key] = map[string]any{"requested": t, "current": p.Targets[key]}
		}
	}
	if q.From != "" {
		out["from"], out["through"] = q.From, q.Through
	}
	switch q.Collection {
	case "parts":
		out["pending_proposals"] = p.Pending
		for _, part := range p.Parts {
			rows = append(rows, workshopPartEntry(part))
		}
	case "mounts":
		out["opening_balances_included"] = false
		for _, m := range p.Mounts {
			row := map[string]any{"part_id": m.PartID, "gear_id": m.GearID, "position": m.Position,
				"start": m.Start, "ongoing": m.End.IsZero(), "continues_before": m.ContinuesBefore,
				"continues_after": m.ContinuesAfter, "usage": workshopCounters(m.Totals)}
			row["start_unknown"] = m.StartUnknown
			if label, ok := p.Labels[workshop.Target{Kind: workshop.PartTarget, ID: m.PartID}]; ok {
				row["part_name"], row["type_key"] = label.Name, label.TypeKey
			}
			if label, ok := p.Labels[workshop.Target{Kind: workshop.GearTarget, ID: m.GearID}]; ok {
				row["gear_name"] = label.Name
			}
			if !m.End.IsZero() {
				row["end"] = m.End
			}
			rows = append(rows, row)
		}
	case "costs":
		rows = workshopBookings(p, q, out)
	case "places":
		rows = workshopPlaceRows(p, out)
	}
	maps.Copy(out, catalogPage(p.Total, q.Offset, rows))
	return out
}

func workshopCounters(totals database.WorkshopTotals) map[string]any {
	out := make(map[string]any, len(totals))
	for metric, c := range totals {
		value := map[string]any{"value": c.Value, "unit": metric.Unit(), "certainty": c.Certainty}
		if c.Estimated {
			value["minimum"] = c.Minimum
		}
		out[string(metric)] = value
	}
	return out
}

func workshopPartEntry(part database.WorkshopRow) map[string]any {
	at := part.Today
	row := map[string]any{
		"part_id": part.Target.ID, "part_number": part.Number, "name": part.Name, "brand": part.Brand,
		"model": part.Model, "type_key": part.TypeKey, "status": at.State, "available": at.Free,
		"gear_id": at.GearID, "slot": at.Slot, "bike_position": at.BikePosition, "position": at.Position,
		"needs_position": at.NeedsPosition, "lifetime": workshopCounters(part.Lifetime),
	}
	if holder := at.Holder(); holder.ID != "" {
		row["holder_id"], row["holder_kind"] = holder.ID, holder.Kind
	}
	if !at.Since.IsZero() {
		row["mount_start_unknown"] = part.MountStartUnknown
		row["mounted_since"], row["since_mount"] = at.Since, workshopCounters(part.SinceMount)
	}
	if at.ParentID != "" && !at.DirectSince.IsZero() {
		row["attachment_start_unknown"] = part.AttachmentStartUnknown
		row["attached_since"], row["since_attachment"] = at.DirectSince, workshopCounters(part.SinceDirect)
	}
	return row
}

// Nothing of the account is repeated but the keys of the places to choose from.
var workshopMountRefusals = map[database.WorkshopMountReason]string{
	database.WorkshopMountTwice:      "A part or a place for one part appears twice. Name each only once.",
	database.WorkshopMountDay:        "The day must be an existing date as YYYY-MM-DD.",
	database.WorkshopMountFuture:     "The day must not be in the future.",
	database.WorkshopMountPurchase:   "The day is before the purchase of the part.",
	database.WorkshopMountNotStored:  "The part is not in storage. Moving a mounted part or changing its day or place is only possible in the workshop in Skadia.",
	database.WorkshopMountLater:      "The part has later entries. Installing it before them is only possible in the workshop in Skadia.",
	database.WorkshopMountRotation:   "The part belongs to a rotation. Mount it in the workshop in Skadia.",
	database.WorkshopMountHolder:     "The bike or assembly was no longer in use on that day.",
	database.WorkshopMountNoPlace:    "The part does not fit there. Use workshop_places for the places that take it.",
	database.WorkshopMountPlaces:     "Several places fit. Ask the user and name one of these slots: ",
	database.WorkshopMountGap:        "The place was taken for a part of the time since that day. This is only possible in the workshop in Skadia.",
	database.WorkshopMountOccupied:   "Another part has the place. Name every part that leaves in replaces. workshop_places lists them.",
	database.WorkshopMountNotThere:   "A part named in replaces is not at this place since that day.",
	database.WorkshopMountFillChoice: "Replacing the part opens an assembly with sealant. Ask the user whether to keep or discard it.",
	database.WorkshopMountNoFill:     "The sealant choice does not apply here. Leave it out.",
	database.WorkshopMountIntervals:  "The replaced parts have different rules for the same maintenance interval. Ask the user, then set continue_intervals to false or swap the parts in the workshop in Skadia.",
	database.WorkshopMountPreview:    "The workshop has questions about this installation. It is only possible in the workshop in Skadia.",
}

func workshopPlaceRows(p *database.WorkshopPage, out map[string]any) []map[string]any {
	out["day"] = p.Day
	if _, existing := p.Targets["part"]; existing {
		out["part_mountable"] = p.NotMountable == ""
		if p.NotMountable != "" {
			out["part_not_mountable_reason"] = workshopMountRefusals[p.NotMountable]
		}
	}
	rows := make([]map[string]any, 0, len(p.Places))
	for _, place := range p.Places {
		occupants := make([]map[string]any, 0, len(place.Occupants))
		for _, o := range place.Occupants {
			row := map[string]any{"part_id": o.PartID, "name": o.Name, "type_key": o.TypeKey, "position_unclear": o.Unclear}
			if since := o.MountedSince(); o.SinceUnknown {
				row["since_unknown"] = true
			} else if !since.IsZero() {
				row["since"] = since
			}
			if !o.End.IsZero() {
				row["until"] = o.End
			}
			occupants = append(occupants, row)
		}
		label := p.Labels[place.Holder]
		row := map[string]any{"holder_id": place.Holder.ID, "holder_kind": place.Holder.Kind, "holder_name": label.Name, "holder_type_key": label.TypeKey,
			"slot": place.Slot, "state": place.State, "holds_several": place.Several, "occupants": occupants, "sealant_choice_needed": place.HasFill}
		for key, value := range map[string]string{"label": place.Labels["en"], "side": place.Side, "gear_position": place.GearSlot} {
			if value != "" {
				row[key] = value
			}
		}
		if len(place.Unsure) > 0 {
			row["unsure"] = place.Unsure
		}
		rows = append(rows, row)
	}
	return rows
}

func workshopBookings(p *database.WorkshopPage, q database.WorkshopRead, out map[string]any) []map[string]any {
	report := p.Costs
	out["basis"] = "account"
	if p.Targets["gear"].Kind == workshop.GearTarget {
		out["basis"] = "Paid by this gear. A purchase is not attributed to it just because the part is now mounted on it."
	} else if len(p.Targets) > 0 {
		out["basis"] = "part"
	}
	totals := make([]map[string]any, 0, len(report.Totals))
	out["undated_included_in_totals"] = q.From == ""
	for _, total := range report.Totals {
		sum := map[string]any{"currency": total.Currency, "amount": total.Amount, "complete": total.Complete}
		if total.PerKm != nil {
			sum["per_km"] = *total.PerKm
		}
		if total.PerMovingHour != nil {
			sum["per_moving_hour"] = *total.PerMovingHour
		}
		totals = append(totals, sum)
	}
	out["totals"], out["known_total"] = totals, len(totals) > 0
	out["incomplete_reasons_by_currency"] = report.IncompleteCurrencies()
	counts := map[workshop.CostIssueCode]int{}
	reasons := map[string][]workshop.CostIssueCode{}
	ambiguous := map[string]bool{}
	for _, issue := range report.Issues {
		counts[issue.Code]++
		if issue.ReceiptID != "" {
			ambiguous[issue.ReceiptID] = true
		} else {
			reasons[issue.PostingID] = append(reasons[issue.PostingID], issue.Code)
		}
	}
	out["issue_counts"] = counts
	return workshopPostingRows(p, reasons, ambiguous)
}

func workshopPostingRows(p *database.WorkshopPage, reasons map[string][]workshop.CostIssueCode, ambiguous map[string]bool) []map[string]any {
	report := p.Costs
	rows := make([]map[string]any, 0, len(report.Postings))
	for _, b := range report.Postings {
		issues := reasons[b.ID]
		receipts := make([]map[string]any, 0, len(b.ReceiptIDs))
		for _, id := range b.ReceiptIDs {
			receipts = append(receipts, map[string]any{"id": id, "exists": !p.DeletedReceipts[id]})
			if ambiguous[id] {
				issues = append(issues, workshop.CostIssueAmbiguousReceipt)
			}
		}
		row := map[string]any{"id": b.ID, "kind": b.Kind, "state": b.State, "undated": b.At.IsZero(),
			"amount": cmp.Or(b.Amount, "unknown"), "currency": cmp.Or(b.Currency, "unknown"),
			"target": "unknown", "payer": "unknown", "receipts": receipts}
		if len(issues) > 0 {
			row["issues"] = issues
		}
		if b.Target.ID != "" {
			row["target"] = b.Target
			if label, ok := p.Labels[b.Target]; ok {
				row["target_name"], row["target_type_key"] = label.Name, label.TypeKey
			}
		}
		if b.PayerGearID != "" {
			row["payer"], row["payer_gear_id"] = "gear", b.PayerGearID
		} else if b.Storage {
			row["payer"] = "storage"
		}
		if !b.At.IsZero() {
			row["at"] = b.At
		}
		rows = append(rows, row)
	}
	return rows
}
