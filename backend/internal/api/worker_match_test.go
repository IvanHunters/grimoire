package api

import "testing"

// The names below are verbatim from a running daemon (op:list), not
// invented: the bug this pins existed because the code assumed the name
// carried an 8-char short id, while every real one carries the full
// uuid of the session it was spawned for.
func TestWorkerMatchesSession(t *testing.T) {
	const target = "ff4df836-71e9-4558-a06f-644ff804317e"

	tests := []struct {
		name       string
		workerName string
		workerID   string
		sessionID  string
		want       bool
	}{
		{
			name:       "resume child carries the full parent uuid",
			workerName: "grimoire-resume-ff4df836-71e9-4558-a06f-644ff804317e",
			workerID:   "fa6b0602-ec97-4d4c-b722-989eb094c309",
			sessionID:  target,
			want:       true,
		},
		{
			name:       "fork child carries the full parent uuid too",
			workerName: "grimoire-fork-40924626-e577-4773-a4d5-f09cf03a4b2c",
			workerID:   "bfe5b49b-3b1c-4e6c-bc2a-687475014055",
			sessionID:  "40924626-e577-4773-a4d5-f09cf03a4b2c",
			want:       true,
		},
		{
			name:       "quick terminal carries its grimoire handle",
			workerName: "grimoire-global-z6ifp3",
			workerID:   "5b598075-cbf6-4310-87c8-dbcee7e94540",
			sessionID:  "global-z6ifp3",
			want:       true,
		},
		{
			name:       "worker whose own id is the session matches directly",
			workerName: "s3 billing configuration scheduling",
			workerID:   target,
			sessionID:  target,
			want:       true,
		},
		{
			name:       "older short-form name still matches",
			workerName: "grimoire-resume-ff4df836",
			workerID:   "fa6b0602-ec97-4d4c-b722-989eb094c309",
			sessionID:  target,
			want:       true,
		},
		{
			name:       "a different session's resume child must NOT match",
			workerName: "grimoire-resume-a95bd5bc-5d99-4ec0-ae69-47be769f77e9",
			workerID:   "0b7a8209-e5f2-491c-bbc7-771b9533d2eb",
			sessionID:  target,
			want:       false,
		},
		{
			name:       "unrelated worker must NOT match",
			workerName: "cozystack pr review",
			workerID:   "1e88e1b7-0000-0000-0000-000000000000",
			sessionID:  target,
			want:       false,
		},
		{
			name:       "empty session id matches nothing",
			workerName: "grimoire-resume-ff4df836-71e9-4558-a06f-644ff804317e",
			workerID:   "fa6b0602-ec97-4d4c-b722-989eb094c309",
			sessionID:  "",
			want:       false,
		},
		{
			name:       "a bare prefix must not sweep up a longer id",
			workerName: "grimoire-resume-ff4df836-71e9-4558-a06f-644ff804317e",
			workerID:   "fa6b0602-ec97-4d4c-b722-989eb094c309",
			sessionID:  "ff4df836-71e9-4558-a06f-999999999999",
			want:       false,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := WorkerMatchesSession(tc.workerName, tc.workerID, tc.sessionID)
			if got != tc.want {
				t.Fatalf("WorkerMatchesSession(%q, %q, %q) = %v, want %v",
					tc.workerName, tc.workerID, tc.sessionID, got, tc.want)
			}
		})
	}
}

// A session is reachable under more than one id: the id it is addressed
// by, and the uuid of the transcript its worker answers to. Kill and
// the spawn guard both have to consider every one of them, or they miss
// exactly the sessions that have been resumed — the ones most likely to
// still be running.
func TestWorkerMatchesAnyIdentity(t *testing.T) {
	const filedAs = "global-ruz3rm"
	const transcript = "2bc24b37-03a3-408b-90df-bea0658d8564"

	// The live worker is a resume child: its own id is unrelated, and
	// only its NAME points back at the transcript.
	const workerName = "grimoire-resume-2bc24b37-03a3-408b-90df-bea0658d8564"
	const workerID = "7dc3b050-0000-0000-0000-000000000000"

	if WorkerMatchesAnyIdentity(workerName, workerID, []string{filedAs}) {
		t.Fatal("matched on the filed id alone, which it should not")
	}
	if !WorkerMatchesAnyIdentity(workerName, workerID, []string{filedAs, transcript}) {
		t.Fatal("did not match when the transcript uuid was offered — this is the miss that spawned empty sessions")
	}
	if WorkerMatchesAnyIdentity(workerName, workerID, []string{"global-other", "cccccccc-0000-0000-0000-000000000000"}) {
		t.Fatal("matched an unrelated session")
	}
	if WorkerMatchesAnyIdentity(workerName, workerID, nil) {
		t.Fatal("matched with no identities at all")
	}
}
