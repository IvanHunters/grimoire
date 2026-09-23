import apiClient from './client'

// A user-made grouping of Claude sessions. Unlike the status tiers
// (ждёт / в работе / готово), which the daemon derives from live worker
// state, a folder is assigned by hand and never changes on its own.
export interface SessionFolder {
  id: string
  name: string
  position: number
  createdAt: string
}

// One session's place in a folder. `name` and `cwd` are a snapshot taken
// when the session was filed: a session killed before it wrote a
// transcript leaves every listing the sidebar can read, and then this is
// the only remaining record of what the user put in the folder.
export interface SessionFolderMember {
  sessionId: string
  folderId: string
  name?: string
  cwd?: string
  /**
   * Where this session's transcript lives, when that differs from its
   * id. A worker running under THIS uuid is this session running: the
   * sidebar needs that up front, or a working session is drawn as
   * stopped and clicking it opens a read-only transcript.
   */
  daemonUuid?: string
  /**
   * Live state of the worker running this session, resolved by the
   * backend. Present only while something is actually running, and it
   * covers the case the sidebar cannot see on its own: a worker that
   * answers to a different id than the one the session was filed under.
   */
  tempo?: string
  state?: string
  detail?: string
  needs?: string
  /** The id the worker answers to — attach to THIS, not to the filed id. */
  liveSessionId?: string
  addedAt: string
}

// The sidebar needs both halves on every load — the folders to draw the
// chips and sections, and the membership map to place each session — so
// the backend returns them together.
export interface SessionFoldersSnapshot {
  folders: SessionFolder[]
  /** session id → membership. A session appears in at most one folder. */
  members: Record<string, SessionFolderMember>
}

export const sessionFoldersAPI = {
  async list(): Promise<SessionFoldersSnapshot> {
    const response = await apiClient.get<SessionFoldersSnapshot>('/session-folders')
    return {
      folders: response.data.folders ?? [],
      members: response.data.members ?? {},
    }
  },

  async create(name: string): Promise<SessionFolder> {
    const response = await apiClient.post<SessionFolder>('/session-folders', { name })
    return response.data
  },

  async rename(folderId: string, name: string): Promise<SessionFolder> {
    const response = await apiClient.put<SessionFolder>(`/session-folders/${encodeURIComponent(folderId)}`, { name })
    return response.data
  },

  async remove(folderId: string): Promise<void> {
    await apiClient.delete(`/session-folders/${encodeURIComponent(folderId)}`)
  },

  /**
   * Pins a session to a folder, moving it out of any folder it was in.
   * Pass the name and cwd shown in the sidebar: they are stored with the
   * membership so the row survives the session itself disappearing.
   */
  async assign(folderId: string, sessionId: string, name?: string, cwd?: string): Promise<void> {
    await apiClient.put(
      `/session-folders/${encodeURIComponent(folderId)}/sessions/${encodeURIComponent(sessionId)}`,
      { name: name ?? '', cwd: cwd ?? '' },
    )
  },

  /** Unpins a session. This is how a folder gets emptied. */
  async unpin(sessionId: string): Promise<void> {
    await apiClient.delete(`/session-folders/members/${encodeURIComponent(sessionId)}`)
  },
}
