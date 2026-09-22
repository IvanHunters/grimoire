import { useState, useCallback, useRef, useEffect } from 'react'
import { createPortal } from 'react-dom'
import { X, RotateCcw, Trash2, MoreVertical, RefreshCw, FileJson, GitFork, Pencil, Archive } from 'lucide-react'
import { TerminalChat, type TerminalChatHandle } from './TerminalChat'
import { sessionsAPI, type SessionStatus } from '../../api/sessions'
import { useSessionStatus } from '../../hooks/useSessionStatus'
import { markSessionOpen, markSessionClosed } from '../../utils/openSessions'
import { formatCompactResult } from '../../utils/compactSummary'

interface GlobalTab {
  sessionId: string
  label: string
  sessionKey: number
}

const STORAGE_KEY = 'global-terminal-tabs'

function loadTabs(): GlobalTab[] {
  try {
    const raw = localStorage.getItem(STORAGE_KEY)
    if (raw !== null) {
      const parsed = JSON.parse(raw) as Array<{ sessionId: string; label: string }>
      if (Array.isArray(parsed)) {
        // Respect an explicitly-emptied list — do NOT resurrect a
        // terminal that was closed (by the user or an external kill).
        // Only a never-initialized / corrupt store falls through to a
        // fresh terminal below.
        return parsed.map(t => ({ sessionId: t.sessionId, label: t.label, sessionKey: 0 }))
      }
    }
  } catch {}
  return [newTab(1)]
}

function newTab(n: number): GlobalTab {
  return {
    sessionId: `global-${Math.random().toString(36).slice(2, 8)}`,
    label: `terminal ${n}`,
    sessionKey: 0,
  }
}

function saveTabs(tabs: GlobalTab[]) {
  localStorage.setItem(STORAGE_KEY, JSON.stringify(
    tabs.map(({ sessionId, label }) => ({ sessionId, label }))
  ))
}

interface GlobalTerminalPanelProps {
  visible: boolean
  onClose: () => void
  onMobileSidebarClose?: () => void
}

type KeyVariant = 'default' | 'danger' | 'nav' | 'enter'

function TermKey({ label, onPress, variant }: { label: string; onPress: () => void; variant: KeyVariant }) {
  return (
    <button onPointerDown={(e) => { e.preventDefault(); onPress() }} className={`term-key term-key-${variant}`}>
      {label}
    </button>
  )
}

