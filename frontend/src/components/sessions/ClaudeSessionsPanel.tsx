import { useState, useEffect, useRef } from 'react'
import { Terminal, ChevronDown, ChevronUp, Settings2, Folder, X } from 'lucide-react'
import ContextMenu, { type ContextMenuItem } from '../common/ContextMenu'
import { sessionsAPI, type SessionListItem, type StoredSession } from '../../api/sessions'
import { sessionJsonlUrl } from '../../api/sessionPaths'
import { sessionFoldersAPI, type SessionFolder, type SessionFolderMember } from '../../api/sessionFolders'
import { tasksAPI } from '../../api/tasks'
import type { ClaudeSession } from '../../types/claude'
import { SessionStatusPill, formatSessionAge, formatSessionDate } from './SessionStatusPill'
import { getOpenSessions, subscribeOpenSessions } from '../../utils/openSessions'
import { folderTint } from '../../utils/folderTint'
import { killableSessions } from '../../utils/killable'

/**
 * ClaudeSessionsPanel renders the "Claude Sessions" section that lives
 * at the bottom of the main Sidebar AND the TasksPage sidebar. It owns
 * its own data loading, drag-to-reorder, rename, context-menu, and the
 * resize handle above the list. Mount it in any sidebar — the
 * `session-order` localStorage key is shared so the user's manual
 * ordering survives navigation between pages.
 *
 * Two click destinations:
 *   - note-bound session (`note-<noteId>`) → onOpenChatWithNote(noteId)
 *     so the page can open the primary note chat.
 *   - any other id (Quick Terminal, task session, raw daemon UUID) →
 *     onAttachToSession(id, name) — the page should pop ResumeChatModal
 *     in mode='attach' so we connect to the live PTY without spawning.
 */
export interface ClaudeSessionsPanelProps {
  isMobile?: boolean
  /** Currently-attached session — used for the purple-active highlight. */
  activeSessionId?: string
  /** Called when the user clicks a non-note session (or when no
   *  onOpenChatWithNote is provided). The page opens its ordinary chat
   *  panel. `resumeFrom` is the transcript to continue when the session
   *  is not running; absent when it already has a worker. */
  onAttachToSession?: (sessionId: string, name: string, resumeFrom?: string) => void
  /** Called when user clicks a `note-<id>` session. */
  onOpenChatWithNote?: (noteId: string) => void
  /** Called after sessionsAPI.deleteSession succeeds (e.g. to close a
   *  currently-open chat panel). */
  onSessionDeleted?: (sessionId: string) => void
  /** Mobile only: close the parent sidebar after a click. */
  onMobileClose?: () => void
}

const LS_COLLAPSED = 'claude-sessions-collapsed'
const LS_HEIGHT = 'claude-sessions-height'
const LS_ORDER = 'session-order' // shared with all sidebars
// Which folder sections are rolled up. Folder membership itself lives in
// MongoDB (it follows the user across browsers); only this bit of view
// state is local, because a section being open is per-screen, not per-user.
const LS_FOLDERS_COLLAPSED = 'session-folders-collapsed'
// Whether the folder-filter chip strip is expanded. Collapsed by default: the
// strip is a secondary filter and there can be dozens of folders, so a flat
// always-on chip list would push the session list off-screen.
const LS_FOLDER_STRIP = 'session-folder-strip-open'

/**
 * A row in the sessions list. `missing` marks a row rebuilt from a
 * folder membership because the session itself can no longer be found
 * anywhere — killed before it wrote a transcript, so it left the live
 * list, by-project and the archive shelf alike. The folder is then the
 * only record that it ever existed, and dropping the row would silently
 * empty a folder the user filled on purpose.
 */
type PanelSession = ClaudeSession & { missing?: boolean }

/**
 * Mints the id for a new quick terminal, in the same `global-<rand>`
 * shape GlobalTerminalPanel uses for the tabs it creates itself — the
 * sidebar and the panel have to agree on it, because the sidebar files
 * the session under this id before the panel opens a PTY for it.
 */
function newQuickTerminalId(): string {
  return `global-${Math.random().toString(36).slice(2, 8)}`
}

