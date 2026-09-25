package cmd

import (
	"context"
	"fmt"
	"strings"

	"github.com/ivanohotnikov/markdown-editor/internal/claude/daemon"
	"github.com/ivanohotnikov/markdown-editor/internal/claude/discovery"
	"github.com/mark3labs/mcp-go/mcp"
	"github.com/mark3labs/mcp-go/server"
)

// lastAssistantMessage returns the most recent assistant message, scanning
// from the end so a trailing unanswered user turn is skipped. ok is false
// when the transcript holds no assistant message yet.
func lastAssistantMessage(msgs []discovery.TranscriptMessage) (discovery.TranscriptMessage, bool) {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role == "assistant" {
			return msgs[i], true
		}
	}
	return discovery.TranscriptMessage{}, false
}

// registerSessionMessagingTools wires the spawn→message→result loop into
// MCP: send_to_session delivers a user message to a running worker
// (daemon op:reply), and get_session_result reads back the worker's latest
// answer from its transcript. Together with start_session (which takes an
// initial prompt) and get_session_status, a delegated task can be driven
// end to end from MCP without matching handles by hand.
func registerSessionMessagingTools(s *server.MCPServer, ctx *MCPContext) {
	// send_to_session — deliver a message to a running worker.
	s.AddTool(
		mcp.NewTool("send_to_session",
			mcp.WithDescription("Send a user message to a RUNNING session's worker (like typing into its chat), without attaching a terminal. Use it to give a delegated session follow-up instructions. The session must be live — start it (or resume it) with start_session first. Read the reply back with get_session_result or get_session_status."),
			mcp.WithString("session_id", mcp.Required(), mcp.Description("Full session UUID of a running session (from start_session / list_sessions)")),
			mcp.WithString("text", mcp.Required(), mcp.Description("The message to deliver to the session")),
		),
		func(reqCtx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			sessionID := request.GetString("session_id", "")
			text := request.GetString("text", "")
			if sessionID == "" || text == "" {
				return sessionFolderText("Error: session_id and text are required"), nil
			}

			// Resolve the live worker through the shared runtime resolver: it
			// maps the grimoire-side id start_session returns to the live
			// worker's daemon short via the SessionManager, then falls back to
			// op:list. This is why an earlier version reported "no live
			// worker" for a session that was in fact running: op:list is keyed
			// by the worker's own uuid, not the id the caller holds.
			live, short, _, _, _, _, _ := resolveSessionRuntime(ctx, sessionID)
			if !live || short == "" {
				return sessionFolderText(fmt.Sprintf(
					"Session %s has no live worker to receive the message. Start or resume it with start_session (resume_from=%s), then send again.",
					sessionID, sessionID)), nil
			}
			client := &daemon.Client{Logger: ctx.logger}
			if err := client.Reply(short, text); err != nil {
				return sessionFolderText(fmt.Sprintf("Error delivering message to %s (worker %s): %v", sessionID, short, err)), nil
			}
			return sessionFolderText(fmt.Sprintf(
				"Delivered message to session %s (worker %s). Read the reply with get_session_result once it stops working (poll get_session_status).",
				sessionID, short)), nil
		},
	)

	// get_session_result — read back the worker's latest answer.
	s.AddTool(
		mcp.NewTool("get_session_result",
			mcp.WithDescription("Return a session's latest assistant answer (its result so far) from the transcript, plus whether the worker is still running. Use it to collect the outcome of a delegated task. If the session is still running, the answer may be partial — poll get_session_status until it is idle/done, then read the final result."),
			mcp.WithString("session_id", mcp.Required(), mcp.Description("Full session UUID (from start_session / list_sessions)")),
		),
		func(reqCtx context.Context, request mcp.CallToolRequest) (*mcp.CallToolResult, error) {
			sessionID := request.GetString("session_id", "")
			if sessionID == "" {
				return sessionFolderText("Error: session_id is required"), nil
			}

			live, _, daemonUUID, tempo, state, _, _ := resolveSessionRuntime(ctx, sessionID)

			// The transcript is named by the session's own uuid, which for a
			// manager-tracked session is the daemon-assigned uuid, not the
			// grimoire id — so try the id, then the daemon uuid.
			path, err := discovery.SessionPath(sessionID)
			if err != nil && daemonUUID != "" && daemonUUID != sessionID {
				path, err = discovery.SessionPath(daemonUUID)
			}
			if err != nil {
				return sessionFolderText(fmt.Sprintf("No transcript on disk for %s yet — the session may not have produced output. (running=%v)", sessionID, live)), nil
			}
			tr, err := discovery.ReadTranscript(path)
			if err != nil {
				return sessionFolderText(fmt.Sprintf("Error reading transcript for %s: %v", sessionID, err)), nil
			}
			msg, ok := lastAssistantMessage(tr.Messages)
			if !ok {
				return sessionFolderText(fmt.Sprintf("Session %s has no assistant reply yet (running=%v).", sessionID, live)), nil
			}

			var sb strings.Builder
			if live {
				label := sessionActivityLabel(tempo, state)
				fmt.Fprintf(&sb, "Session %s is still live (%s) — this result may be partial.\n\n", sessionID, label)
			} else {
				fmt.Fprintf(&sb, "Session %s has no live worker — this is its final recorded answer.\n\n", sessionID)
			}
			sb.WriteString("Latest assistant message:\n")
			sb.WriteString(msg.Text)
			return sessionFolderText(sb.String()), nil
		},
	)
}
