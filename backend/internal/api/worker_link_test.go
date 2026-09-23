package api

import (
	"testing"

	"github.com/ivanohotnikov/markdown-editor/internal/claude/daemon"
)

// Ownership is decided by identifiers only. A worker's display name is
// cosmetic: it is chosen by claude, can be renamed at any time, and two
// unrelated sessions can carry the same one — so it must never decide
// which session a worker belongs to.
func TestWorkerOwnershipUsesIdentifiersOnly(t *testing.T) {
	const filedAs = "global-ruz3rm"
	const transcript = "2bc24b37-03a3-408b-90df-bea0658d8564"

	// Recorded when we started the worker: its own uuid and short.
	links := map[string]string{
		"7dc3b050-0000-0000-0000-000000000000": filedAs,
		"7dc3b050":                             filedAs,
	}

	resume := daemon.Record{
		Short:     "7dc3b050",
		SessionID: "7dc3b050-0000-0000-0000-000000000000",
		// A name that LOOKS like it points elsewhere must not matter.
		Name: "grimoire-resume-somebody-else",
	}
	if !workerBelongsTo(resume, filedAs, []string{filedAs, transcript}, links) {
		t.Fatal("a recorded worker was not recognised by its identifiers")
	}

	// Same worker, no recorded link: it is the transcript's own worker.
	direct := daemon.Record{Short: "2bc24b37", SessionID: transcript, Name: "anything at all"}
	if !workerBelongsTo(direct, filedAs, []string{filedAs, transcript}, nil) {
		t.Fatal("worker whose id IS the transcript was not recognised")
	}

	// A worker of another session, whose name happens to mention ours.
	foreign := daemon.Record{
		Short:     "ffffffff",
		SessionID: "ffffffff-0000-0000-0000-000000000000",
		Name:      "grimoire-resume-" + transcript,
	}
	if workerBelongsTo(foreign, filedAs, []string{filedAs, transcript}, links) {
		t.Fatal("a foreign worker was adopted because its NAME mentioned our transcript")
	}

	// Nothing offered, nothing matched.
	if workerBelongsTo(direct, "", nil, nil) {
		t.Fatal("matched with no identities")
	}
}

// A link value is a SESSION id. Comparing it against a transcript uuid
// as well would let one session claim a worker that belongs to the
// session which owns that transcript — and then kill it, or attach the
// user to its conversation.
func TestLinkIsNotMatchedAgainstATranscriptUUID(t *testing.T) {
	const ours = "global-ab12cd"
	const transcript = "11111111-1111-4111-8111-111111111111"

	// A worker belonging to the session whose own id IS that transcript.
	foreign := daemon.Record{
		Short:     "22222222",
		SessionID: "22222222-2222-4222-8222-222222222222",
		Name:      "anything",
	}
	links := map[string]string{
		foreign.SessionID: transcript, // linked to THAT session, not ours
		foreign.Short:     transcript,
	}

	if workerBelongsTo(foreign, ours, []string{ours, transcript}, links) {
		t.Fatal("claimed a worker linked to the session that owns our transcript")
	}
	// The rightful owner still matches.
	if !workerBelongsTo(foreign, transcript, []string{transcript}, links) {
		t.Fatal("the session the worker is linked to no longer matches it")
	}
}
