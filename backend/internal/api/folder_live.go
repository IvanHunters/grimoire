package api

import (
	"github.com/ivanohotnikov/markdown-editor/internal/claude/daemon"
	"github.com/ivanohotnikov/markdown-editor/internal/models"
)

// attachLiveState fills in the running state of each filed session from
// the daemon's worker list.
//
// It exists because "is this session running" cannot be answered by id
// alone. A resumed session's worker answers to the transcript's uuid,
// and a fork's worker only names its parent — so a session filed under
// one id can be very much alive under another. The sidebar read the
// manager's listing instead, found nothing, and drew a session that was
// mid-review as stopped.
//
// Matching uses the shared WorkerMatchesSession against both the filed
// id and the transcript uuid, so all three shapes resolve here rather
// than being re-derived (differently) on the client.
func attachLiveState(members map[string]models.SessionFolderMember, jobs []daemon.Record) map[string]models.SessionFolderMember {
	if len(members) == 0 || len(jobs) == 0 {
		return members
	}
	for id, member := range members {
		for _, j := range jobs {
			if !WorkerMatchesSession(j.Name, j.SessionID, id) &&
				!(member.DaemonUUID != "" && WorkerMatchesSession(j.Name, j.SessionID, member.DaemonUUID)) {
				continue
			}
			member.Tempo = j.Tempo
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
