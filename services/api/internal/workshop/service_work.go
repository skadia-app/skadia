package workshop

import "slices"

// A service produced by work on a part is edited with that whole step.
// Corrections retain the service ID while OperationID follows the editable
// version of the step.
func (l *ServiceLedger) addWork(j decodedJournal, work []AssemblyEvent, prior map[string]ServiceEvent) {
	shared := map[string]ServiceEvent{}
	for _, id := range l.Aliases {
		if e := prior[id]; e.AssemblyWork() {
			shared[e.OperationID+":"+e.Target.ID] = e
		}
	}
	for _, e := range work {
		if len(e.TaskIDs) == 0 {
			continue
		}
		id := e.ChangeID + ":" + e.PartID
		event := ServiceEvent{TaskIDs: e.TaskIDs, Notes: e.Note, Work: e.Kind, ID: id, OperationID: e.ChangeID, Target: Target{PartTarget, e.PartID}, At: e.At, Order: e.Order}
		if old, ok := prior[id]; ok && old.OperationID == e.ChangeID {
			event.ServiceWork = old.ServiceWork
		} else if old, ok := shared[id]; ok {
			event.ID, event.ServiceWork = old.ID, old.ServiceWork
		} else {
			j.inheritWork(&event, shared)
		}
		l.Events = append(l.Events, event)
	}
}

// A gap in service ends the chain even when the underlying work continues.
// Older edits generated a new ID unless a pairing already fixed the ID.
func (j decodedJournal) inheritWork(event *ServiceEvent, shared map[string]ServiceEvent) {
	for version := event.OperationID; version != ""; {
		marked := j.effects[version].MergedEdit
		if !marked && len(shared) == 0 {
			return
		}
		version = j.recorded[j.index[version]].Supersedes
		if !slices.ContainsFunc(j.effects[version].Actions, func(a AssemblyAction) bool {
			return a.PartID == event.Target.ID && len(a.TaskIDs) > 0
		}) {
			return
		}
		if marked {
			event.ID = version + ":" + event.Target.ID
		}
		old, ok := shared[version+":"+event.Target.ID]
		if !ok {
			continue
		}
		event.ID = old.ID
		event.Description = old.Description
		// A marked edit names the complete selection, even if removing
		// the other evidence's tasks leaves exactly the original list.
		if j.effects[event.OperationID].MergedEdit {
			return
		}
		for _, a := range j.effects[version].Actions {
			if a.PartID == event.Target.ID && slices.Equal(a.TaskIDs, event.TaskIDs) {
				event.TaskIDs = old.TaskIDs
			}
		}
		break
	}
}
