package cmd

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/ivanohotnikov/markdown-editor/internal/claude/daemon"
	"github.com/ivanohotnikov/markdown-editor/internal/claude/discovery"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// sessionActivityLabel collapses the daemon's (tempo, state) pair into one
// word the caller can act on. tempo wins over state because a worker that
// is actively emitting output (tempo=active) cannot also be waiting on the
// user, even if its lifecycle state still reads "blocked" from a moment
// ago — the same precedence the sidebar pill uses.
func sessionActivityLabel(tempo, state string) string {
	switch {
	case state == "failed":
		return "failed"
	case state == "stopped":
		return "stopped"
	case tempo == "active":
		return "running"
	case tempo == "blocked" || state == "blocked":
		return "blocked-on-approval"
	case state == "done":
		return "done"
	case state == "working" || state == "running":
		return "idle"
	default:
		return "unknown"
	}
}

// matchesSessionStatusFilter reports whether a live record passes a
// status filter. An empty filter or "all" passes everything; otherwise
// the filter is compared (case-insensitively) against the record's
// activity label, with "blocked" accepted as a short alias for
// "blocked-on-approval".
func matchesSessionStatusFilter(rec daemon.Record, filter string) bool {
	f := strings.ToLower(strings.TrimSpace(filter))
	if f == "" || f == "all" {
		return true
	}
	label := sessionActivityLabel(rec.Tempo, rec.State)
	if f == "blocked" {
		f = "blocked-on-approval"
	}
	return f == label
}

// tailMessages returns the last n messages, or all of them when there are
// fewer than n. n <= 0 returns none.
func tailMessages(msgs []discovery.TranscriptMessage, n int) []discovery.TranscriptMessage {
	if n <= 0 || len(msgs) == 0 {
		return nil
	}
	if n >= len(msgs) {
		return msgs
	}
	return msgs[len(msgs)-n:]
}

// resolveLiveWorker finds a live daemon record serving sessionID among the
// daemon's own op:list jobs — the only workers op:reply can actually
// reach. It matches the id against a job's own uuid, its short, or a
// grimoire-resume child named for the session. It deliberately does NOT
// consult `claude agents`: that registry lists agents this daemon does
// not own (op:has reports them present=false), so a short taken from it is
// unreachable and would only produce a false positive. Callers that hold
// a grimoire-side id (which never equals the daemon-assigned uuid) should
// resolve through the SessionManager first; this is the fallback for a
// session addressed by the id the daemon itself knows.
func resolveLiveWorker(client *daemon.Client, sessionID string) (daemon.Record, bool) {
	jobs, err := client.ListSessions()
	if err != nil {
		return daemon.Record{}, false
	}
	for _, j := range jobs {
		if j.SessionID == sessionID || j.Short == sessionID {
			return j, true
		}
	}
	want := "grimoire-resume-" + sessionID
	for _, j := range jobs {
		if j.Name == want {
			return j, true
		}
	}
	return daemon.Record{}, false
}

// resolveSessionRuntime resolves a session id to its live worker. It uses
// the SessionManager's id -> DaemonShort mapping first, because the
// grimoire-side id that start_session returns is NOT the daemon-assigned
// uuid that op:list is keyed by, so op:list alone cannot find our own
// freshly-spawned sessions. It falls back to op:list for a session
// addressed by the id the daemon itself knows (e.g. an external worker).
// daemonUUID is returned whenever known — even when not live — so the
// caller can locate the transcript, which is named by that uuid rather
// than by the grimoire id.
func resolveSessionRuntime(ctx *MCPContext, sessionID string) (live bool, short, daemonUUID, tempo, state, detail, needs string) {
	if ctx != nil && ctx.sessionManager != nil {
		if st, err := ctx.sessionManager.GetSessionStatus(sessionID); err == nil {
			daemonUUID = st.DaemonUUID
			if st.State != "unknown" {
				return true, st.DaemonShort, daemonUUID, st.Tempo, st.State, st.Detail, st.Needs
			}
		}
	}
	client := &daemon.Client{Logger: ctx.logger}
	if rec, ok := resolveLiveWorker(client, sessionID); ok {
		du := daemonUUID
		if du == "" {
			du = rec.SessionID
		}
		return true, rec.Short, du, rec.Tempo, rec.State, rec.Detail, rec.Needs
	}
	return false, "", daemonUUID, "", "", "", ""
}

// truncateOneLine flattens a message to a single trimmed line capped at
// max runes, so a transcript tail stays scannable in the tool result.
func truncateOneLine(s string, max int) string {
	s = strings.Join(strings.Fields(s), " ")
	r := []rune(s)
	if len(r) > max {
		return string(r[:max]) + "…"
	}
	return s
}

