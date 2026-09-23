package api

import (
	"testing"

	"github.com/ivanohotnikov/markdown-editor/internal/claude/daemon"
)

// Ownership is decided by identifiers: the ids a session answers to,
// the links recorded at spawn, and the dispatch token a continuation
// worker carries. The token is not a title — this codebase writes it
// and the daemon roster mirrors it — so it identifies the transcript
// exactly, and outranks a link when the two disagree.
func TestWorkerOwnershipUsesIdentifiersOnly(t *testing.T) {
	const filedAs = "global-ruz3rm"
	const transcript = "2bc24b37-03a3-408b-90df-bea0658d8564"

	// Recorded when we started the worker: its own uuid and short.
	links := map[string]string{
		"7dc3b050-0000-0000-0000-000000000000": filedAs,
		"7dc3b050":                             filedAs,
	}

	// A worker with no dispatch token — an ordinary title says nothing
	// about a continuation, so the recorded link decides.
	plainTitle := daemon.Record{
		Short:     "7dc3b050",
		SessionID: "7dc3b050-0000-0000-0000-000000000000",
		Name:      "cozystack pr review",
	}
	if !workerBelongsTo(plainTitle, filedAs, []string{filedAs, transcript}, links) {
		t.Fatal("a recorded worker was not recognised by its identifiers")
	}

	// Same worker, no recorded link: it is the transcript's own worker.
	direct := daemon.Record{Short: "2bc24b37", SessionID: transcript, Name: "anything at all"}
	if !workerBelongsTo(direct, filedAs, []string{filedAs, transcript}, nil) {
		t.Fatal("worker whose id IS the transcript was not recognised")
	}

	// A worker dispatched to continue OUR transcript is ours, whatever
	// else is recorded: that token is written by this codebase at spawn
	// and the daemon roster carries the same uuid.
	continuing := daemon.Record{
		Short:     "ffffffff",
		SessionID: "ffffffff-0000-0000-0000-000000000000",
		Name:      "grimoire-resume-" + transcript,
	}
	if !workerBelongsTo(continuing, filedAs, []string{filedAs, transcript}, links) {
		t.Fatal("a worker dispatched to continue our transcript was not recognised")
	}

	// One dispatched for a different transcript is not.
	elsewhere := daemon.Record{
		Short:     "eeeeeeee",
		SessionID: "eeeeeeee-0000-0000-0000-000000000000",
		Name:      "grimoire-resume-99999999-9999-4999-8999-999999999999",
	}
	if workerBelongsTo(elsewhere, filedAs, []string{filedAs, transcript}, links) {
		t.Fatal("a worker continuing someone else's transcript was claimed")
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

// A worker's dispatch token names the transcript it was launched to
// continue — our own code writes it, and the daemon roster carries the
// same uuid in launch.sessionId. So when it disagrees with a recorded
// link, the token wins: links have been observed pointing at the wrong
// session, which put one session's running worker on another's row and
// opened the wrong conversation on click.
func TestDispatchTokenOverridesAWrongLink(t *testing.T) {
	const rowOf4379 = "global-2c2urx"
	const transcript4379 = "a6cc4c84-9203-4dcd-9a7d-c507b335a4f0"
	const transcript3607 = "23a9f6ab-b6e9-4013-84a1-3f8cab7161f9"

	// Worker continuing 3607, but linked to the 4379 row by mistake.
	worker := daemon.Record{
		Short:     "cd966c54",
		SessionID: "cd966c54-3da0-0000-0000-000000000000",
		Name:      "grimoire-resume-" + transcript3607,
	}
	links := map[string]string{
		worker.SessionID: rowOf4379,
		worker.Short:     rowOf4379,
	}

	if workerBelongsTo(worker, rowOf4379, []string{rowOf4379, transcript4379}, links) {
		t.Fatal("a worker continuing another transcript was claimed on the strength of a bad link")
	}
	// The session it really continues still matches.
	if !workerBelongsTo(worker, "global-9hj6qy", []string{"global-9hj6qy", transcript3607}, links) {
		t.Fatal("the session named by the dispatch token no longer matches its worker")
	}
	// A worker with no token is decided by the link, as before.
	plain := daemon.Record{Short: "aaaaaaaa", SessionID: "aaaaaaaa-0000-0000-0000-000000000000", Name: "some title"}
	if !workerBelongsTo(plain, rowOf4379, []string{rowOf4379}, map[string]string{plain.SessionID: rowOf4379}) {
		t.Fatal("an ordinary linked worker stopped matching")
	}
}
