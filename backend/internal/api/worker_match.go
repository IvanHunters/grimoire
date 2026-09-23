package api

import "strings"

// WorkerMatchesSession reports whether a daemon worker belongs to the
// given session.
//
// A worker spawned by resume or fork gets its OWN session id, unrelated
// to the session the user is looking at; the only link back is its name.
// Matching on the worker's id alone therefore misses exactly the
// sessions a user is most likely to want stopped — the long-lived ones
// that have been resumed at least once.
//
// Real names from a running daemon take three shapes, and the id they
// carry differs in each:
//
//	grimoire-resume-<full uuid of the parent session>
//	grimoire-fork-<full uuid of the parent session>
//	grimoire-global-<handle>   — here "global-<handle>" IS the id
//
// The previous version stripped the whole prefix and compared what was
// left against the first 8 characters of the session id. That matched
// none of the three: the uuid forms are full-length, and stripping
// "grimoire-global-" throws away the "global-" that is part of the id.
// Kill therefore did nothing at all to a resumed session.
func WorkerMatchesSession(workerName, workerSessionID, sessionID string) bool {
	if sessionID == "" {
		return false
	}
	if workerSessionID == sessionID {
		return true
	}

	rest, isGrimoire := strings.CutPrefix(workerName, "grimoire-")
	if !isGrimoire {
		return false
	}
	// Only resume/fork wrap ANOTHER session's id; anything else (notably
	// global-<handle>) is already the id itself.
	for _, kind := range []string{"resume-", "fork-"} {
		if after, ok := strings.CutPrefix(rest, kind); ok {
			rest = after
			break
		}
	}
	if rest == "" {
		return false
	}
	if rest == sessionID {
		return true
	}
	// Short form: older names hold only the first characters of the id.
	// Require a true prefix so a short name cannot sweep up a different
	// session that merely begins the same way.
	return len(rest) < len(sessionID) && strings.HasPrefix(sessionID, rest)
}

// WorkerMatchesAnyIdentity reports whether a worker belongs to a session
// known by any of the given ids.
//
// A session is reachable under more than one: the id the sidebar
// addresses it by, and the uuid of the transcript its worker answers to
// after a resume. Checking only the first is what let "kill" leave a
// running worker alone and let a reconnect spawn a second, empty one
// beside it.
func WorkerMatchesAnyIdentity(workerName, workerSessionID string, identities []string) bool {
	for _, id := range identities {
		if id == "" {
			continue
		}
		if WorkerMatchesSession(workerName, workerSessionID, id) {
			return true
		}
	}
	return false
}
