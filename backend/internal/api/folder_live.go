package api

import (
	"github.com/ivanohotnikov/markdown-editor/internal/claude/daemon"
	"github.com/ivanohotnikov/markdown-editor/internal/models"
)

// attachLiveState fills in the running state of each filed session from
// the daemon's worker list.
//
// It exists because "is this session running" cannot be answered by the
// sidebar: a resumed session's worker answers to a different id than the
// row was filed under, so the manager's listing shows nothing for it and
// a session mid-review was drawn as stopped. The link between the two is
// recorded when the worker starts, and is read here.
//
// Matching is by identifier only — the ids the session answers to, plus
// the links recorded when its workers were started. A worker's display
// name never decides ownership: claude picks it, rewrites it, and two
// unrelated sessions can carry the same one.
func attachLiveState(members map[string]models.SessionFolderMember, jobs []daemon.Record, links map[string]string) map[string]models.SessionFolderMember {
	if len(members) == 0 || len(jobs) == 0 {
		return members
	}
	for id, member := range members {
		identities := []string{id}
		if member.DaemonUUID != "" {
			identities = append(identities, member.DaemonUUID)
		}
		for _, j := range jobs {
			if !workerBelongsTo(j, id, identities, links) {
				continue
			}
			member.Tempo = busyTempo(j)
			member.State = j.State
			member.Detail = j.Detail
			member.Needs = j.Needs
			member.LiveSessionID = j.SessionID
			members[id] = member
			break
		}
	}
	return members
}

// busyTempo reports a worker as busy only when it has something to show
// for it.
//
// The daemon says tempo=active for a worker that has merely been
// started, and for one it picked up after a supervisor restart
// (state=adopted). Neither has done anything, so showing them as "в
// работе" tells the user a session is busy when opening it is all that
// happened. A worker that is genuinely working reports a state that
// says so, or a detail describing what it is doing.
func busyTempo(j daemon.Record) string {
	if j.Tempo != "active" {
		return j.Tempo
	}
	switch j.State {
	case "working", "blocked":
		return j.Tempo
	}
	if j.Detail != "" && j.State != "adopted" {
		return j.Tempo
	}
	return "idle"
}