export default function GlobalTerminalPanel({ visible, onClose, onMobileSidebarClose }: GlobalTerminalPanelProps) {
  const [tabs, setTabs] = useState<GlobalTab[]>(loadTabs)
  const [activeIdx, setActiveIdx] = useState(0)

  // Poll status of the active tab's session. The hook handles all the
  // start/stop polling logic via `enabled`. When the user switches tabs
  // the sessionId arg changes and the hook restarts on the new session.
  const activeSessionId = tabs[activeIdx]?.sessionId
  const { status: activeStatus } = useSessionStatus(activeSessionId, {
    enabled: visible && !!activeSessionId,
    intervalMs: 2000,
  })
  // Publish the ACTIVE tab's session as "open" so the sidebar highlights
  // exactly the terminal the user is looking at — following tab switches,
  // and clearing when the panel is hidden or the page reloads (this store
  // is in-memory, not localStorage). We publish both the tab's own id and
  // its resolved daemon UUID so the highlight matches whichever id the
  // deduped sidebar row carries.
  const activeUuid = activeStatus?.daemonUuid
  useEffect(() => {
    if (!visible) return
    // Publish exactly ONE id for the active terminal: the daemon UUID
    // (the id the deduped sidebar row uses) when known, else the tab's
    // own id. Publishing BOTH lit up two different rows when the tab id
    // and its uuid resolved to distinct rows — the "2 sessions
    // highlighted at once" bug.
    const openId = activeUuid || activeSessionId
    if (!openId) return
    markSessionOpen(openId)
    return () => markSessionClosed(openId)
  }, [visible, activeSessionId, activeUuid])
  // Defer mounting terminals until panel is first opened — prevents phantom WS sessions on load
  const [everOpened, setEverOpened] = useState(false)
  useEffect(() => { if (visible) setEverOpened(true) }, [visible])
  const [showKeyboard, setShowKeyboard] = useState(() => localStorage.getItem('terminal.showKeyboard') !== 'false')
  const [pasteOpen, setPasteOpen] = useState(false)
  const [keyboardOffset, setKeyboardOffset] = useState(0)
  const terminalRefs = useRef<Map<string, TerminalChatHandle>>(new Map())
  // Session ids we've observed live at least once. A tab is only removed
  // by the periodic reconcile if it was live before and is now gone —
  // this gives a just-added tab a grace period to spin up its worker
  // before we'd consider it dead.
  const everLiveRef = useRef<Set<string>>(new Set())
  // First reconcile after (re)mount is strict: it drops any tab whose
  // worker isn't live right now, clearing stale tabs left over from a
  // backend restart. Later reconciles use the grace rule above.
  const firstReconcileRef = useRef(true)
  // Latest tabs / active index, readable inside the async reconcile
  // without capturing a stale closure. Updated in effects (not during
  // render) so we never write a ref mid-render.
  const tabsRef = useRef(tabs)
  const activeIdxRef = useRef(activeIdx)
  useEffect(() => { tabsRef.current = tabs }, [tabs])
  useEffect(() => { activeIdxRef.current = activeIdx }, [activeIdx])

  useEffect(() => { saveTabs(tabs) }, [tabs])

  // Listen for external tabs-changed events — sidebar dispatches one
  // when it deletes a global-* session. Re-read localStorage so the
  // panel doesn't keep a stale tab that respawns the dead worker on
  // next open. If the active tab vanished, fall back to index 0.
  useEffect(() => {
    const handler = () => {
      const fresh = loadTabs()
      setTabs(fresh)
      setActiveIdx(idx => Math.min(idx, Math.max(0, fresh.length - 1)))
    }
    // Someone else (the sidebar's "new session in this folder") added a
    // tab and wants it on screen. Read the list straight from storage
    // rather than from `tabs`: the changed-event above sets state, and
    // that state is not visible yet when both events fire back to back,
    // so trusting it here would select the wrong tab — or none, leaving
    // a session that never gets a PTY and so never actually starts.
    const focusHandler = (e: Event) => {
      const wanted = (e as CustomEvent<{ sessionId?: string }>).detail?.sessionId
      if (!wanted) return
      const fresh = loadTabs()
      const idx = fresh.findIndex(t => t.sessionId === wanted)
      if (idx === -1) return
      setTabs(fresh)
      setActiveIdx(idx)
    }
    window.addEventListener('global-terminal-tabs-changed', handler)
    window.addEventListener('open-global-terminal', focusHandler)
    return () => {
      window.removeEventListener('global-terminal-tabs-changed', handler)
      window.removeEventListener('open-global-terminal', focusHandler)
    }
  }, [])

  // Reconcile tabs against real per-session liveness — once on mount,
  // then on an interval while the panel is visible. A tab whose worker no
  // longer exists (killed externally via MCP/Sidebar, or swept on a
  // backend restart) is dropped, so the panel reflects reality instead of
  // showing a dead PTY or respawning the worker on the next attach. We do
  // NOT auto-add a replacement: a terminal closed externally stays closed.
  //
  // Liveness comes from the per-session /status endpoint, NOT the session
  // LIST. A quick terminal is listed under its "global-*" id only until it
  // writes a transcript; after the user sends a task it re-keys to its
  // daemon UUID and drops out of the list under "global-*" — even though
  // the worker is very much alive. Reconciling on list membership then
  // wrongly culled the active terminal mid-task. /status resolves the
  // "global-*" id through the SessionManager, so a live worker always
  // reports alive regardless of how the list keys it.
  //
  // First pass is strict (drop confirmed-dead now) to clear restart-stale
  // tabs. Later passes only drop tabs seen alive that then died, and never
  // the active tab — giving a just-opened tab time to spin up its worker.
  useEffect(() => {
    let cancelled = false
    const isGone = (s: SessionStatus) =>
      s.state === 'unknown' &&
      (s.detail === 'session not in memory' ||
        s.detail.toLowerCase().includes('does not have this session'))
    const reconcile = async () => {
      const current = tabsRef.current
      if (current.length === 0) return
      const checks = await Promise.all(current.map(async (t) => {
        try {
          const s = await sessionsAPI.getStatus(t.sessionId)
          return { id: t.sessionId, gone: isGone(s) }
        } catch {
          // Network/backend blip — never cull on uncertainty.
          return { id: t.sessionId, gone: false }
        }
      }))
      if (cancelled) return
      const gone = new Set(checks.filter((c) => c.gone).map((c) => c.id))
      checks.filter((c) => !c.gone).forEach((c) => everLiveRef.current.add(c.id))
      const strict = firstReconcileRef.current
      firstReconcileRef.current = false
      setTabs((prev) => {
        const activeId = prev[activeIdxRef.current]?.sessionId
        const alive = prev.filter((t) => {
          if (!gone.has(t.sessionId)) return true // alive → keep
          if (t.sessionId === activeId) return true // never cull the active tab
          if (!strict && !everLiveRef.current.has(t.sessionId)) return true // grace: still spinning up
          return false
        })
        if (alive.length === prev.length) return prev
        setActiveIdx((idx) => Math.max(0, Math.min(idx, alive.length - 1)))
        return alive
      })
    }
    void reconcile()
    const interval = visible ? window.setInterval(() => void reconcile(), 5000) : undefined
    return () => { cancelled = true; if (interval) window.clearInterval(interval) }
  }, [visible])

  // Visual viewport for mobile keyboard — update immediately in both directions
  useEffect(() => {
    const vv = window.visualViewport
    if (!vv) return
    const update = () => {
      const kb = Math.max(0, window.innerHeight - vv.height - vv.offsetTop)
      setKeyboardOffset(kb)
    }
    vv.addEventListener('resize', update)
    vv.addEventListener('scroll', update)
    return () => { vv.removeEventListener('resize', update); vv.removeEventListener('scroll', update) }
  }, [])

  // Refit after panel height settles following keyboard change
  useEffect(() => {
    const id = tabs[activeIdx]?.sessionId
    if (!id) return
    const t = setTimeout(() => terminalRefs.current.get(id)?.refit(), 80)
    return () => clearTimeout(t)
  }, [keyboardOffset, activeIdx, tabs])

  // Refit when panel becomes visible
  useEffect(() => {
    if (!visible) return
    const id = tabs[activeIdx]?.sessionId
    const t = setTimeout(() => { if (id) terminalRefs.current.get(id)?.refit() }, 350)
    return () => clearTimeout(t)
  }, [visible])

  const handleAddTab = useCallback(() => {
    setTabs(prev => {
      const tab = newTab(prev.length + 1)
      setActiveIdx(prev.length)
      return [...prev, tab]
    })
  }, [])

  const handleCloseTab = useCallback((idx: number, e: React.MouseEvent) => {
    e.stopPropagation()
    // Only remove the tab visually — DO NOT delete the session. In
    // daemon-backed mode sessions live independently of UI; the user
    // can re-attach later via Sidebar or SessionsModal. Explicit kill
    // is the Trash button (handleKillActive) and SessionsModal row.
    setTabs(prev => {
      const next = prev.filter((_, i) => i !== idx)
      if (next.length === 0) {
        const fresh = newTab(1)
        setActiveIdx(0)
        onClose()
        return [fresh]
      }
      setActiveIdx(cur => (cur >= idx && cur > 0) ? cur - 1 : Math.min(cur, next.length - 1))
      return next
    })
  }, [onClose])

  const handleKillActive = useCallback(async () => {
    const idx = activeIdx
    const tab = tabs[idx]
    if (!tab) return
    // Kill stops the worker only. The transcript stays on disk so the
    // session remains listed and resumable — closing a terminal is not
    // a request to throw the conversation away.
    try { await sessionsAPI.killSession(tab.sessionId) } catch {}
    // REMOVE the tab — do NOT remount it. Bumping sessionKey re-inits the
    // TerminalChat WS, which calls GetOrCreate and respawns a fresh empty
    // worker under a "grimoire-<id>" token — exactly the "killed session
    // came back empty with a grimoire-* name" bug. A killed terminal
    // should just go away.
    setTabs(prev => {
      const next = prev.filter((_, i) => i !== idx)
      if (next.length === 0) { onClose(); return next }
      setActiveIdx(cur => (cur >= idx && cur > 0) ? cur - 1 : Math.min(cur, next.length - 1))
      return next
    })
  }, [tabs, activeIdx, onClose])

  const handleRestartActive = useCallback(() => {
    const id = tabs[activeIdx]?.sessionId
    if (id) terminalRefs.current.get(id)?.restart()
  }, [tabs, activeIdx])

  // ── Session actions kebab (⋮) — the mobile access point for
  // Export/Fork/Rename/Compact/Kill. Mirrors ChatPanel's menu; acts on
  // the ACTIVE tab's session. Dropdown is portaled into document.body so
  // xterm's stacking context can't clip it.
  const [kebabOpen, setKebabOpen] = useState(false)
  const [kebabPos, setKebabPos] = useState<{ top: number; right: number } | null>(null)
  const [compacting, setCompacting] = useState(false)
  const kebabRef = useRef<HTMLDivElement>(null)
  const kebabBtnRef = useRef<HTMLButtonElement>(null)

  useEffect(() => {
    if (!kebabOpen) return
    const handler = (e: PointerEvent) => {
      const target = e.target as Node
      const inTrigger = kebabRef.current?.contains(target)
      const inDropdown = (target as HTMLElement).closest?.('[data-terminal-kebab-dropdown]')
      if (!inTrigger && !inDropdown) setKebabOpen(false)
    }
    window.addEventListener('pointerdown', handler)
    return () => window.removeEventListener('pointerdown', handler)
  }, [kebabOpen])

  useEffect(() => {
    if (!kebabOpen || !kebabBtnRef.current) return
    const r = kebabBtnRef.current.getBoundingClientRect()
    setKebabPos({ top: r.bottom + 4, right: window.innerWidth - r.right })
  }, [kebabOpen])

  const handleExport = useCallback(() => {
    const id = tabs[activeIdx]?.sessionId
    setKebabOpen(false)
    if (!id) return
    const a = document.createElement('a')
    a.href = `/api/sessions/${id}/jsonl`
    a.download = `${id}.jsonl`
    document.body.appendChild(a)
    a.click()
    a.remove()
  }, [tabs, activeIdx])

  const handleFork = useCallback(() => {
    const tab = tabs[activeIdx]
    setKebabOpen(false)
    if (!tab) return
    const suggested = tab.label ? `${tab.label} (fork)` : 'fork'
    const name = window.prompt('Имя для форка:', suggested)
    if (name == null) return
    const trimmed = name.trim()
    if (!trimmed) return
    // Reuse the existing fork flow (HomePage listens and opens the fork
    // in its ChatPanel) rather than forking inside the throwaway tab.
    window.dispatchEvent(new CustomEvent('fork-session-request', {
      detail: { sourceId: tab.sessionId, name: trimmed },
    }))
  }, [tabs, activeIdx])

  const handleRename = useCallback(async () => {
    const tab = tabs[activeIdx]
    setKebabOpen(false)
    if (!tab) return
    const name = window.prompt('Переименовать терминал:', tab.label)
    if (name == null) return
    const trimmed = name.trim()
    if (!trimmed || trimmed === tab.label) return
    setTabs(prev => prev.map((t, i) => i === activeIdx ? { ...t, label: trimmed } : t))
    try {
      await sessionsAPI.renameSession(tab.sessionId, trimmed)
    } catch {
      /* rename is best-effort — the tab label already updated locally */
    }
  }, [tabs, activeIdx])

  const handleCompact = useCallback(async () => {
    const id = tabs[activeIdx]?.sessionId
    if (!id || compacting) return
    setKebabOpen(false)
    setCompacting(true)
    try {
      const r = await fetch(`/api/sessions/${encodeURIComponent(id)}/compact`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ generate_ledger: true }),
      })
      if (r.status === 404) {
        // No on-disk transcript yet — nothing to compact, just restart.
        console.info('[compact] skipped: no transcript on disk yet')
      } else if (!r.ok) {
        throw new Error(`HTTP ${r.status}`)
      } else {
        const j = await r.json()
        alert(formatCompactResult(j))
      }
      handleRestartActive()
    } catch (err) {
      alert('Compact failed: ' + (err as Error).message)
    } finally {
      setCompacting(false)
    }
  }, [tabs, activeIdx, compacting, handleRestartActive])

  // Same external restart trigger ChatPanel listens to — Sidebar
  // dispatches after a successful Compact so the live daemon worker
  // reloads from the shrunken JSONL. We match against ANY tab, not
  // just the active one, so background tabs reload too.
  useEffect(() => {
    const onRestartReq = (e: Event) => {
      const ce = e as CustomEvent<{ sessionId: string }>
      const target = ce.detail?.sessionId
      if (!target) return
      const handle = terminalRefs.current.get(target)
      if (handle) handle.restart()
    }
    window.addEventListener('claude-session-restart-request', onRestartReq)
    return () => window.removeEventListener('claude-session-restart-request', onRestartReq)
  }, [])

  const sendKey = useCallback((data: string) => {
    const id = tabs[activeIdx]?.sessionId
    if (id) terminalRefs.current.get(id)?.sendKey(data)
  }, [tabs, activeIdx])

  const blurTerminal = useCallback(() => {
    const id = tabs[activeIdx]?.sessionId
    if (id) terminalRefs.current.get(id)?.blur()
  }, [tabs, activeIdx])

  // Keep mounted to preserve WS connections; use display:none on the outer div
  return (
    <div
      className="fixed right-0 flex flex-col z-20 top-14 w-full md:w-[680px] terminal-panel"
      style={{ bottom: `${keyboardOffset}px`, display: visible ? undefined : 'none' }}
    >
      <div className="terminal-scanlines" />

      {/* Header */}
      <div className="terminal-header relative z-10 flex-shrink-0 px-3 py-2 flex items-center justify-between">
        <div className="flex items-center gap-2.5 min-w-0 flex-1">
          <span className="terminal-led" />
          <div className="font-mono font-semibold text-cyan-400/80" style={{ fontSize: 10, letterSpacing: '0.18em' }}>
            CLAUDE / TERMINAL
          </div>
          <StatusBadge status={activeStatus} />
        </div>
        <div className="flex items-center gap-0.5 flex-shrink-0">
          <button onClick={handleRestartActive} className="terminal-btn" title="Restart Session">
            <RotateCcw className="w-3 h-3" />
          </button>
          <button onClick={handleKillActive} className="terminal-btn terminal-btn-kill hidden md:inline-flex" title="Kill Session">
            <Trash2 className="w-3 h-3" />
          </button>
          {/* Session actions kebab — visible on ALL viewports (primary
              access point for Export/Fork/Rename/Compact/Kill on mobile). */}
          <div className="relative" ref={kebabRef}>
            <button
              ref={kebabBtnRef}
              onClick={() => setKebabOpen(v => !v)}
              className={`terminal-btn ${kebabOpen ? 'bg-white/5 text-slate-300' : ''}`}
              title="More actions"
              aria-label="Open actions menu"
            >
              <MoreVertical className="w-3 h-3" />
            </button>
          </div>
          <button
            onClick={() => {
              setShowKeyboard(v => {
                const next = !v
                localStorage.setItem('terminal.showKeyboard', String(next))
                return next
              })
              setTimeout(() => {
                const id = tabs[activeIdx]?.sessionId
                if (id) terminalRefs.current.get(id)?.refit()
              }, 50)
            }}
            className={`terminal-btn md:hidden ${showKeyboard ? 'opacity-100' : 'opacity-40'}`}
            title="Toggle keyboard"
          >
            <i className="fas fa-keyboard text-[10px]" />
          </button>
          <button onClick={onClose} className="terminal-btn" title="Close">
            <X className="w-3 h-3" />
          </button>
        </div>
      </div>

      {/* Tab bar */}
      <div
        className="relative z-10 flex items-center flex-shrink-0 overflow-x-auto"
        style={{ background: '#040608', borderBottom: '1px solid rgba(255,255,255,0.04)' }}
      >
        {tabs.map((tab, idx) => (
          <button
            key={tab.sessionId}
            onClick={() => setActiveIdx(idx)}
            className={`group relative flex items-center gap-1.5 px-3 h-7 font-mono text-[10px] whitespace-nowrap flex-shrink-0 transition-colors border-r border-white/[0.04] ${
              idx === activeIdx
                ? 'text-cyan-400/90 bg-[#06080e]'
                : 'text-slate-600 hover:text-slate-400 hover:bg-white/[0.02]'
            }`}
          >
            {idx === activeIdx && (
              <span className="absolute bottom-0 left-0 right-0 h-px bg-cyan-500/40" />
            )}
            <span>{tab.label}</span>
            <span
              role="button"
              aria-label="Close tab"
              onClick={(e) => handleCloseTab(idx, e)}
              className={`text-[12px] leading-none transition-all ${
                idx === activeIdx
                  ? 'text-slate-500 hover:text-red-400 opacity-50 hover:opacity-100'
                  : 'opacity-0 group-hover:opacity-40 hover:!text-red-400 hover:!opacity-100'
              }`}
            >
              ×
            </span>
          </button>
        ))}
        <button
          onClick={handleAddTab}
          className="px-3 h-7 text-slate-700 hover:text-cyan-400 transition-colors font-mono text-sm flex-shrink-0 leading-none"
          title="New terminal (Ctrl+T)"
        >
          +
        </button>
      </div>

      {/* Terminal area — ONLY the active tab is mounted. Daemon-backed
          sessions survive remount (the worker keeps running in claude
          daemon), so switching tabs re-attaches to existing PTYs
          without spawning new ones. The previous "mount all, hide
          inactive" rendered every tab as a live WS connection — when
          three tabs were restored from localStorage, opening the
          panel spawned three daemon workers at once. */}
      <div className="flex-1 min-h-0 relative z-10 flex flex-col">
        {everOpened && tabs[activeIdx] && (
          <TerminalChat
            ref={(r) => {
              const sid = tabs[activeIdx].sessionId
              if (r) terminalRefs.current.set(sid, r)
              else terminalRefs.current.delete(sid)
            }}
            key={`${tabs[activeIdx].sessionId}-${tabs[activeIdx].sessionKey}`}
            sessionId={tabs[activeIdx].sessionId}
            // Only a label the user actually chose is worth naming the
            // worker after — the auto "terminal N" ones would replace
            // the backend's own default with something no more useful.
            // A session started from a folder arrives here already
            // labelled, and that name is the whole point of it.
            sessionName={/^terminal \d+$/.test(tabs[activeIdx].label) ? undefined : tabs[activeIdx].label}
            dangerousMode={true}
            onFocus={onMobileSidebarClose}
            onReady={() => {
              // Auto-repaint after WS open. Refit only — never send
              // Ctrl+L automatically, claude's TUI may interpret it as
              // a slash action and wipe the conversation. The resize
              // alone reaches the PTY via SIGWINCH and is enough to
              // re-lay-out the current frame at the real xterm dims.
              const sid = tabs[activeIdx].sessionId
              window.setTimeout(() => {
                const r = terminalRefs.current.get(sid)
                if (!r) return
                try { r.refit() } catch {}
              }, 800)
            }}
          />
        )}
      </div>

      {showKeyboard && <div className="md:hidden flex-shrink-0 h-2" style={{ background: '#06080e' }} />}
      {showKeyboard && (
        <div className="md:hidden flex-shrink-0 relative z-10 terminal-keyboard">
          <div className="terminal-key-row">
            <TermKey variant="danger"  label="esc"  onPress={() => sendKey('\x1b')}   />
            <TermKey variant="nav"     label="↑"    onPress={() => sendKey('\x1b[A')} />
            <TermKey variant="nav"     label="↓"    onPress={() => sendKey('\x1b[B')} />
            <TermKey variant="nav"     label="←"    onPress={() => sendKey('\x1b[D')} />
            <TermKey variant="nav"     label="→"    onPress={() => sendKey('\x1b[C')} />
          </div>
          <div className="terminal-key-row">
            <TermKey variant="danger"  label="^C"    onPress={() => sendKey('\x03')} />
            <TermKey variant="default" label="Paste" onPress={async () => {
              try {
                const t = await navigator.clipboard.readText()
                if (t) { sendKey(t); return }
              } catch {}
              setPasteOpen(true)
            }} />
            <TermKey variant="enter"   label="↵"    onPress={() => sendKey('\r')}   />
            <TermKey variant="nav"     label="done" onPress={blurTerminal}          />
          </div>
        </div>
      )}

      {pasteOpen && (
        <PasteOverlay
          onCancel={() => setPasteOpen(false)}
          onPaste={(text) => { if (text) sendKey(text); setPasteOpen(false) }}
        />
      )}

      {/* Kebab dropdown — portaled to document.body so xterm's stacking
          context can't clip it. Acts on the active tab's session. */}
      {kebabOpen && kebabPos && createPortal(
        <div
          data-terminal-kebab-dropdown
          className="fixed z-[100] min-w-[180px] bg-[#0a0b10] border border-white/[0.09] rounded shadow-2xl py-1"
          style={{ top: kebabPos.top, right: kebabPos.right }}
        >
          <button
            onClick={() => { setKebabOpen(false); handleRestartActive() }}
            className="w-full flex items-center gap-2 px-3 py-1.5 text-[11px] font-mono text-slate-300 hover:bg-white/5 transition-colors"
          >
            <RefreshCw className="w-3 h-3 text-amber-400/80" />
            Restart session
          </button>
          <button
            onClick={handleExport}
            className="w-full flex items-center gap-2 px-3 py-1.5 text-[11px] font-mono text-slate-300 hover:bg-white/5 transition-colors"
          >
            <FileJson className="w-3 h-3 text-amber-400/80" />
            Export .jsonl
          </button>
          <button
            onClick={handleFork}
            className="w-full flex items-center gap-2 px-3 py-1.5 text-[11px] font-mono text-slate-300 hover:bg-white/5 transition-colors"
          >
            <GitFork className="w-3 h-3 text-violet-400/80" />
            Fork…
          </button>
          <button
            onClick={handleRename}
            className="w-full flex items-center gap-2 px-3 py-1.5 text-[11px] font-mono text-slate-300 hover:bg-white/5 transition-colors"
          >
            <Pencil className="w-3 h-3 text-cyan-400/80" />
            Rename…
          </button>
          <button
            onClick={handleCompact}
            disabled={compacting}
            className={`w-full flex items-center gap-2 px-3 py-1.5 text-[11px] font-mono text-slate-300 hover:bg-white/5 transition-colors ${compacting ? 'opacity-40 cursor-not-allowed' : ''}`}
            title="Evict bulky tool_result payloads from older turns. Original archived. Effect lands on next resume."
          >
            <Archive className={`w-3 h-3 text-emerald-400/80 ${compacting ? 'animate-pulse' : ''}`} />
            {compacting ? 'Compacting…' : 'Compact'}
          </button>
          {/* Mobile-only Kill (destructive). Desktop keeps the standalone
              toolbar Kill button next to the kebab. */}
          <div className="md:hidden h-px bg-white/[0.06] my-1" />
          <button
            onClick={() => { setKebabOpen(false); handleKillActive() }}
            className="md:hidden w-full flex items-center gap-2 px-3 py-1.5 text-[11px] font-mono text-rose-300 hover:bg-rose-500/10 transition-colors"
          >
            <Trash2 className="w-3 h-3 text-rose-400/80" />
            Kill session
          </button>
        </div>,
        document.body,
      )}
    </div>
  )
}

