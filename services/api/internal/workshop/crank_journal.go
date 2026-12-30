package workshop

import (
	"fmt"
	"time"
)

type crankVersion struct {
	request   string
	at        time.Time
	cancelled bool
	members   int
}

type crankHistory struct {
	first, latest crankVersion
}

// A label is opaque across restores. Its first request owns it, and every
// subsequent version must replace all of its original entries together.
func (j decodedJournal) checkCrankVersions() error {
	groups := map[string]*crankHistory{}
	for _, op := range j.recorded {
		if op.Kind != "move" && op.Kind != "status" && op.Kind != "cancel" {
			continue
		}
		label, valid := j.crankVersionLabel(op)
		if !valid {
			return fmt.Errorf("inconsistent crank exchange at %q", op.ID)
		}
		if label == "" {
			continue
		}
		if groups[label] == nil {
			groups[label] = &crankHistory{}
		}
		if !groups[label].accept(op) {
			return fmt.Errorf("inconsistent crank correction at %q", op.ID)
		}
	}
	for _, g := range groups {
		if g.latest.members != g.first.members {
			return fmt.Errorf("incomplete crank exchange")
		}
	}
	return nil
}

func (g *crankHistory) accept(op Operation) bool {
	v := &g.latest
	if v.request != op.RequestID {
		if v.members != g.first.members || v.cancelled {
			return false
		}
		*v = crankVersion{request: op.RequestID, at: op.At, cancelled: op.Kind == "cancel"}
	}
	if v.cancelled != (op.Kind == "cancel") || !v.cancelled && !v.at.Equal(op.At) {
		return false
	}
	v.members++
	if op.Supersedes != "" {
		return v.request != g.first.request
	}
	if g.first.request != "" && g.first.request != op.RequestID {
		return false
	}
	g.first = *v
	return true
}

func (j decodedJournal) crankVersionLabel(op Operation) (string, bool) {
	e := j.effects[op.ID]
	label := e.crankLabel()
	previous := j.effects[op.Supersedes].crankLabel()
	if op.Kind == "cancel" {
		label = previous
	}
	if label == "" {
		return "", previous == "" && !e.hasCrankLabel()
	}
	if len(e.Actions) > 0 || op.Supersedes != "" && (label != previous || j.recorded[j.index[op.Supersedes]].RequestID == op.RequestID) {
		return "", false
	}
	for _, m := range e.Moves {
		if m.CrankExchange != label {
			return "", false
		}
	}
	return label, true
}

func (e Effects) crankLabel() string {
	if len(e.Moves) > 0 {
		return e.Moves[0].CrankExchange
	}
	return e.CrankExchange
}

func (e Effects) hasCrankLabel() bool {
	if e.CrankExchange != "" {
		return true
	}
	for _, m := range e.Moves {
		if m.CrankExchange != "" {
			return true
		}
	}
	return false
}