export function ClaudeSessionsPanel({
  isMobile,
  activeSessionId,
  onAttachToSession,
  onOpenChatWithNote,
  onSessionDeleted,
  onMobileClose,
}: ClaudeSessionsPanelProps) {
  const [sessions, setSessions] = useState<ClaudeSession[]>([])
  // ALL sessions on disk (active + historical), from listByProject. Only
  // used to widen the filter pool so a name/content query finds sessions
  // that aren't currently live (the active list alone missed e.g. an
  // "Ignite Client" historical session).
  const [allItems, setAllItems] = useState<SessionListItem[]>([])
  // Sessions that were put away — archived on purpose, or deleted.
  // They are absent from every live listing because their transcript
  // left the project dir, so they are loaded separately and folded into
  // the filter pool, marked with where they came from. Loaded once and
  // on refresh rather than on the 3s poll: the shelves change rarely and
  // walking them is more work than listing live workers.
  const [stored, setStored] = useState<StoredSession[]>([])
  // taskTitles maps task-id → human title so note-task-<id> sessions
  // can show their task's real name in the panel instead of the
  // claude-auto-renamed "Load and review task details" that comes
  // back from the daemon. Fetched once on mount, then refreshed when
  // sessions list changes (cheap; /api/tasks returns metadata only).
  const [taskTitles, setTaskTitles] = useState<Record<string, string>>({})
  const [collapsed, setCollapsed] = useState<boolean>(() => {
    return localStorage.getItem(LS_COLLAPSED) === 'true'
  })
  const [height, setHeight] = useState<number>(() => {
    const raw = localStorage.getItem(LS_HEIGHT)
    const n = raw ? parseInt(raw, 10) : 200
    return Number.isFinite(n) && n >= 80 ? n : 200
  })
  const [order, setOrder] = useState<string[]>(() => {
    try { return JSON.parse(localStorage.getItem(LS_ORDER) ?? '[]') } catch { return [] }
  })
  const [dragId, setDragId] = useState<string | null>(null)
  // Drag target is tracked by session id, not by row index: the list
  // now also contains folder headers, so a row index no longer lines
  // up with a position in orderedSessions and reordering would drop
  // the session in the wrong slot.
  const [dragOverId, setDragOverId] = useState<string | null>(null)
  // Folder currently under a dragged session — drives the drop highlight
  // on both the chip row and the section headers.
  const [dragOverFolderId, setDragOverFolderId] = useState<string | null>(null)
  const [renamingId, setRenamingId] = useState<string | null>(null)
  const [renameValue, setRenameValue] = useState('')
  // Sidebar filter: by status tier and by a free-text query (matches the
  // session name locally, plus transcript CONTENT via the search API).
  const [statusFilter, setStatusFilter] = useState<'all' | 'needs' | 'working' | 'ready'>('all')
  const [query, setQuery] = useState('')
  // User-made folders and the session→folder map, both from the backend.
  const [folders, setFolders] = useState<SessionFolder[]>([])
  const [folderMembers, setFolderMembers] = useState<Record<string, SessionFolderMember>>({})
  // Drilled-into folder. While set, the list shows ONLY that folder's
  // sessions and ignores the status tiers entirely — inside a folder the
  // user groups by topic, and whether a session is ждёт or готово is not
  // what they are asking about.
  const [activeFolderId, setActiveFolderId] = useState<string | null>(null)
  const [collapsedFolders, setCollapsedFolders] = useState<Set<string>>(() => {
    try { return new Set(JSON.parse(localStorage.getItem(LS_FOLDERS_COLLAPSED) ?? '[]') as string[]) } catch { return new Set() }
  })
  // The folder-filter chip strip starts collapsed (see LS_FOLDER_STRIP).
  const [folderStripOpen, setFolderStripOpen] = useState<boolean>(() => {
    return localStorage.getItem(LS_FOLDER_STRIP) === 'open'
  })
  const [contentHitIds, setContentHitIds] = useState<Set<string>>(new Set())
  // Debounced content search — union its session ids into the visible set
  // so a query also surfaces sessions matched by transcript text, not just
  // by name. Cleared when the query is short/empty.
  useEffect(() => {
    let cancelled = false
    const controller = new AbortController()
    const t = window.setTimeout(() => {
      const q = query.trim()
      if (q.length < 2) { if (!cancelled) setContentHitIds(new Set()); return }
      sessionsAPI.search(q, { limit: 100, signal: controller.signal })
        .then((hits) => { if (!cancelled) setContentHitIds(new Set(hits.map((h) => h.sessionId))) })
        .catch(() => { /* transient/aborted search — keep prior hits */ })
    }, 250)
    // Abort the in-flight request too, not just drop its result: the
    // backend stops its scan when the request is cancelled, so a
    // superseded query does not leave a full-corpus scan running.
    return () => { cancelled = true; window.clearTimeout(t); controller.abort() }
  }, [query])
  // Session ids currently open in a live UI surface — the active Quick
  // Terminal tab and any chat/attach modal (ResumeChatModal) — published
  // to the in-memory openSessions store. This is what the sidebar
  // highlights as "open"; it resets on reload and follows what's actually
  // on screen, unlike a persisted localStorage tab list.
  const [modalOpenIds, setModalOpenIds] = useState<Set<string>>(() => getOpenSessions())
  useEffect(() => subscribeOpenSessions(() => setModalOpenIds(getOpenSessions())), [])
  const [contextMenu, setContextMenu] = useState<{ visible: boolean; x: number; y: number; items: ContextMenuItem[] }>({
    visible: false, x: 0, y: 0, items: [],
  })
  const resizeRef = useRef<HTMLDivElement>(null)

  useEffect(() => {
    const loadStored = () => {
      sessionsAPI
        .listStoredSessions()
        .then(setStored)
        .catch(() => {})
    }
    loadStored()
    window.addEventListener('claude-sessions-refresh', loadStored)
    return () => window.removeEventListener('claude-sessions-refresh', loadStored)
  }, [])

  // Persist collapse + height changes locally.
  useEffect(() => { localStorage.setItem(LS_COLLAPSED, String(collapsed)) }, [collapsed])
  useEffect(() => { localStorage.setItem(LS_HEIGHT, String(height)) }, [height])
  useEffect(() => {
    localStorage.setItem(LS_FOLDERS_COLLAPSED, JSON.stringify([...collapsedFolders]))
  }, [collapsedFolders])
  useEffect(() => { localStorage.setItem(LS_FOLDER_STRIP, folderStripOpen ? 'open' : 'closed') }, [folderStripOpen])

  // Polled on the same tick as the sessions, not loaded once: the
  // membership now carries each session's LIVE state (the backend
  // resolves it, because a resumed session's worker answers to a
  // different id than the row was filed under). Loading it once meant a
  // session started from Continue showed no status until the page was
  // reloaded.
  useEffect(() => {
    let cancelled = false
    const loadFolders = () => {
      sessionFoldersAPI
        .list()
        .then((snapshot) => {
          if (cancelled) return
          setFolders(snapshot.folders)
          setFolderMembers(snapshot.members)
        })
        .catch((err) => {
          // Keep whatever we already have: a failed refresh should leave
          // the sidebar grouped as it was, not collapse every folder into
          // "unfiled" and make sessions look like they lost their folder.
          console.error('failed to load session folders', err)
        })
    }
    loadFolders()
    const poll = window.setInterval(loadFolders, 3000)
    window.addEventListener('claude-sessions-refresh', loadFolders)
    return () => {
      cancelled = true
      window.clearInterval(poll)
      window.removeEventListener('claude-sessions-refresh', loadFolders)
    }
  }, [])

  // The snapshot is taken from the row the user is looking at, which is
  // the last moment the session is guaranteed to be describable: killed
  // sessions with no transcript leave every listing for good.
  const assignToFolder = async (sessionId: string, folderId: string) => {
    const known = sessionSnapshot(sessionId)
    try {
      await sessionFoldersAPI.assign(folderId, sessionId, known.name, known.cwd)
      setFolderMembers((prev) => ({
        ...prev,
        [sessionId]: {
          sessionId,
          folderId,
          name: known.name || prev[sessionId]?.name,
          cwd: known.cwd || prev[sessionId]?.cwd,
          addedAt: prev[sessionId]?.addedAt ?? new Date().toISOString(),
        },
      }))
    } catch (err) {
      console.error('failed to move session into folder', err)
      alert('Не удалось положить сессию в папку')
    }
  }

  const unpinFromFolder = async (sessionId: string) => {
    try {
      await sessionFoldersAPI.unpin(sessionId)
      setFolderMembers((prev) => {
        const next = { ...prev }
        delete next[sessionId]
        return next
      })
    } catch (err) {
      console.error('failed to unpin session', err)
      alert('Не удалось открепить сессию от папки')
    }
  }

  const createFolderWithSession = async (sessionId: string | null) => {
    const raw = window.prompt('Название папки:')
    if (raw == null) return
    const name = raw.trim()
    if (!name) return
    try {
      const folder = await sessionFoldersAPI.create(name)
      setFolders((prev) => [...prev, folder])
      if (sessionId) await assignToFolder(sessionId, folder.id)
    } catch (err) {
      console.error('failed to create folder', err)
      alert('Не удалось создать папку')
    }
  }

  const renameFolder = async (folder: SessionFolder) => {
    const raw = window.prompt('Новое название папки:', folder.name)
    if (raw == null) return
    const name = raw.trim()
    if (!name || name === folder.name) return
    try {
      const updated = await sessionFoldersAPI.rename(folder.id, name)
      setFolders((prev) => prev.map((f) => (f.id === folder.id ? updated : f)))
    } catch (err) {
      console.error('failed to rename folder', err)
      alert('Не удалось переименовать папку')
    }
  }

  // Deleting a folder unfiles its sessions (the backend drops the
  // memberships); the sessions themselves are untouched.
  const deleteFolder = async (folder: SessionFolder) => {
    if (!window.confirm(`Удалить папку «${folder.name}»? Сессии останутся, просто выйдут из папки.`)) return
    try {
      await sessionFoldersAPI.remove(folder.id)
      setFolders((prev) => prev.filter((f) => f.id !== folder.id))
      setFolderMembers((prev) => {
        const next: Record<string, SessionFolderMember> = {}
        for (const [sid, member] of Object.entries(prev)) {
          if (member.folderId !== folder.id) next[sid] = member
        }
        return next
      })
      setActiveFolderId((cur) => (cur === folder.id ? null : cur))
    } catch (err) {
      console.error('failed to delete folder', err)
      alert('Не удалось удалить папку')
    }
  }

  // Start a fresh session already filed in a folder. A quick terminal is
  // just a `global-*` id the terminal panel opens a PTY for, so the id is
  // minted here, named and filed BEFORE the tab exists: by the time the
  // worker comes up it already belongs to the folder, with no window in
  // which a new session sits unfiled and has to be dragged in by hand.
  const createSessionInFolder = async (folder: SessionFolder) => {
    const raw = window.prompt(`Название сессии в папке «${folder.name}»:`)
    if (raw == null) return
    const name = raw.trim()
    if (!name) return

    const sessionId = newQuickTerminalId()
    try {
      // Name first: the rename endpoint upserts, so the name is waiting
      // for the worker rather than racing it.
      await sessionsAPI.renameSession(sessionId, name)
      await sessionFoldersAPI.assign(folder.id, sessionId, name)
      setFolderMembers((prev) => ({
        ...prev,
        [sessionId]: { sessionId, folderId: folder.id, name, addedAt: new Date().toISOString() },
      }))
    } catch (err) {
      console.error('failed to create session in folder', err)
      alert('Не удалось создать сессию в папке')
      return
    }

    // Hand the tab to the terminal panel the same way the sidebar
    // already removes one: through its localStorage list plus the
    // changed event it listens to.
    try {
      const rawTabs = localStorage.getItem('global-terminal-tabs')
      const tabs = rawTabs ? (JSON.parse(rawTabs) as Array<{ sessionId: string; label: string }>) : []
      tabs.push({ sessionId, label: name })
      localStorage.setItem('global-terminal-tabs', JSON.stringify(tabs))
      window.dispatchEvent(new CustomEvent('global-terminal-tabs-changed'))
    } catch (err) {
      console.error('failed to add the terminal tab', err)
    }
    // Open the terminal panel on the new tab. Without this the session
    // exists and is filed, but nothing is on screen and it reads as if
    // the click did nothing.
    window.dispatchEvent(new CustomEvent('open-global-terminal', { detail: { sessionId } }))
    if (isMobile) onMobileClose?.()
  }

  const toggleFolderCollapsed = (folderId: string) => {
    setCollapsedFolders((prev) => {
      const next = new Set(prev)
      if (next.has(folderId)) next.delete(folderId)
      else next.add(folderId)
      return next
    })
  }

  // Fetch task titles once when there's at least one note-task-* session
  // we can't already label. Refresh on a 60s tick — task titles rarely
  // change and the user can manually rename via context menu anyway.
  useEffect(() => {
    const hasUnknownTaskSession = sessions.some(
      (s) => s.id.startsWith('note-task-') &&
        !taskTitles[s.id.slice('note-task-'.length)],
    )
    if (!hasUnknownTaskSession && Object.keys(taskTitles).length > 0) return
    let cancelled = false
    tasksAPI.list().then((all) => {
      if (cancelled) return
      const map: Record<string, string> = {}
      for (const t of all) {
        if (t.id && t.title) map[t.id] = t.title
      }
      setTaskTitles(map)
    }).catch(() => {})
    return () => { cancelled = true }
  }, [sessions, taskTitles])

  // Load + poll live sessions from /api/sessions (the in-memory
  // manager listing keyed by grimoire id). We use this instead of
  // by-project so:
  //   - `note-task-<taskId>` keys are preserved (NOT replaced by the
  //     daemon's UUID), which means the click handler can find the
  //     right task and show its real title — not the Haiku-renamed
  //     "Load and review task details" name that claude auto-generates.
  //   - `global-<id>` and `note-<noteId>` keys stay grimoire-side too.
  // We then enrich with status fields by joining against by-project on
  // the daemon UUID.
  useEffect(() => {
    let cancelled = false
    const load = async () => {
      try {
        const [grimoireSessions, byProject] = await Promise.all([
          sessionsAPI.listActiveSessions(),
          sessionsAPI.listByProject().catch(() => [] as Awaited<ReturnType<typeof sessionsAPI.listByProject>>),
        ])
        if (cancelled) return
        // Index by-project entries by their JSONL/daemon UUID so we
        // can copy live tempo/state/detail/needs back onto the
        // grimoire-keyed rows.
        const byUuid: Record<string, typeof byProject[number]> = {}
        for (const item of byProject) {
          byUuid[item.sessionId] = item
        }
        // grimoire-keyed shape directly (ClaudeSession ↔ models.ClaudeSession
        // returned by /api/sessions). Enrich with live status if we can
        // join by the session's UUID — for note-task/note sessions the
        // grimoire id IS keyed differently so the join may miss; that's
        // fine, the row still renders with the name and click works.
        const liveSessions = grimoireSessions.map((s) => {
          // ClaudeSession from ListActiveSessions already carries
          // tempo/state/detail/needs — and crucially the backend applies a
          // staleness downgrade (tempo active→idle when the JSONL hasn't
          // been written for >30s). by-project reports the RAW daemon tempo
          // with no such downgrade, so it must only FILL IN fields the
          // backend row lacks (e.g. note-task-* sessions by-project doesn't
          // key by the grimoire id), never OVERRIDE ones already present —
          // otherwise a long-idle session flips back to "working" because
          // by-project still says tempo=active.
          const match = Object.values(byUuid).find((b) =>
            b.daemonShort && b.name === s.name && !!b.live
          )
          if (!match || !match.live) return s
          return {
            ...s,
            tempo: s.tempo ?? match.live.tempo,
            state: s.state ?? match.live.state,
            detail: s.detail ?? match.live.detail,
            needs: s.needs ?? match.live.needs,
          }
        })
        setSessions(liveSessions)
        setAllItems(byProject)
      } catch (err) {
        console.error('Failed to load Claude sessions:', err)
      }
    }
    load()
    const interval = window.setInterval(load, 3000)
    const refreshHandler = () => load()
    window.addEventListener('claude-sessions-refresh', refreshHandler)
    return () => {
      cancelled = true
      clearInterval(interval)
      window.removeEventListener('claude-sessions-refresh', refreshHandler)
    }
  }, [])

  // Resize: vertical drag pinned to the bottom of the parent sidebar.
  const handleResizeStart = (e: React.MouseEvent) => {
    e.preventDefault()
    const startY = e.clientY
    const startHeight = height
    const onMove = (mv: MouseEvent) => {
      const delta = startY - mv.clientY
      const next = Math.max(80, Math.min(600, startHeight + delta))
      setHeight(next)
    }
    const onUp = () => {
      document.removeEventListener('mousemove', onMove)
      document.removeEventListener('mouseup', onUp)
    }
    document.addEventListener('mousemove', onMove)
    document.addEventListener('mouseup', onUp)
  }

  const handleCommitRename = async (sessionId: string, newName: string) => {
    const trimmed = newName.trim()
    setRenamingId(null)
    if (!trimmed) return
    try {
      await sessionsAPI.renameSession(sessionId, trimmed)
      setSessions((prev) => prev.map((s) => (s.id === sessionId ? { ...s, name: trimmed } : s)))
    } catch (err) {
      console.error('rename failed', err)
    }
  }

  // Drop a row from the panel and from the terminal panel's restored
  // tabs, so a session that is gone doesn't come back on next open.
  const forgetSessionInUI = (sessionId: string) => {
    setSessions((prev) => prev.filter((s) => s.id !== sessionId))
    onSessionDeleted?.(sessionId)
    try {
      const raw = localStorage.getItem('global-terminal-tabs')
      if (raw) {
        const tabs = JSON.parse(raw) as Array<{ sessionId: string; label: string }>
        const filtered = tabs.filter((t) => t.sessionId !== sessionId)
        if (filtered.length !== tabs.length) {
          localStorage.setItem('global-terminal-tabs', JSON.stringify(filtered))
          window.dispatchEvent(new CustomEvent('global-terminal-tabs-changed'))
        }
      }
    } catch {
      // Best-effort cleanup of the mirrored terminal-tabs entry; a malformed
      // or unwritable localStorage value is not worth surfacing to the user.
    }
  }

  // Kill stops the worker and nothing else. The session stays listed and
  // stays resumable — killing a process is not the same act as throwing
  // the conversation away.
  const handleKill = async (sessionId: string) => {
    try {
      await sessionsAPI.killSession(sessionId)
      window.dispatchEvent(new CustomEvent('claude-sessions-refresh'))
    } catch (err) {
      console.error('kill failed', err)
      alert('Failed to kill session')
    }
  }

  // Archive puts the session away: it leaves the list but stays
  // searchable and can be restored later.
  const handleArchive = async (sessionId: string) => {
    try {
      await sessionsAPI.archiveSession(sessionId)
      forgetSessionInUI(sessionId)
    } catch (err) {
      console.error('archive failed', err)
      alert('Failed to archive session')
    }
  }

  // "В папку ▸" lists every folder, marking the one the session is
  // already in, then the two ways to change that: a brand new folder, or
  // unpinning. Unpinning is how the user empties a folder — the entry is
  // only offered when the session actually sits in one.
  const folderSubmenu = (session: ClaudeSession): ContextMenuItem[] => {
    const currentFolderId = folderMembers[session.id]?.folderId
    const items: ContextMenuItem[] = folders.map((folder) => ({
      text: folder.id === currentFolderId ? `✓ ${folder.name}` : folder.name,
      icon: 'folder',
      action: () => {
        if (folder.id === currentFolderId) return
        assignToFolder(session.id, folder.id)
      },
    }))
    // No divider before this entry: ContextMenu renders dividers only at
    // the top level, so inside a submenu the flag would silently do
    // nothing while making the code read as if it separated the groups.
    items.push({
      text: 'Новая папка…',
      icon: 'plus',
      action: () => createFolderWithSession(session.id),
    })
    if (currentFolderId) {
      items.push({
        text: 'Открепить от папки',
        icon: 'unlink',
        action: () => unpinFromFolder(session.id),
      })
    }
    return items
  }

  // Stops every live worker in a folder, leaving the memberships alone:
  // the sessions stay exactly where they were filed, just not running.
  // Rows with no worker to stop (already stopped, or filed but no longer
  // reachable) are skipped rather than sent a pointless request.
  const killFolderSessions = async (folder: SessionFolder) => {
    const killable = killableSessions(folderContents(folder.id))
    if (killable.length === 0) {
      alert(`В папке «${folder.name}» нет запущенных сессий`)
      return
    }
    if (!window.confirm(
      `Остановить ${killable.length} сессий в папке «${folder.name}»?\n` +
      'Сессии останутся в папке, их история сохранится.',
    )) return

    // One failure must not abort the rest: these are independent workers,
    // and a half-killed folder with no word about which half is worse
    // than either outcome.
    const results = await Promise.allSettled(
      killable.map((session) => sessionsAPI.killSession(session.id)),
    )
    const failed = results.filter((r) => r.status === 'rejected')
    if (failed.length > 0) {
      console.error('some sessions could not be killed', failed)
      alert(`Не удалось остановить ${failed.length} из ${killable.length} сессий`)
    }
    window.dispatchEvent(new CustomEvent('claude-sessions-refresh'))
  }

  const handleFolderContextMenu = (e: React.MouseEvent, folder: SessionFolder) => {
    e.preventDefault()
    e.stopPropagation()
    setContextMenu({
      visible: true,
      x: e.clientX,
      y: e.clientY,
      items: [
        { text: 'Новая сессия здесь', icon: 'plus', action: () => createSessionInFolder(folder) },
        { text: 'Открыть папку', icon: 'folder-open', action: () => setActiveFolderId(folder.id) },
        { text: 'Переименовать', icon: 'edit', action: () => renameFolder(folder) },
        { text: 'Кильнуть все сессии', icon: 'ban', danger: true, action: () => killFolderSessions(folder) },
        { text: 'Удалить папку', icon: 'trash', danger: true, action: () => deleteFolder(folder) },
      ],
    })
  }

  const handleSessionContextMenu = (e: React.MouseEvent, session: ClaudeSession) => {
    e.preventDefault()
    e.stopPropagation()
    setContextMenu({
      visible: true,
      x: e.clientX,
      y: e.clientY,
      items: [
        {
          text: 'В папку',
          icon: 'folder',
          hasSubmenu: true,
          submenu: folderSubmenu(session),
        },
        {
          text: 'Rename',
          icon: 'edit',
          action: () => {
            setRenamingId(session.id)
            setRenameValue(session.name || '')
          },
        },
        {
          text: 'Fork…',
          icon: 'code-branch',
          action: () => {
            const suggested = session.name ? `${session.name} (fork)` : 'fork'
            const name = window.prompt('Имя для форка:', suggested)
            if (name == null) return
            const trimmed = name.trim()
            if (!trimmed) return
            window.dispatchEvent(new CustomEvent('fork-session-request', {
              detail: { sourceId: session.id, name: trimmed },
            }))
          },
        },
        {
          text: 'Export .jsonl',
          icon: 'download',
          action: () => {
            // Stream the JSONL straight from the backend via
            // Content-Disposition — no JS heap allocation for big files.
            const a = document.createElement('a')
            a.href = sessionJsonlUrl(session.id)
            a.download = `${session.name || session.id}.jsonl`
            document.body.appendChild(a)
            a.click()
            a.remove()
          },
        },
        {
          text: 'Compact + restart',
          icon: 'archive',
          action: async () => {
            try {
              const r = await fetch(`/api/sessions/${encodeURIComponent(session.id)}/compact`, {
                method: 'POST',
                headers: { 'Content-Type': 'application/json' },
                body: JSON.stringify({ generate_ledger: true }),
              })
              if (r.status === 404) {
                // No on-disk transcript yet (fresh session, zero
                // turns). Compact has nothing to shrink — silently
                // skip and just restart. User intent ≈ "give me a
                // clean state for this session", which a plain
                // restart already provides.
                console.info('[compact] skipped: no transcript on disk yet')
              } else if (!r.ok) {
                throw new Error(`HTTP ${r.status}`)
              } else {
                const j = await r.json()
                console.info('[compact]', {
                  bytes: `${j.bytes_before} to ${j.bytes_after}`,
                  tokens: `${j.approx_tokens_before} to ${j.approx_tokens_after}`,
                  evicted: `${j.tool_results_evicted}/${j.tool_results}`,
                  recompressed: j.stubs_recompressed,
                  archive: j.archive_path, ledger: j.ledger_path,
                })
              }
              window.dispatchEvent(new CustomEvent('claude-session-restart-request', {
                detail: { sessionId: session.id },
              }))
              window.dispatchEvent(new CustomEvent('claude-sessions-refresh'))
            } catch (err) {
              console.error('compact failed', err)
              alert('Compact failed: ' + (err as Error).message)
            }
          },
        },
        {
          text: 'Kill Session',
          icon: 'ban',
          action: () => handleKill(session.id),
        },
        {
          text: 'Archive Session',
          icon: 'box-archive',
          action: () => handleArchive(session.id),
        },
      ],
    })
  }

  // Three-tier sort:
  //   0. NEEDS-YOU   — session is blocked waiting on user input (highest priority)
  //   1. HAS-STATUS  — any known state/tempo (running/working/done/active/idle/...)
  //   2. NO-STATUS   — session backend hasn't reported status yet
  // Within each tier, sort by lastActivity DESC (newest first).
  // No-status tier additionally respects user's saved drag order so old
  // sessions don't reshuffle on every poll.
  // needsYou MUST match the pill label logic so sort tier and visible
  // badge agree. Pill: tempo='active' beats state='blocked' → "working".
  // So a session is "needs you" ONLY when tempo isn't actively
  // generating: tempo=blocked OR (state=blocked AND tempo != active).
  const needsYou = (s: ClaudeSession) => {
    if (s.tempo === 'active') return false // pill says "working" — match it
    if (s.tempo === 'blocked') return true
    if (s.state === 'blocked') return true
    const needsField = (s as ClaudeSession & { needs?: string }).needs
    return typeof needsField === 'string' && needsField.trim() !== ''
  }
  const isWorking = (s: ClaudeSession) => {
    if (needsYou(s)) return false
    return s.tempo === 'active'
  }
  const isReady = (s: ClaudeSession) => {
    if (needsYou(s) || isWorking(s)) return false
    const st = (s.state || '').trim()
    return st === 'done' || st === 'running' || st === 'working' || st === 'ready'
  }
  const hasStatus = (s: ClaudeSession) => {
    // "everything else with status" — failed/stopped/unknown-but-set.
    if (needsYou(s) || isWorking(s) || isReady(s)) return false
    const st = (s.state || '').trim()
    const tp = (s.tempo || '').trim()
    if (!st && !tp) return false
    if (st === 'unknown' && (!tp || tp === 'unknown')) return false
    return true
  }
  const ts = (d?: string) => (d ? new Date(d).getTime() : 0)
  // Within each tier sort by CREATION date, newest first — freshest
  // sessions on top, oldest sink to the bottom. Sessions missing
  // createdAt (rare, daemon-rehydrated) sort last; the id tiebreak keeps
  // ordering deterministic across the 3s poll.
  const byCreatedDesc = (a: ClaudeSession, b: ClaudeSession) => {
    const ca = ts(a.createdAt)
    const cb = ts(b.createdAt)
    if (ca !== cb) return cb - ca
    return a.id < b.id ? -1 : 1
  }
  // NEEDS-YOU and READY are the two tiers the user actually works off,
  // so they rank by the most recent touch instead of by creation date:
  // a long-lived session that just blocked on a question, or just
  // finished a turn, belongs above a younger one that has been sitting
  // untouched. lastActivity can lag behind createdAt on a freshly
  // spawned session that never reported activity, hence the max().
  const recency = (s: ClaudeSession) => Math.max(ts(s.lastActivity), ts(s.createdAt))
  const byRecentDesc = (a: ClaudeSession, b: ClaudeSession) => {
    const ra = recency(a)
    const rb = recency(b)
    if (ra !== rb) return rb - ra
    return a.id < b.id ? -1 : 1
  }
  // Priority tiers (top → bottom in sidebar):
  //   1. NEEDS YOU — blocked / awaiting user input
  //   2. WORKING   — tempo=active, claude is generating
  //   3. READY     — done/running/working but idle (no active turn)
  //   4. OTHER     — failed / stopped / unknown-but-set status
  //   5. NO-STATUS — manual drag-order preserved + tail of newcomers
  // Within each status tier, newest first — NEEDS YOU and READY by last
  // activity, the rest by creation date.
  const tierNeedsYou = sessions.filter(needsYou).sort(byRecentDesc)
  const tierWorking = sessions.filter(isWorking).sort(byCreatedDesc)
  const tierReady = sessions.filter(isReady).sort(byRecentDesc)
  const tierOther = sessions.filter(hasStatus).sort(byCreatedDesc)
  const tierNoStatus = sessions.filter(
    (s) => !needsYou(s) && !isWorking(s) && !isReady(s) && !hasStatus(s),
  )
  const orderedNoStatus: ClaudeSession[] = [
    ...(order.map((id) => tierNoStatus.find((s) => s.id === id)).filter(Boolean) as ClaudeSession[]),
    ...tierNoStatus.filter((s) => !order.includes(s.id)),
  ]
  const orderedSessions: ClaudeSession[] = [
    ...tierNeedsYou,
    ...tierWorking,
    ...tierReady,
    ...tierOther,
    ...orderedNoStatus,
  ]

  // Apply the sidebar filters (status tier + name/content query) on top of
  // the tiered order. Text matches the session name locally OR a
  // transcript-content hit id from the search API.
  const q = query.trim().toLowerCase()
  const filterActive = statusFilter !== 'all' || q.length > 0
  const matchesStatus = (s: ClaudeSession) =>
    statusFilter === 'all' ||
    (statusFilter === 'needs' && needsYou(s)) ||
    (statusFilter === 'working' && isWorking(s)) ||
    (statusFilter === 'ready' && isReady(s))
  const matchesText = (s: ClaudeSession) =>
    q.length < 1 || (s.name || '').toLowerCase().includes(q) || contentHitIds.has(s.id)
  // When a text query is set, widen the pool to ALL sessions (active +
  // historical from listByProject) so name/content matches surface even
  // for sessions that aren't currently live. Map by-project items to the
  // ClaudeSession shape and dedupe against the active list.
  const b2c = (b: SessionListItem): ClaudeSession => ({
    id: b.sessionId,
    name: b.name,
    workingDir: b.cwd,
    dangerousMode: false,
    messages: [],
    isActive: !!b.live,
    initialized: true,
    lastActivity: b.lastActivity,
    createdAt: b.startedAt,
    tempo: b.live?.tempo,
    state: b.live?.state,
    detail: b.live?.detail,
    needs: b.live?.needs,
  })
  const activeIds = new Set(sessions.map((s) => s.id))
  // Archived and deleted sessions read as ordinary rows apart from the
  // marker, so the same filter, sort and click paths apply to them.
  const s2c = (e: StoredSession): ClaudeSession => ({
    id: e.sessionId,
    name: e.name || e.sessionId.slice(0, 8),
    workingDir: e.cwd,
    dangerousMode: false,
    messages: [],
    isActive: false,
    lastActivity: e.movedAt,
    createdAt: e.movedAt,
    initialized: false,
    storedState: e.state === 'deleted' ? 'deleted' : 'archived',
  })
  const listedIds = new Set([...activeIds, ...allItems.map((b) => b.sessionId)])
  const rawPool: ClaudeSession[] =
    q.length >= 1
      ? [
          ...sessions,
          ...allItems.filter((b) => !activeIds.has(b.sessionId)).map(b2c),
          ...stored.filter((e) => !listedIds.has(e.sessionId)).map(s2c),
        ]
      : sessions
  // Drop by-project "ghosts" — the same conversation surfaced under an old
  // id. A resume/fork lineage leaves a stale record (by-project can still
  // report a dead "cozystack pr #2729 review" as live) next to the current
  // live session of the same name+cwd, rendering as two identical rows.
  // Keep every ACTIVE session (never merge two distinct live workers, which
  // the backend already separates by daemon id), and drop any non-active
  // pool item whose name+cwd duplicates an active session or another ghost
  // already kept.
  const convKey = (s: ClaudeSession) => `${(s.name || '').toLowerCase().trim()}|${s.workingDir || ''}`
  const activeConvKeys = new Set(sessions.map(convKey))
  const dedupeGhosts = (list: ClaudeSession[]): ClaudeSession[] => {
    const seenGhostKeys = new Set<string>()
    const out: ClaudeSession[] = []
    for (const s of list) {
      if (activeIds.has(s.id)) {
        out.push(s)
        continue
      }
      const k = convKey(s)
      if (activeConvKeys.has(k) || seenGhostKeys.has(k)) continue
      seenGhostKeys.add(k)
      out.push(s)
    }
    return out
  }
  const pool: ClaudeSession[] = dedupeGhosts(rawPool)
  // Everything the panel knows about, live or not. A killed session keeps
  // its transcript but drops out of the live listing, so folders read
  // from this instead of from the live sessions: the user filed it on
  // purpose and expects to still see it there, greyed out rather than
  // vanished.
  const everySession: ClaudeSession[] = dedupeGhosts([
    ...sessions,
    ...allItems.filter((b) => !activeIds.has(b.sessionId)).map(b2c),
    ...stored.filter((e) => !listedIds.has(e.sessionId)).map(s2c),
  ])
  const knownById = new Map(everySession.map((s) => [s.id, s]))
  // A filed session can be running under its transcript's uuid rather
  // than under the id it was filed as — that is what a resume does. The
  // two are the same conversation, so the filed row takes the live
  // session's state (it stops looking stopped) and the live row is not
  // listed separately (it stopped being a second copy of the same work).
  // Which live row (if any) is the same conversation as a filed row.
  // The backend answers this per member, because only it can match a
  // worker that answers to a different id than the session was filed
  // under; the id it reports is also the one to attach to.
  const absorbedLiveIds = new Set<string>()
  for (const member of Object.values(folderMembers)) {
    if (member.liveSessionId && member.liveSessionId !== member.sessionId) {
      absorbedLiveIds.add(member.liveSessionId)
    }
  }
  // What the sidebar knows about a session right now, used as the
  // snapshot stored alongside a new membership.
  const sessionSnapshot = (sessionId: string) => {
    const found = knownById.get(sessionId)
    return { name: found?.name ?? '', cwd: found?.workingDir ?? '' }
  }
  // The MEMBERSHIPS decide what is in a folder, not the session lists:
  // a session killed before it wrote a transcript leaves every listing
  // for good, and building folder rows from those listings made it
  // vanish from the folder the user had deliberately filed it into.
  // When the session can no longer be found, its row is reconstructed
  // from the name captured when it was filed and marked missing.
  const sessionsByFolder = new Map<string, PanelSession[]>()
  for (const [sessionId, member] of Object.entries(folderMembers)) {
    const found = knownById.get(sessionId)
    // A running session shows its state even when the row was filed
    // under an id the worker no longer answers to — that mismatch is
    // exactly what made working sessions look stopped.
    const live = member.state || member.tempo
      ? { state: member.state, tempo: member.tempo, detail: member.detail, needs: member.needs }
      : undefined
    const row: PanelSession = live
      ? { ...(found ?? {
          id: sessionId,
          name: member.name || sessionId.slice(0, 8),
          workingDir: member.cwd || '',
          dangerousMode: false,
          messages: [],
          isActive: false,
          initialized: true,
          createdAt: member.addedAt,
          lastActivity: member.addedAt,
        }), ...live, id: sessionId, name: member.name || found?.name || sessionId.slice(0, 8) }
      : found ?? {
      id: sessionId,
      name: member.name || sessionId.slice(0, 8),
      workingDir: member.cwd || '',
      dangerousMode: false,
      messages: [],
      isActive: false,
      initialized: false,
      createdAt: member.addedAt,
      lastActivity: member.addedAt,
      missing: true,
    }
    const bucket = sessionsByFolder.get(member.folderId)
    if (bucket) bucket.push(row)
    else sessionsByFolder.set(member.folderId, [row])
  }
  const folderContents = (folderId: string) => sessionsByFolder.get(folderId) ?? []
  // Counts the states in a folder for folderTint, which turns them into
  // the proportional wash shown on the chip and the section header.
  const folderTintFor = (contents: PanelSession[]): string | undefined => {
    let needs = 0
    let working = 0
    let ready = 0
    for (const session of contents) {
      if (needsYou(session)) needs += 1
      else if (isWorking(session)) working += 1
      else if (isReady(session)) ready += 1
    }
    // Everything else — stopped, or filed but no longer reachable.
    const other = contents.length - needs - working - ready
    return folderTint({ needs, working, ready, other })
  }
  // With a text query, rank NAME matches above content-only matches so an
  // exact title hit ("Ignite Client…") sits on top and a session that
  // merely mentions the term in its transcript (a weak content hit) sinks
  // below — within each group, newest first.
  const isNameMatch = (s: ClaudeSession) => q.length >= 1 && (s.name || '').toLowerCase().includes(q)
  // The "ждёт"/"готово" buttons narrow the list to a single tier, so the
  // tier's own ranking applies here too: most recently touched on top.
  // Any other filter (all/working, with or without a query) keeps the
  // creation-date ranking.
  const filteredComparator =
    statusFilter === 'needs' || statusFilter === 'ready' ? byRecentDesc : byCreatedDesc
  const visibleSessions = filterActive
    ? pool
        .filter((s) => matchesStatus(s) && matchesText(s))
        .sort((a, b) => {
          if (q.length >= 1) {
            const rank = (isNameMatch(a) ? 0 : 1) - (isNameMatch(b) ? 0 : 1)
            if (rank !== 0) return rank
          }
          return filteredComparator(a, b)
        })
    : orderedSessions

  // Derived, not synced: if the folder is deleted in another sidebar
  // instance it stops resolving here and the panel falls back to the
  // grouped view on the next render, with no effect to keep in step.
  const activeFolder = folders.find((f) => f.id === activeFolderId) ?? null
  // Inside a folder the status tiers do not apply: the user asked for
  // "show me this group", not "show me this group that also happens to
  // be готово". Only the text query still narrows, and the order is by
  // last activity so the freshest work in the group sits on top.
  // Inside a folder the order is by what the session needs from the
  // user, not by when it last spoke: waiting first, then running, then
  // finished, then everything else. Within a band it is by name, so a
  // row keeps its place between polls instead of drifting every time a
  // worker prints something.
  const folderBand = (session: PanelSession): number => {
    if (needsYou(session)) return 0
    if (isWorking(session)) return 1
    if (isReady(session)) return 2
    return 3
  }
  const byBandThenName = (a: PanelSession, b: PanelSession) => {
    const band = folderBand(a) - folderBand(b)
    if (band !== 0) return band
    const an = (a.name || a.id).trim()
    const bn = (b.name || b.id).trim()
    // localeCompare so Cyrillic and Latin sort the way the user reads
    // them, and numeric so "4380" comes before "4386" rather than
    // being compared character by character.
    const byName = an.localeCompare(bn, undefined, { numeric: true, sensitivity: 'base' })
    return byName !== 0 ? byName : (a.id < b.id ? -1 : 1)
  }

  const folderSessions = activeFolder
    ? folderContents(activeFolder.id).filter(matchesText).sort(byBandThenName)
    : []

  // Rows for the default (no drill-in, no filter) view: one collapsible
  // section per folder, then everything unfiled under the existing
  // status tiers. Folders come first because they are the user's own
  // organisation — the tiers are the fallback for what they have not
  // filed yet.
  type PanelRow =
    | { kind: 'folder'; folder: SessionFolder; count: number }
    | { kind: 'unfiled-label' }
    | { kind: 'session'; session: PanelSession; inFolder: boolean }

  const buildGroupedRows = (): PanelRow[] => {
    const rows: PanelRow[] = []
    const filed = new Set<string>()
    for (const folder of folders) {
      const inThisFolder = folderContents(folder.id)
      for (const s of inThisFolder) filed.add(s.id)
      rows.push({ kind: 'folder', folder, count: inThisFolder.length })
      if (collapsedFolders.has(folder.id)) continue
      for (const s of [...inThisFolder].sort(byBandThenName)) {
        rows.push({ kind: 'session', session: s, inFolder: true })
      }
    }
    // A live row already shown inside a folder (under the id it was
    // filed as) must not appear again here: it is the same session.
    const unfiled = orderedSessions.filter((s) => !filed.has(s.id) && !absorbedLiveIds.has(s.id))
    // The "без папки" label is only worth its line when folders exist
    // AND something is actually filed — otherwise it labels the whole
    // list and says nothing.
    if (folders.length > 0 && filed.size > 0 && unfiled.length > 0) {
      rows.push({ kind: 'unfiled-label' })
    }
    for (const s of unfiled) rows.push({ kind: 'session', session: s, inFolder: false })
    return rows
  }

  // Three display modes, in priority order: drilled into a folder, an
  // active text/status filter (flat list, as before), or the default
  // grouped view.
  const panelRows: PanelRow[] = activeFolder
    ? folderSessions.map((session) => ({ kind: 'session' as const, session, inFolder: true }))
    : filterActive
      ? visibleSessions.map((session) => ({ kind: 'session' as const, session, inFolder: !!folderMembers[session.id]?.folderId }))
      : buildGroupedRows()

  // Drag-to-reorder writes the manual order of the no-status tier, which
  // only exists in the default grouped view. In the other two modes the
  // list is derived (folder membership, or a filter), so dragging a row
  // would save an order the user cannot see the effect of.
  const dragEnabled = !activeFolder && !filterActive
  const emptyMessage = activeFolder
    ? 'папка пуста'
    : filterActive
      ? 'no matches'
      : 'no active sessions'

  const handleDragStart = (id: string) => setDragId(id)
  const handleDragOver = (e: React.DragEvent, targetSessionId: string) => {
    e.preventDefault()
    setDragOverId(targetSessionId)
  }
  const handleDrop = (e: React.DragEvent, targetSessionId: string) => {
    e.preventDefault()
    if (!dragId) return
    const ids = orderedSessions.map((s) => s.id)
    const fromIdx = ids.indexOf(dragId)
    const targetIdx = ids.indexOf(targetSessionId)
    if (fromIdx === -1 || targetIdx === -1 || fromIdx === targetIdx) {
      setDragId(null); setDragOverId(null); return
    }
    ids.splice(fromIdx, 1)
    ids.splice(targetIdx, 0, dragId)
    setOrder(ids)
    localStorage.setItem(LS_ORDER, JSON.stringify(ids))
    setDragId(null)
    setDragOverId(null)
  }

  // Dropping a dragged session onto a folder files it there. Separate
  // from the reorder drop above: that one rewrites the manual order,
  // this one writes folder membership, and they never both apply since
  // a folder chip is not a session row.
  const handleFolderDragOver = (e: React.DragEvent, folderId: string) => {
    if (!dragId) return
    e.preventDefault()
    e.stopPropagation()
    setDragOverFolderId(folderId)
  }
  const handleFolderDrop = (e: React.DragEvent, folderId: string) => {
    e.preventDefault()
    e.stopPropagation()
    const sessionId = dragId
    setDragOverFolderId(null)
    setDragId(null)
    setDragOverId(null)
    if (!sessionId || folderMembers[sessionId]?.folderId === folderId) return
    assignToFolder(sessionId, folderId)
  }

  const handleClick = async (session: ClaudeSession, sessionName: string) => {
    if (renamingId === session.id) return
    // A put-away session cannot be attached to as-is: its transcript is
    // on a shelf, and claude --resume only finds transcripts under the
    // project dir for their cwd. Bring it back, then open it normally.
    if (session.storedState) {
      try {
        await sessionsAPI.restoreSession(session.id)
        setStored((prev) => prev.filter((e) => e.sessionId !== session.id))
        window.dispatchEvent(new CustomEvent('claude-sessions-refresh'))
      } catch (err) {
        console.error('restore failed', err)
        alert('Failed to restore session')
        return
      }
    }
    // Note-bound chats go through ChatPanel via onOpenChatWithNote.
    if (session.id.startsWith('note-') && !session.id.startsWith('note-task-')) {
      const noteId = session.id.replace('note-', '')
      onOpenChatWithNote?.(noteId)
      if (isMobile) onMobileClose?.()
      return
    }

    // A STOPPED session has no worker to attach to. Attaching anyway is
    // what made a killed session open blank: the backend spawns a fresh
    // worker under the same id, on top of a transcript that is still on
    // disk. Show that transcript instead — from there the user can
    // continue or fork it.
    const live = Boolean(session.state || session.tempo)
    if (!live) {
      // A quick terminal's transcript is named after the worker's uuid,
      // not its `global-*` handle, so the handle is resolved first or
      // the viewer looks for a file that was never named that.
      let transcriptId = session.id
      let hasTranscript = true
      try {
        const ref = await sessionsAPI.transcriptRef(session.id)
        // Attach to the id the worker actually answers to. Attaching to
        // the filed id instead starts a SECOND worker beside the one
        // already doing the work. The folder listing already resolved
        // that id; the lookup is the fallback for rows outside folders.
        const workerId = folderMembers[session.id]?.liveSessionId || ref.daemonUuid
        if (ref.hasLiveWorker && workerId && workerId !== session.id) {
          onAttachToSession?.(workerId, sessionName)
          if (isMobile) onMobileClose?.()
          return
        }
        // The row looked stopped, but the daemon still has a worker for
        // it — the manager's listing simply lost track of it, which is
        // routine after a backend restart. It is a running conversation,
        // possibly one blocked waiting for an answer, so attach to it
        // instead of showing a read-only transcript with a Continue
        // button that only re-attaches anyway.
        if (ref.hasLiveWorker) {
          onAttachToSession?.(session.id, sessionName)
          if (isMobile) onMobileClose?.()
          return
        }
        if (ref.daemonUuid) transcriptId = ref.daemonUuid
        hasTranscript = ref.hasTranscript
      } catch (err) {
        // Keep going with the id we have: a failed lookup should not
        // turn into "no history", which is a much stronger claim.
        console.error('failed to resolve the transcript reference', err)
      }
      // No history to continue — open it plainly, the way any other
      // session opens. Asking first turned an ordinary open into a
      // decision the user never asked to make.
      if (!hasTranscript) {
        onAttachToSession?.(session.id, sessionName)
        if (isMobile) onMobileClose?.()
        return
      }
      // The ordinary panel, like every other session — no separate
      // window and no mode announced. The row keeps its own id and the
      // transcript is only what gets continued; opening it AS the
      // transcript made the session take that id, and then its row no
      // longer matched its own worker.
      onAttachToSession?.(
        session.id,
        sessionName,
        transcriptId !== session.id ? transcriptId : undefined,
      )
      if (isMobile) onMobileClose?.()
      return
    }

    onAttachToSession?.(session.id, sessionName)
    if (isMobile) onMobileClose?.()
  }

  // Folder chips are ordered freshest-first: the folder holding the most
  // recently active session comes first, so the folders you are working in
  // sit at the front of the (bounded, collapsible) strip. Empty folders and
  // ties fall back to name order so the layout is stable.
  const folderRecency = (folderId: string): number => {
    let max = 0
    for (const s of folderContents(folderId)) {
      const r = Math.max(ts(s.lastActivity), ts(s.createdAt))
      if (r > max) max = r
    }
    return max
  }
  const sortedFolders = [...folders].sort((a, b) => {
    const d = folderRecency(b.id) - folderRecency(a.id)
    return d !== 0 ? d : a.name.localeCompare(b.name)
  })

  // One folder chip. Shared by the collapsed strip (which shows only the open
  // folder) and the expanded strip, so both render identically.
  const renderFolderChip = (folder: SessionFolder) => {
    // Counted from the same list the rows come from, so a killed session is
    // either in both or in neither.
    const contents = folderContents(folder.id)
    const count = contents.length
    const tint = folderTintFor(contents)
    return (
      <button
        key={folder.id}
        onClick={() => {
          const leaving = activeFolderId === folder.id
          setActiveFolderId(leaving ? null : folder.id)
          if (!leaving) setStatusFilter('all')
        }}
        onContextMenu={(e) => handleFolderContextMenu(e, folder)}
        onDragOver={(e) => handleFolderDragOver(e, folder.id)}
        onDragLeave={() => setDragOverFolderId((cur) => (cur === folder.id ? null : cur))}
        onDrop={(e) => handleFolderDrop(e, folder.id)}
        title={`${folder.name} — ${count} сессий. Клик: показать только её (ещё раз — назад ко всем). Перетащите сюда сессию, чтобы положить её в папку.`}
        // The tint is a background, the selection is a border: layering them
        // keeps "what is in here" and "is this the open one" readable at once.
        style={dragOverFolderId === folder.id ? undefined : { background: tint }}
        className={`flex items-center gap-1 text-[10px] font-mono px-2 py-0.5 rounded border transition-colors ${
          dragOverFolderId === folder.id
            ? 'bg-cyan-500/15 text-cyan-300 border-cyan-500/50'
            : activeFolderId === folder.id
              ? 'text-purple-200 border-purple-400/60'
              : 'text-slate-400 border-white/[0.06] hover:text-slate-200 hover:border-white/[0.12]'
        }`}
      >
        <Folder className="w-2.5 h-2.5" />
        {folder.name}
        <span className="text-slate-700">{count}</span>
      </button>
    )
  }

  return (
    <>
      {/* Resize handle (above the section) */}
      {!collapsed && (
        <div
          ref={resizeRef}
          className="h-3 flex items-center justify-center cursor-ns-resize group flex-shrink-0"
          onMouseDown={handleResizeStart}
        >
          <div className="w-8 h-px bg-white/[0.08] group-hover:bg-cyan-500/40 transition-colors rounded-full" />
        </div>
      )}

      {/* Claude Sessions section */}
      <div className="border-t border-white/[0.06] flex-shrink-0">
        {/* Header */}
        <div
          className="flex items-center justify-between px-4 py-2.5 hover:bg-white/[0.02] cursor-pointer transition"
          onClick={() => setCollapsed((v) => !v)}
        >
          <div className="flex items-center gap-2">
            <Terminal className="w-3.5 h-3.5 text-purple-500" />
            <span className="text-[10px] font-mono font-semibold tracking-widest text-slate-600 uppercase">
              Claude Sessions
            </span>
            {sessions.length > 0 && (
              <span className="text-[10px] font-mono bg-purple-500/10 text-purple-400 px-1.5 py-0.5 rounded border border-purple-500/20">
                {sessions.length}
              </span>
            )}
          </div>
          <div className="flex items-center gap-1">
            <button
              onClick={(e) => {
                e.stopPropagation()
                window.dispatchEvent(new CustomEvent('open-sessions-modal'))
              }}
              title="Open sessions (Cmd+K)"
              className="p-1 text-slate-700 hover:text-purple-400 transition-colors rounded"
            >
              <Settings2 className="w-3 h-3" />
            </button>
            {collapsed ? (
              <ChevronDown className="w-3.5 h-3.5 text-slate-600" />
            ) : (
              <ChevronUp className="w-3.5 h-3.5 text-slate-600" />
            )}
          </div>
        </div>

        {/* Filter: text (name + content), status tier, folders. Status
            and folder are mutually exclusive — picking one clears the
            other — so the highlighted chip always names what you are
            looking at, with no second header to read. */}
        {!collapsed && (
          <div className="px-2 pb-1.5 space-y-1.5">
            <input
              value={query}
              onChange={(e) => setQuery(e.target.value)}
              placeholder="filter by name or content…"
              className="w-full text-xs font-mono bg-white/[0.03] border border-white/[0.06] rounded px-2 py-1 text-slate-300 placeholder:text-slate-600 outline-none focus:border-purple-500/40"
            />
            <div className="flex items-center gap-1">
              {([
                ['all', 'all'],
                ['needs', 'ждёт'],
                ['working', 'в работе'],
                ['ready', 'готово'],
              ] as const).map(([key, label]) => (
                <button
                  key={key}
                  onClick={() => { setStatusFilter(key); setActiveFolderId(null) }}
                  // While a folder is open NO status chip lights up, not
                  // even "all": the folder is what is being shown, and a
                  // lit "all" next to a lit folder reads as two active
                  // selections when only one is.
                  className={`text-[10px] font-mono px-2 py-0.5 rounded border transition-colors ${
                    statusFilter === key && !activeFolderId
                      ? 'bg-purple-500/15 text-purple-300 border-purple-500/30'
                      : 'text-slate-500 border-white/[0.06] hover:text-slate-300'
                  }`}
                >
                  {label}
                </button>
              ))}
            </div>
            {/* Folder filter. Collapsed by default: it is a secondary filter
                and there can be dozens of folders, so a flat always-on chip
                list would push the session list off-screen. The toggle shows
                the folder count; while collapsed the open folder (and its
                "+ сессия" action) stay in view so the active filter is never
                hidden. Freshest folders first; the expanded strip is
                height-bounded and scrolls. */}
            <div className="space-y-1">
              <div className="flex items-center gap-1 flex-wrap">
                <button
                  onClick={() => setFolderStripOpen((v) => !v)}
                  title={folderStripOpen ? 'Свернуть папки' : 'Показать папки'}
                  className="flex items-center gap-1 text-[10px] font-mono px-2 py-0.5 rounded border transition-colors text-slate-400 border-white/[0.06] hover:text-slate-200 hover:border-white/[0.12]"
                >
                  <ChevronDown className={`w-2.5 h-2.5 transition-transform ${folderStripOpen ? '' : '-rotate-90'}`} />
                  папки
                  <span className="text-slate-700">{folders.length}</span>
                </button>
                {!folderStripOpen && activeFolder && renderFolderChip(activeFolder)}
                {!folderStripOpen && activeFolder && (
                  <button
                    onClick={() => createSessionInFolder(activeFolder)}
                    title={`Новая сессия в папке «${activeFolder.name}»`}
                    className="text-[10px] font-mono px-2 py-0.5 rounded border transition-colors text-cyan-500/70 border-cyan-500/20 hover:text-cyan-300 hover:border-cyan-500/40"
                  >
                    + сессия
                  </button>
                )}
              </div>
              {folderStripOpen && (
                <div className="flex items-center gap-1 flex-wrap max-h-20 overflow-y-auto pr-1">
                  {sortedFolders.map((folder) => renderFolderChip(folder))}
                  <button
                    onClick={() => createFolderWithSession(null)}
                    title="Новая папка"
                    className="text-[10px] font-mono px-2 py-0.5 rounded border transition-colors text-slate-600 border-white/[0.06] hover:text-purple-400 hover:border-purple-500/30"
                  >
                    +
                  </button>
                  {/* Inside a folder the common next action is "start
                      something here", so it gets its own button rather than
                      hiding under a right-click. */}
                  {activeFolder && (
                    <button
                      onClick={() => createSessionInFolder(activeFolder)}
                      title={`Новая сессия в папке «${activeFolder.name}»`}
                      className="text-[10px] font-mono px-2 py-0.5 rounded border transition-colors text-cyan-500/70 border-cyan-500/20 hover:text-cyan-300 hover:border-cyan-500/40"
                    >
                      + сессия
                    </button>
                  )}
                </div>
              )}
            </div>
          </div>
        )}

        {/* List */}
        {!collapsed && (
          <div className="overflow-y-auto px-2 pb-2" style={{ height: `${height}px` }}>
            {panelRows.length === 0 ? (
              <div className="text-[10px] font-mono text-slate-700 px-2 py-4 text-center tracking-wider uppercase">
                {emptyMessage}
              </div>
            ) : (
              <div className="space-y-0.5" onDragLeave={() => setDragOverId(null)}>
                {panelRows.map((row) => {
                  if (row.kind === 'folder') {
                    const isRolled = collapsedFolders.has(row.folder.id)
                    return (
                      <div
                        key={`folder-${row.folder.id}`}
                        onClick={() => toggleFolderCollapsed(row.folder.id)}
                        onContextMenu={(e) => handleFolderContextMenu(e, row.folder)}
                        onDragOver={(e) => handleFolderDragOver(e, row.folder.id)}
                        onDragLeave={() => setDragOverFolderId((cur) => (cur === row.folder.id ? null : cur))}
                        onDrop={(e) => handleFolderDrop(e, row.folder.id)}
                        title="Перетащите сюда сессию, чтобы положить её в папку"
                        style={
                          dragOverFolderId === row.folder.id
                            ? undefined
                            : { background: folderTintFor(folderContents(row.folder.id)) }
                        }
                        className={`flex items-center gap-1 px-1 pt-1.5 pb-0.5 cursor-pointer group/folder rounded ${
                          dragOverFolderId === row.folder.id ? 'bg-cyan-500/10 ring-1 ring-cyan-500/40' : ''
                        }`}
                      >
                        {isRolled ? (
                          <ChevronDown className="w-3 h-3 text-slate-700 -rotate-90" />
                        ) : (
                          <ChevronDown className="w-3 h-3 text-slate-700" />
                        )}
                        <Folder className="w-3 h-3 text-slate-600 group-hover/folder:text-purple-400 transition-colors" />
                        <span className="text-[10px] font-mono uppercase tracking-wider text-slate-500 truncate flex-1">
                          {row.folder.name}
                        </span>
                        <span className="text-[10px] font-mono text-slate-700">{row.count}</span>
                        <button
                          onClick={(e) => { e.stopPropagation(); createSessionInFolder(row.folder) }}
                          title="Новая сессия в этой папке"
                          className="opacity-0 group-hover/folder:opacity-100 transition-opacity text-[11px] font-mono text-slate-600 hover:text-cyan-400 px-1"
                        >
                          +
                        </button>
                        <button
                          onClick={(e) => { e.stopPropagation(); setActiveFolderId(row.folder.id) }}
                          title="Открыть только эту папку"
                          className="opacity-0 group-hover/folder:opacity-100 transition-opacity text-[9px] font-mono text-slate-600 hover:text-purple-400 px-1"
                        >
                          открыть
                        </button>
                      </div>
                    )
                  }
                  if (row.kind === 'unfiled-label') {
                    return (
                      <div
                        key="unfiled-label"
                        className="px-1 pt-1.5 pb-0.5 text-[10px] font-mono uppercase tracking-wider text-slate-700"
                      >
                        без папки
                      </div>
                    )
                  }
                  const session = row.session
                  // Display name priority:
                  //   1. For note-task-<id> sessions: REAL task title
                  //      (we look it up via /api/tasks). claude tends to
                  //      auto-rename these to generic "Load and review
                  //      task details" via Haiku — the user wants to
                  //      see THEIR task title back.
                  //   2. Whatever the session.name field has (user
                  //      rename or claude ai-title).
                  //   3. Friendly fallback by id prefix.
                  let sessionName: string
                  const taskId = session.id.startsWith('note-task-')
                    ? session.id.slice('note-task-'.length)
                    : null
                  const filedAs = folderMembers[session.id]?.name
                  if (taskId && taskTitles[taskId]) {
                    sessionName = taskTitles[taskId]
                  } else if (session.name && session.name !== 'Terminal Session' && session.name !== '(unnamed)') {
                    sessionName = session.name
                  } else if (filedAs && filedAs !== session.id) {
                    // The session carries no name of its own, but the
                    // user typed one when filing it (that is the whole
                    // point of "new session in this folder"). Preferring
                    // the generic "Quick Terminal" over their words is
                    // throwing away the only name anyone chose.
                    sessionName = filedAs
                  } else if (session.id.startsWith('note-task-')) {
                    sessionName = 'Task Session'
                  } else if (session.id.startsWith('global-')) {
                    sessionName = 'Quick Terminal'
                  } else {
                    sessionName = session.id.slice(0, 16)
                  }

                  // Highlight what's actually open on screen: the attached
                  // note chat (activeSessionId) or the active terminal /
                  // open chat modal (published to openSessions).
                  const isActive = activeSessionId === session.id || modalOpenIds.has(session.id)
                  const isRenaming = renamingId === session.id
                  return (
                    <div key={session.id}>
                      {dragOverId === session.id && dragId !== session.id && (
                        <div className="h-px mx-2 mb-0.5 bg-cyan-500/60 rounded-full" />
                      )}
                      <div
                        draggable={!isRenaming}
                        onDragStart={() => handleDragStart(session.id)}
                        onDragEnd={() => { setDragId(null); setDragOverId(null); setDragOverFolderId(null) }}
                        onDragOver={(e) => dragEnabled && handleDragOver(e, session.id)}
                        onDrop={(e) => dragEnabled && handleDrop(e, session.id)}
                        onContextMenu={(e) => handleSessionContextMenu(e, session)}
                        onClick={() => handleClick(session, sessionName)}
                        className={`w-full flex items-start gap-2 px-2 py-1.5 rounded transition text-left select-none cursor-pointer ${
                          dragId === session.id ? 'opacity-40' : ''
                        } ${
                          isActive
                            ? 'bg-purple-500/10 border border-purple-500/20'
                            : 'hover:bg-white/[0.03] border border-transparent'
                        }`}
                      >
                        <Terminal className={`w-3 h-3 flex-shrink-0 mt-0.5 cursor-grab active:cursor-grabbing ${
                          isActive ? 'text-purple-400' : 'text-purple-600'
                        }`} />
                        <div className="flex-1 min-w-0">
                          {isRenaming ? (
                            <input
                              autoFocus
                              value={renameValue}
                              onChange={(e) => setRenameValue(e.target.value)}
                              onBlur={() => handleCommitRename(session.id, renameValue)}
                              onKeyDown={(e) => {
                                if (e.key === 'Enter') handleCommitRename(session.id, renameValue)
                                if (e.key === 'Escape') setRenamingId(null)
                                e.stopPropagation()
                              }}
                              onClick={(e) => e.stopPropagation()}
                              className="w-full text-sm font-mono bg-transparent border-b border-cyan-500/50 text-cyan-300 outline-none pb-px"
                            />
                          ) : (
                            <div className="flex items-center gap-1.5 min-w-0">
                              <div className={`flex-1 text-sm font-mono truncate ${isActive ? 'text-purple-300' : 'text-slate-400'}`}>
                                {sessionName}
                              </div>
                              {/* Unpin, offered on any row that sits in a
                                  folder. Emptying a folder is exactly this,
                                  repeated — the folder itself survives. */}
                              {row.inFolder && (
                                <button
                                  onClick={(e) => { e.stopPropagation(); unpinFromFolder(session.id) }}
                                  title="Открепить от папки"
                                  className="flex-shrink-0 text-slate-700 hover:text-red-400 transition-colors"
                                >
                                  <X className="w-3 h-3" />
                                </button>
                              )}
                              {session.storedState && (
                                <span
                                  className={`flex-shrink-0 text-[9px] font-mono uppercase tracking-wider px-1 py-px rounded border ${
                                    session.storedState === 'archived'
                                      ? 'text-amber-400 border-amber-500/30 bg-amber-500/10'
                                      : 'text-red-400 border-red-500/30 bg-red-500/10'
                                  }`}
                                  title={
                                    session.storedState === 'archived'
                                      ? 'Archived — click to restore and open'
                                      : 'Deleted — click to restore and open'
                                  }
                                >
                                  {session.storedState}
                                </span>
                              )}
                              <SessionStatusPill state={session.state} tempo={session.tempo} detail={session.detail} needs={session.needs} />
                            </div>
                          )}
                          {session.workingDir && (
                            <div className="text-[10px] font-mono text-slate-700 truncate">
                              {session.workingDir}
                            </div>
                          )}
                          <div className="flex items-center gap-1.5 mt-0.5">
                            {session.state ? (
                              // Live session: relative age (created + last-active).
                              <>
                                {session.createdAt && (
                                  <span className="text-[9px] font-mono text-slate-800" title={`Created: ${new Date(session.createdAt).toLocaleString()}`}>
                                    {'+'}{formatSessionAge(session.createdAt)}
                                  </span>
                                )}
                                {session.lastActivity && (
                                  <span className="text-[9px] font-mono text-slate-700" title={`Last active: ${new Date(session.lastActivity).toLocaleString()}`}>
                                    {'·'} {formatSessionAge(session.lastActivity)} ago
                                  </span>
                                )}
                              </>
                            ) : (
                              // Inactive session (surfaced via search, no live
                              // worker): a relative "3mo ago" is less useful than
                              // the actual last-updated date.
                              (session.lastActivity || session.createdAt) && (
                                <span className="text-[9px] font-mono text-slate-700" title={`Last updated: ${new Date(session.lastActivity || session.createdAt).toLocaleString()}`}>
                                  {formatSessionDate(session.lastActivity || session.createdAt)}
                                </span>
                              )
                            )}
                          </div>
                        </div>
                      </div>
                    </div>
                  )
                })}
              </div>
            )}
          </div>
        )}
      </div>

      <ContextMenu
        visible={contextMenu.visible}
        x={contextMenu.x}
        y={contextMenu.y}
        items={contextMenu.items}
        onClose={() => setContextMenu((c) => ({ ...c, visible: false }))}
      />
    </>
  )
}

export default ClaudeSessionsPanel
