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

// The sidebar needs both halves on every load — the folders to draw the
// chips and sections, and the membership map to place each session — so
// the backend returns them together.
export interface SessionFoldersSnapshot {
  folders: SessionFolder[]
  /** session id → folder id. A session appears in at most one folder. */
  members: Record<string, string>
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

  /** Pins a session to a folder, moving it out of any folder it was in. */
  async assign(folderId: string, sessionId: string): Promise<void> {
    await apiClient.put(
      `/session-folders/${encodeURIComponent(folderId)}/sessions/${encodeURIComponent(sessionId)}`,
    )
  },

  /** Unpins a session. This is how a folder gets emptied. */
  async unpin(sessionId: string): Promise<void> {
    await apiClient.delete(`/session-folders/members/${encodeURIComponent(sessionId)}`)
  },
}
