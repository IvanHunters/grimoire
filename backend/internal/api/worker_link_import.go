package api

import (
	"context"
	"log/slog"
	"strings"

	"github.com/ivanohotnikov/markdown-editor/internal/claude/daemon"
	"github.com/ivanohotnikov/markdown-editor/internal/storage"
)

// legacyParentFromName recovers the session a worker was started for
// from its display name.
//
// This is the ONLY place a worker's name is read, and it is not used to
// decide anything at runtime: ownership is settled by the links recorded
// when we start a worker. It exists because workers already running when
// those links were introduced have no record — and for a resumed or
// forked worker the daemon offers nothing else that names its origin
// (`claude agents --json` lists only workers whose id IS their session).
// Without this import, every session resumed before the upgrade shows no
// status until it is restarted.
//
// Shapes, verbatim from a running daemon:
//
//	grimoire-resume-<uuid of the session being continued>
//	grimoire-fork-<uuid of the session being forked>
//	grimoire-global-<handle>   — here "global-<handle>" is the session id
func legacyParentFromName(name string) string {
	rest, ok := strings.CutPrefix(name, "grimoire-")
	if !ok {
		return ""
	}
	for _, kind := range []string{"resume-", "fork-"} {
		if after, found := strings.CutPrefix(rest, kind); found {
			return after
		}
	}
	// Anything else already carries the session id whole.
	return rest
}

// ImportLegacyWorkerLinks records a link for every running worker that
// has none, so sessions started before links existed keep their status.
// Runs once at startup; a worker we started ourselves already has its
// link and is left alone.
func ImportLegacyWorkerLinks(ctx context.Context, sessions *storage.SessionStorage, logger *slog.Logger) {
	if sessions == nil {
		return
	}
	jobs, err := (&daemon.Client{Logger: logger}).ListSessions()
	if err != nil {
		logger.Warn("worker link import skipped: daemon unavailable", slog.Any("error", err))
		return
	}
	links, err := sessions.WorkerLinks(ctx)
	if err != nil {
		logger.Warn("worker link import skipped", slog.Any("error", err))
		return
	}

	imported := 0
	for _, j := range jobs {
		if links[j.SessionID] != "" || links[j.Short] != "" {
			continue // already recorded, by us
		}
		parent := legacyParentFromName(j.Name)
		if parent == "" || parent == j.SessionID {
			continue // nothing to learn: it answers to its own id
		}
		// A resume/fork name carries the TRANSCRIPT uuid, while a link
		// must hold a SESSION id. Resolve it, and skip when no session
		// claims that transcript: writing the uuid would let any
		// session pointing at it claim this worker.
		owner := parent
		if resolved, err := sessions.SessionIDByDaemonUUID(ctx, parent); err == nil && resolved != "" {
			owner = resolved
		} else if err != nil {
			logger.Warn("worker link import: owner lookup failed",
				slog.String("worker", j.Short), slog.Any("error", err))
			continue
		}
		if err := sessions.LinkWorkerToSession(ctx, owner, j.SessionID, j.Short); err != nil {
			logger.Warn("worker link import failed for one worker",
				slog.String("worker", j.Short), slog.Any("error", err))
			continue
		}
		imported++
	}
	if imported > 0 {
		logger.Info("imported worker links for sessions started before links existed",
			slog.Int("count", imported))
	}
}