// registerSessionObservabilityTools wires the read-only "what is running"
// tools: a per-session status probe and a live-session lister with a
// status filter. Both read the daemon's own op:list (independent of Claude
// Code's agent registry) so fan-out can be managed from MCP directly.
func registerSessionObservabilityTools(s *server.MCPServer, ctx *MCPContext) {
	// get_session_status — live tempo/state plus a transcript tail.
	s.AddTool(
		mcp.NewTool("get_session_status",
			mcp.WithDescription("Report a session's live status (running / idle / blocked-on-approval / done / stopped / failed) plus a short tail of its transcript, so you can tell whether a delegated task is working, waiting on approval, or finished — instead of guessing."),
			mcp.WithString("session_id", mcp.Required(), mcp.Description("Full session UUID (from start_session, list_sessions or search_sessions)")),
			mcp.WithNumber("tail", mcp.Description("How many recent transcript messages to include (default 5, max 20; 0 for none)")),
		),
		func(reqCtx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			sessionID := request.GetString("session_id", "")
			if sessionID == "" {
				return sessionFolderText("Error: session_id is required"), nil
			}
			tail := int(request.GetFloat("tail", 5))
			if tail < 0 {
				tail = 0
			}
			if tail > 20 {
				tail = 20
			}

			live, short, daemonUUID, tempo, state, detail, needs := resolveSessionRuntime(ctx, sessionID)

			var sb strings.Builder
			if live {
				label := sessionActivityLabel(tempo, state)
				fmt.Fprintf(&sb, "Session %s\n  status: %s (tempo=%s, state=%s)\n", sessionID, label, tempo, state)
				if short != "" {
					fmt.Fprintf(&sb, "  worker: %s\n", short)
				}
				if detail != "" {
					fmt.Fprintf(&sb, "  detail: %s\n", detail)
				}
				if needs != "" {
					fmt.Fprintf(&sb, "  waiting for: %s\n", needs)
				}
			} else {
				fmt.Fprintf(&sb, "Session %s\n  status: not running (idle / historical / archived — no live worker)\n", sessionID)
			}

			if tail > 0 {
				// The transcript is named by the session's own uuid, which
				// for a manager-tracked session is the daemon-assigned uuid,
				// not the grimoire id — so try the id, then the daemon uuid.
				path, err := discovery.SessionPath(sessionID)
				if err != nil && daemonUUID != "" && daemonUUID != sessionID {
					path, err = discovery.SessionPath(daemonUUID)
				}
				if err == nil {
					if tr, rerr := discovery.ReadTranscript(path); rerr == nil {
						msgs := tailMessages(tr.Messages, tail)
						fmt.Fprintf(&sb, "  last %d message(s):\n", len(msgs))
						for _, m := range msgs {
							fmt.Fprintf(&sb, "   [%s] %s\n", m.Role, truncateOneLine(m.Text, 200))
						}
					} else {
						sb.WriteString("  (transcript unreadable)\n")
					}
				} else {
					sb.WriteString("  (no transcript on disk yet)\n")
				}
			}
			return sessionFolderText(sb.String()), nil
		},
	)

	// list_sessions — live workers from the daemon, filterable by status.
	s.AddTool(
		mcp.NewTool("list_sessions",
			mcp.WithDescription("List the daemon's live sessions (its own op:list, independent of Claude Code's agent registry) with their status. Use the status filter to find, e.g., only sessions blocked on approval or only idle ones to clean up. For searching historical/archived transcripts by name or content, use search_sessions instead."),
			mcp.WithString("status", mcp.Description("Filter by status: all (default), running, idle, blocked, done, failed, stopped"), mcp.Enum("all", "running", "idle", "blocked", "done", "failed", "stopped")),
		),
		func(reqCtx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			filter := request.GetString("status", "all")
			client := &daemon.Client{Logger: ctx.logger}
			jobs, err := client.ListSessions()
			if err != nil {
				return sessionFolderText(fmt.Sprintf("Daemon unreachable: %v", err)), nil
			}

			matched := make([]daemon.Record, 0, len(jobs))
			for _, j := range jobs {
				if matchesSessionStatusFilter(j, filter) {
					matched = append(matched, j)
				}
			}
			// Newest first so the freshest work is at the top.
			sort.SliceStable(matched, func(i, j int) bool {
				return matched[i].StartedAt > matched[j].StartedAt
			})

			var sb strings.Builder
			fmt.Fprintf(&sb, "%d live session(s) (filter=%s, of %d total):\n\n", len(matched), strings.ToLower(strings.TrimSpace(filter)), len(jobs))
			for _, j := range matched {
				name := j.Name
				if name == "" || strings.HasPrefix(name, "grimoire-") {
					name = "(" + j.Short + ")"
				}
				fmt.Fprintf(&sb, "- %s — %s\n  uuid: %s  cwd: %s\n", name, sessionActivityLabel(j.Tempo, j.State), j.SessionID, j.Cwd)
				if j.Detail != "" {
					fmt.Fprintf(&sb, "  detail: %s\n", truncateOneLine(j.Detail, 120))
				}
				if j.Needs != "" {
					fmt.Fprintf(&sb, "  waiting for: %s\n", truncateOneLine(j.Needs, 120))
				}
			}
			return sessionFolderText(sb.String()), nil
		},
	)
}