function PasteOverlay({ onCancel, onPaste }: { onCancel: () => void; onPaste: (text: string) => void }) {
  const ref = useRef<HTMLTextAreaElement>(null)
  const [kbOffset, setKbOffset] = useState(0)
  useEffect(() => {
    ref.current?.focus()
    const vv = window.visualViewport
    if (!vv) return
    const update = () => setKbOffset(Math.max(0, window.innerHeight - vv.height - vv.offsetTop))
    update()
    vv.addEventListener('resize', update)
    vv.addEventListener('scroll', update)
    return () => {
      vv.removeEventListener('resize', update)
      vv.removeEventListener('scroll', update)
    }
  }, [])
  return createPortal(
    <div
      style={{
        position: 'fixed',
        top: 0,
        left: 0,
        right: 0,
        bottom: kbOffset,
        zIndex: 9999,
        background: 'rgba(0,0,0,0.65)',
        display: 'flex',
        alignItems: 'flex-end',
        boxSizing: 'border-box',
      }}
      onClick={onCancel}
    >
      <div
        style={{
          boxSizing: 'border-box',
          width: '100%',
          padding: 12,
          background: '#1a1d24',
          borderTop: '1px solid #2a2e38',
        }}
        onClick={(e) => e.stopPropagation()}
      >
        <div style={{ color: '#9ca3af', fontSize: 12, marginBottom: 8 }}>
          Долгий тап в поле → выбери «Вставить»
        </div>
        <textarea
          ref={ref}
          autoFocus
          rows={3}
          onPaste={(e) => {
            const t = e.clipboardData.getData('text')
            e.preventDefault()
            onPaste(t)
          }}
          onChange={(e) => {
            const t = e.target.value
            if (t) onPaste(t)
          }}
          style={{
            boxSizing: 'border-box',
            display: 'block',
            width: '100%',
            background: '#0a0c12',
            color: '#fff',
            border: '1px solid #333',
            borderRadius: 6,
            padding: 8,
            fontFamily: 'monospace',
            fontSize: 16,
            resize: 'none',
          }}
        />
        <div style={{ display: 'flex', justifyContent: 'flex-end', marginTop: 8 }}>
          <button
            onClick={onCancel}
            style={{ color: '#9ca3af', fontSize: 14, padding: '6px 12px', background: 'transparent', border: 'none' }}
          >
            Отмена
          </button>
        </div>
      </div>
    </div>,
    document.body,
  )
}

