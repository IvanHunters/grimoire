import apiClient from './client'
import { sessionPath } from './sessionPaths'
import type { ClaudeSession } from '../types/claude'
import type { CompactStats } from '../utils/compactSummary'

// CompactOutcome is the result of a Compact request, flattened so the
// caller never has to branch on an HTTP status or catch a throw. A 404
// (the id does not resolve to a transcript) is a distinct, expected
// outcome rather than an error — the button used to swallow it silently,
// which read as "Compact does nothing".
export interface CompactOutcome {
  kind: 'ok' | 'notfound' | 'error'
  stats?: CompactStats
  message?: string
}

// SessionStatus is the live state of a session — fresh from the claude
// daemon (when daemon-backed) or synthesized (for subprocess sessions).
// Use the chat polling hook to keep this in sync with what the chat is
// actually doing.
export interface SessionStatus {
  sessionId: string
  daemonBacked: boolean
  daemonShort?: string
  daemonUuid?: string
  tempo: 'idle' | 'active' | 'blocked' | 'unknown'
  state: 'working' | 'blocked' | 'done' | 'failed' | 'stopped' | 'running' | 'unknown'
  detail: string
  needs: string
}

// SessionLiveState is the subset of the live daemon record useful for
// status badges in list views. Null when the session is historical-only.
export interface SessionLiveState {
  tempo: string
  state: string
  detail: string
  needs: string
}

// SessionListItem is the merged view of a session for SessionsPanel.
// Backend joins live (daemon) and historical (JSONL on disk) by sessionId.
export interface SessionListItem {
  sessionId: string
  daemonShort?: string
  name: string
  firstPrompt: string
  cwd: string
  gitBranch?: string
  startedAt: string
  lastActivity: string
  sizeBytes: number
  live?: SessionLiveState | null
  jsonlPath: string
  /** True for sessions imported from .jsonl uploads that landed in the
   *  "-imported" bucket (no cwd metadata in the source transcript). */
  imported?: boolean
}

// SessionSearchHit is one match from global transcript search.
export interface SessionSearchHit {
  sessionId: string
  sessionName: string // matches TranscriptViewer header (ai-title or first prompt)
  sessionDir: string
  cwd: string
  snippet: string
  role: 'user' | 'assistant'
  lineNumber: number
  // Where the session lives now. Archived and deleted ones need a
  // restore before they can be opened.
  state?: SessionState
}

// TranscriptMessage is one chat-bubble-worthy event from a JSONL.
// LineNumber refers to the source JSONL line — useful for scroll-to-match
// when opening from a search hit.
export interface TranscriptMessage {
  uuid: string
  lineNumber: number
  role: 'user' | 'assistant'
  timestamp: string
  text: string
  hasTools: boolean
  toolUses?: string[]
  isError?: boolean
}

export interface TranscriptHeader {
  sessionId: string
  name: string
  cwd: string
  gitBranch?: string
  claudeVersion?: string
  startedAt: string
  messageCount: number
}

export interface Transcript {
  header: TranscriptHeader
  messages: TranscriptMessage[]
}

export type SessionState = 'active' | 'archived' | 'deleted'

// One session sitting on the archive or trash shelf.
export interface StoredSession {
  sessionId: string
  kind: 'archive' | 'trash'
  state: SessionState
  name: string
  cwd: string
  sizeBytes: number
  movedAt: string
}

// Result of archiving or restoring: `path` and `cwd` are what a resume
// needs, since claude --resume finds a transcript by (cwd, uuid).
export interface StoredSessionAction {
  sessionId: string
  state: SessionState
  dir?: string
  path?: string
  cwd?: string
  from?: SessionState
}

