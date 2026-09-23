package api

import (
	"testing"

	"github.com/ivanohotnikov/markdown-editor/internal/claude/daemon"
	"github.com/ivanohotnikov/markdown-editor/internal/models"
)

// The sidebar drew a running session as having no status because it read
// liveness from the manager's listing, which addresses a resumed session
// by an id the worker no longer uses. The folder listing therefore
// carries the live state itself, matched against BOTH the id a session
// was filed under and the uuid its transcript (and worker) uses.
func TestAttachLiveState(t *testing.T) {
	jobs := []daemon.Record{
		{Short: "bc0e25c3", SessionID: "bc0e25c3-2f5e-4e83-90e8-2ae5d4126eb0",
			Name: "cozystack pr #4386 review", Tempo: "active", State: "working", Detail: "verifying"},
		{Short: "bfe5b49b", SessionID: "bfe5b49b-3b1c-4e6c-bc2a-687475014055",
			Name: "grimoire-fork-40924626-e577-4773-a4d5-f09cf03a4b2c", Tempo: "blocked", State: "blocked"},
		{Short: "d3ac8c0b", SessionID: "d3ac8c0b-eb18-4e01-9b36-572563d06d0c",
			Name: "jmeter test", Tempo: "idle", State: "done"},
	}

	members := map[string]models.SessionFolderMember{
		// Filed under one id, running under its transcript's uuid.
		"4c8b5aa2-45ec-4d46-84c2-21d02bca1238": {
			SessionID:  "4c8b5aa2-45ec-4d46-84c2-21d02bca1238",
			DaemonUUID: "bc0e25c3-2f5e-4e83-90e8-2ae5d4126eb0",
		},
		// The parent of a fork, whose worker carries a dispatch token
		// naming the parent's transcript.
		"40924626-e577-4773-a4d5-f09cf03a4b2c": {
			SessionID: "40924626-e577-4773-a4d5-f09cf03a4b2c",
		},
		// Nothing running for this one.
		"global-stopped": {SessionID: "global-stopped", DaemonUUID: "dead-0000"},
	}

	got := attachLiveState(members, jobs, nil)

	if s := got["4c8b5aa2-45ec-4d46-84c2-21d02bca1238"]; s.State != "working" || s.Tempo != "active" {
		t.Fatalf("session running under its transcript uuid got state=%q tempo=%q, want working/active", s.State, s.Tempo)
	}
	if s := got["4c8b5aa2-45ec-4d46-84c2-21d02bca1238"]; s.LiveSessionID != "bc0e25c3-2f5e-4e83-90e8-2ae5d4126eb0" {
		t.Fatalf("liveSessionId = %q, want the worker's own id so attaching reaches it", s.LiveSessionID)
	}
	// The fork's worker was dispatched to continue the parent's
	// transcript, and says so in its token — so the parent's row shows
	// it. Dropping that tie left a live, blocked worker with no row at
	// all, which is worse than sharing the state.
	if s := got["40924626-e577-4773-a4d5-f09cf03a4b2c"]; s.State != "blocked" {
		t.Fatalf("fork parent got state=%q, want blocked from the worker continuing its transcript", s.State)
	}

	// A worker we recorded for a session is recognised no matter what it
	// is called — the link is by identifier.
	linked := attachLiveState(
		map[string]models.SessionFolderMember{"global-linked": {SessionID: "global-linked"}},
		[]daemon.Record{{Short: "d3ac8c0b", SessionID: "d3ac8c0b-eb18-4e01-9b36-572563d06d0c",
			Name: "a name that says nothing", Tempo: "active", State: "working"}},
		map[string]string{"d3ac8c0b-eb18-4e01-9b36-572563d06d0c": "global-linked"},
	)
	if s := linked["global-linked"]; s.State != "working" || s.LiveSessionID != "d3ac8c0b-eb18-4e01-9b36-572563d06d0c" {
		t.Fatalf("recorded link not honoured: %+v", s)
	}
	if s := got["global-stopped"]; s.State != "" || s.Tempo != "" || s.LiveSessionID != "" {
		t.Fatalf("stopped session got %+v, want no live state", s)
	}
}

// A worker must not lend its state to an unrelated session.
func TestAttachLiveStateDoesNotLeakAcrossSessions(t *testing.T) {
	jobs := []daemon.Record{
		{Short: "aaaa1111", SessionID: "aaaa1111-0000-0000-0000-000000000000",
			Name: "some other work", Tempo: "active", State: "working"},
	}
	members := map[string]models.SessionFolderMember{
		"bbbb2222-0000-0000-0000-000000000000": {SessionID: "bbbb2222-0000-0000-0000-000000000000"},
	}
	if s := attachLiveState(members, jobs, nil)["bbbb2222-0000-0000-0000-000000000000"]; s.State != "" {
		t.Fatalf("unrelated worker leaked state %q", s.State)
	}
}