// StatusBadge mirrors the one in ChatPanel — same colour conventions so
// users learn the dot meanings once. Hidden when status is null
// (panel just opened / no active session yet).
function StatusBadge({ status }: { status: SessionStatus | null }) {
  if (!status) return null
  const { color, label } = badgeMeta(status)
  const tooltip = status.detail ? `${label} · ${status.detail}` : label
  return (
    <div
      className="flex items-center gap-1 flex-shrink-0 ml-1"
      title={tooltip}
      style={{ fontSize: 9 }}
    >
      <span
        className="inline-block rounded-full"
        style={{
          width: 7,
          height: 7,
          background: color,
          boxShadow: status.tempo === 'active' ? `0 0 6px ${color}` : 'none',
        }}
      />
      <span className="font-mono uppercase tracking-wider text-slate-500">
        {label}
      </span>
    </div>
  )
}

function badgeMeta(s: SessionStatus): { color: string; label: string } {
  switch (s.tempo) {
    case 'active':
      return { color: '#facc15', label: 'working' }
    case 'blocked':
      return { color: '#fb923c', label: 'needs you' }
    case 'idle':
      if (s.state === 'done') return { color: '#22c55e', label: 'done' }
      return { color: '#94a3b8', label: 'idle' }
  }
  switch (s.state) {
    case 'failed':
      return { color: '#ef4444', label: 'failed' }
    case 'stopped':
      return { color: '#6b7280', label: 'stopped' }
    case 'running':
      return { color: '#22d3ee', label: 'running' }
  }
  return { color: '#64748b', label: 'unknown' }
}