export const sessionsAPI = {
  listActiveSessions: async (): Promise<ClaudeSession[]> => {
    const response = await apiClient.get<ClaudeSession[]>('/sessions')
    return response.data
  },

  deleteSession: async (sessionId: string, opts: { deleteTranscript?: boolean } = {}): Promise<void> => {
    const params: Record<string, string> = {}
    if (opts.deleteTranscript) params.transcript = 'true'
    await apiClient.delete(sessionPath(sessionId), { params })
  },

  // Stop the worker and leave the transcript alone. This is what a
  // "kill" must do: the session stays listed and resumable, only the
  // process goes away.
  // Stops the worker and nothing else: the transcript stays in place and
  // the session can be resumed. Deliberately NOT the DELETE route —
  // there, one query parameter away, sits the branch that moves the
  // transcript to trash.
  killSession: async (sessionId: string): Promise<void> => {
    await apiClient.post(sessionPath(sessionId, '/kill'))
  },

  // Put a session away: worker stops, transcript moves to the archive
  // shelf. It leaves the active list but stays searchable and can be
  // restored.
  archiveSession: async (sessionId: string): Promise<StoredSessionAction> => {
    const response = await apiClient.post<StoredSessionAction>(sessionPath(sessionId, '/archive'))
    return response.data
  },

  // Bring an archived or deleted session back into its project dir.
  // The returned cwd is what a subsequent start has to run in.
  restoreSession: async (sessionId: string): Promise<StoredSessionAction> => {
    const response = await apiClient.post<StoredSessionAction>(sessionPath(sessionId, '/restore'))
    return response.data
  },

  // Everything on the shelves, newest first. Pass a kind to narrow.
  listStoredSessions: async (kind?: 'archive' | 'trash'): Promise<StoredSession[]> => {
    const params = kind ? { kind } : undefined
    const response = await apiClient.get<{ entries: StoredSession[] }>('/sessions/store', { params })
    return response.data.entries ?? []
  },

  renameSession: async (sessionId: string, name: string): Promise<void> => {
    await apiClient.put(sessionPath(sessionId, '/name'), { name })
  },

  // Where this session's transcript actually lives. A quick terminal is
  // addressed by a `global-*` handle while claude writes the JSONL under
  // the worker's own uuid; the backend records that mapping so a stopped
  // session can still be opened. An empty daemonUuid means no mapping —
  // normal for a session addressed by its own uuid.
  transcriptRef: async (
    sessionId: string,
  ): Promise<{ daemonUuid: string; hasTranscript: boolean; hasLiveWorker: boolean }> => {
    const response = await apiClient.get<{
      sessionId: string
      daemonUuid: string
      hasTranscript: boolean
      hasLiveWorker: boolean
    }>(sessionPath(sessionId, '/transcript-ref'))
    return {
      daemonUuid: response.data.daemonUuid || '',
      hasTranscript: Boolean(response.data.hasTranscript),
      // Asked of the daemon, so it stays true for a session the
      // manager's listing lost track of after a restart.
      hasLiveWorker: Boolean(response.data.hasLiveWorker),
    }
  },

  getStatus: async (sessionId: string): Promise<SessionStatus> => {
    const response = await apiClient.get<SessionStatus>(sessionPath(sessionId, '/status'))
    return response.data
  },

  // Pass cwd to scope to one project, or omit for an all-projects view.
  listByProject: async (cwd?: string): Promise<SessionListItem[]> => {
    const params = cwd ? { cwd } : undefined
    const response = await apiClient.get<SessionListItem[]>('/sessions/by-project', { params })
    return response.data
  },

  // Substring search across user/assistant message bodies in every
  // transcript. Pass cwd to scope; default limit 100. Pass signal to
  // cancel an in-flight search when the query changes — the backend
  // honours request cancellation and stops scanning, so a superseded
  // search does not keep a full-corpus scan running server-side.
  search: async (
    q: string,
    opts: { cwd?: string; limit?: number; signal?: AbortSignal } = {},
  ): Promise<SessionSearchHit[]> => {
    const params: Record<string, string | number> = { q }
    if (opts.cwd) params.cwd = opts.cwd
    if (opts.limit) params.limit = opts.limit
    const response = await apiClient.get<SessionSearchHit[]>('/sessions/search', {
      params,
      signal: opts.signal,
    })
    return response.data
  },

  // Read the full parsed transcript for read-only viewing. Backend
  // filters out metadata events; we get clean user/assistant messages.
  getTranscript: async (sessionId: string): Promise<Transcript> => {
    const response = await apiClient.get<Transcript>(sessionPath(sessionId, '/transcript'))
    return response.data
  },

  // Upload one or more .jsonl transcripts to import them into the
  // claude projects tree. Backend picks the project subdirectory from
  // the JSONL's cwd field; sessions without one go to "-imported".
  // Returns per-file results so partial failures surface in UI.
  importTranscripts: async (files: File[]): Promise<ImportFileResult[]> => {
    const form = new FormData()
    for (const f of files) form.append('file', f, f.name)
    const response = await apiClient.post<ImportFileResult[]>('/sessions/import', form, {
      headers: { 'Content-Type': 'multipart/form-data' },
    })
    return response.data
  },

  // Deterministically shrink a session's on-disk transcript. Uses raw
  // fetch (not apiClient) so a 404 is a value, not a throw: the backend
  // returns 404 when the id does not resolve to any transcript, which is
  // an expected case the caller must show rather than hide. dropUsage adds
  // the heavier pass that also strips message.usage — the bulk left on an
  // already-stubbed session. generate_ledger is always on.
  compactSession: async (
    sessionId: string,
    opts: { dropUsage?: boolean } = {},
  ): Promise<CompactOutcome> => {
    try {
      const body: Record<string, unknown> = { generate_ledger: true }
      if (opts.dropUsage) body.drop_usage = true
      const r = await fetch(`/api${sessionPath(sessionId, '/compact')}`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(body),
      })
      if (r.status === 404) return { kind: 'notfound' }
      if (!r.ok) return { kind: 'error', message: `HTTP ${r.status}` }
      const stats = (await r.json()) as CompactStats
      return { kind: 'ok', stats }
    } catch (err) {
      return { kind: 'error', message: (err as Error).message }
    }
  },
}

export interface ImportFileResult {
  filename: string
  result?: {
    sessionId: string
    path: string
    cwd: string
    messages: number
  }
  error?: string
}
