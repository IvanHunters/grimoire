import { useState, useRef, useEffect } from 'react'
import { Search, ChevronDown, Menu, X as XIcon, Kanban, SquareTerminal } from 'lucide-react'
import { useNavigate } from 'react-router-dom'
import { useNotes } from '../../contexts/NotesContext'
import NewNoteModal from '../modals/NewNoteModal'
import SearchModal from '../modals/SearchModal'
import ImportDBModal from '../modals/ImportDBModal'
import GlobalTerminalPanel from '../chat/GlobalTerminalPanel'
import SessionsModal from '../sessions/SessionsModal'
import TranscriptViewer from '../sessions/TranscriptViewer'
import ResumeChatModal from '../sessions/ResumeChatModal'
import { exportToPDF, exportToWord, exportAllNotesToZip, exportToHTML } from '../../utils/export'
import type { Note } from '../../types/note'

interface HeaderProps {
  onNoteSelect?: (note: Note) => void
  previewRef?: React.RefObject<HTMLDivElement | null>
  onToggleMobileSidebar?: () => void
  onCloseMobileSidebar?: () => void
  mobileSidebarOpen?: boolean
}

function Header({ onNoteSelect, previewRef, onToggleMobileSidebar, onCloseMobileSidebar, mobileSidebarOpen }: HeaderProps) {
  const { folders, createNote, notes, currentNote } = useNotes()
  const navigate = useNavigate()
  const [showNewNoteModal, setShowNewNoteModal] = useState(false)
  const [showSearchModal, setShowSearchModal] = useState(false)
  const [showExportMenu, setShowExportMenu] = useState(false)
  const [showImportDB, setShowImportDB] = useState(false)
  const [globalTerminalOpen, setGlobalTerminalOpen] = useState(false)
  const [sessionsModalOpen, setSessionsModalOpen] = useState(false)
  const [viewerSessionId, setViewerSessionId] = useState<string | null>(null)
  const [viewerScrollLine, setViewerScrollLine] = useState<number | undefined>(undefined)
  const [resumeSessionId, setResumeSessionId] = useState<string | null>(null)
  // Transcript to continue when it differs from the session's own id.
  const [resumeFrom, setResumeFrom] = useState<string | null>(null)
  const [resumeSessionName, setResumeSessionName] = useState<string>('')
  const [resumeMode, setResumeMode] = useState<'resume' | 'fork' | 'attach'>('resume')
  const exportMenuRef = useRef<HTMLDivElement>(null)

  // Opening a transcript leaves the underlying modal mounted — that's
  // how the back-stack works: X on viewer returns to whichever modal
  // launched it (SessionsModal or GlobalSearchModal). Z-index handles
  // visual stacking.
  const openTranscript = (sessionId: string, lineNumber?: number) => {
    setViewerSessionId(sessionId)
    setViewerScrollLine(lineNumber)
  }

  // attachToLive opens ResumeChatModal in 'attach' mode, hooking up to
  // an existing live daemon worker by its UUID. Bypasses the transcript
  // viewer — that's pointless for sessions still in flight.
  const attachToLive = (sessionId: string, name: string) => {
    setResumeMode('attach')
    // Clear any transcript left from a previous open. Without this the
    // panel attached to the new session while still resuming the old
    // one's transcript — the header read "RESUMING · <previous row>"
    // and the terminal showed that conversation.
    setResumeFrom(null)
    setResumeSessionId(sessionId)
    setResumeSessionName(name)
  }

  // Cmd+K / Ctrl+K opens the SessionsModal (which has its own search
  // input). Cmd+Shift+S also opens SessionsModal. Notes search keeps
  // its own shortcut (Cmd+Shift+F) untouched.
  useEffect(() => {
    const handler = (e: KeyboardEvent) => {
      const mod = e.metaKey || e.ctrlKey
      if (!mod) return
      if (e.key === 'k' || e.key === 'K') {
        if (e.shiftKey || e.altKey) return
        e.preventDefault()
        setSessionsModalOpen(true)
        return
      }
      if (e.shiftKey && (e.key === 's' || e.key === 'S')) {
        e.preventDefault()
        setSessionsModalOpen(true)
      }
    }
    // Sidebar (and anywhere else) can open the Sessions Modal via a
    // window event — keeps state private to Header without lifting it
    // up to a shared parent or context.
    const openHandler = () => setSessionsModalOpen(true)
    // The sidebar starts sessions too (e.g. "new session in this
    // folder"); it adds the tab itself and asks here for the panel to be
    // shown, so the new session is on screen instead of only existing.
    const openTerminal = () => setGlobalTerminalOpen(true)
    // The sidebar opens transcripts too: clicking a STOPPED session
    // should show what it did, not spawn an empty worker under its id.
    const openTranscriptEvent = (e: Event) => {
      const id = (e as CustomEvent<{ sessionId?: string }>).detail?.sessionId
      if (id) openTranscript(id)
    }
    // Continue a stopped session while KEEPING its identity: the row's
    // own id stays the session, and the transcript is only what is
    // resumed. Opening it under the transcript's id instead made the
    // session answer to a different id than the row it came from.
    const resumeEvent = (e: Event) => {
      const d = (e as CustomEvent<{ sessionId?: string; resumeFrom?: string; name?: string }>).detail
      if (!d?.sessionId) return
      setResumeMode('resume')
      setResumeFrom(d.resumeFrom ?? null)
      setResumeSessionName(d.name ?? '')
      setResumeSessionId(d.sessionId)
    }
    window.addEventListener('keydown', handler)
    window.addEventListener('open-sessions-modal', openHandler)
    window.addEventListener('open-global-terminal', openTerminal)
    window.addEventListener('open-session-transcript', openTranscriptEvent)
    window.addEventListener('open-session-resume', resumeEvent)
    return () => {
      window.removeEventListener('keydown', handler)
      window.removeEventListener('open-sessions-modal', openHandler)
      window.removeEventListener('open-global-terminal', openTerminal)
      window.removeEventListener('open-session-transcript', openTranscriptEvent)
      window.removeEventListener('open-session-resume', resumeEvent)
    }
  }, [])

  const handleNewNote = () => setShowNewNoteModal(true)

  const handleCreateNote = async (name: string, folder: string) => {
    try {
      const newNote = await createNote(name, folder)
      onNoteSelect?.(newNote)
      setShowNewNoteModal(false)
    } catch (error) {
      console.error('Failed to create note:', error)
    }
  }

  const handleSearch = () => setShowSearchModal(true)

  const handleSearchNoteSelect = (noteId: string) => {
    const note = notes.find(n => n.id === noteId)
    if (note) onNoteSelect?.(note)
  }

  const handleExport = async (format: 'md' | 'pdf' | 'docx' | 'zip') => {
    setShowExportMenu(false)

    if (!currentNote && format !== 'zip') {
      alert('Please select a note to export')
      return
    }

    try {
      switch (format) {
        case 'md':
          exportMarkdown()
          break
        case 'pdf':
          if (!previewRef?.current) {
            alert('Preview not available. Please switch to split or preview mode first.')
            return
          }
          await exportToPDF(currentNote!, previewRef.current)
          break
        case 'html':
          if (!previewRef?.current) {
            alert('Preview not available. Please switch to split or preview mode first.')
            return
          }
          await exportToHTML(currentNote!, previewRef.current)
          break
        case 'docx':
          await exportToWord(currentNote!)
          break
        case 'zip':
          await exportAllNotesToZip(notes)
          break
      }
    } catch (error) {
      console.error('Export failed:', error)
      alert(`Export failed: ${error instanceof Error ? error.message : 'Unknown error'}`)
    }
  }

  const handleExportDB = () => {
    const link = document.createElement('a')
    link.href = '/api/export/db'
    link.download = `markdown-backup-${new Date().toISOString().slice(0, 10)}.zip`
    document.body.appendChild(link)
    link.click()
    document.body.removeChild(link)
    setShowExportMenu(false)
  }

  const exportMarkdown = () => {
    if (!currentNote) return
    const filename = `${currentNote.title.replace(/[^a-z0-9]/gi, '-').toLowerCase()}.md`
    const blob = new Blob([currentNote.content], { type: 'text/markdown;charset=utf-8' })
    const url = URL.createObjectURL(blob)
    const link = document.createElement('a')
    link.href = url
    link.download = filename
    document.body.appendChild(link)
    link.click()
    document.body.removeChild(link)
    URL.revokeObjectURL(url)
  }

  useEffect(() => {
    const handleClickOutside = (e: MouseEvent) => {
      if (exportMenuRef.current && !exportMenuRef.current.contains(e.target as Node)) {
        setShowExportMenu(false)
      }
    }
    if (showExportMenu) {
      document.addEventListener('mousedown', handleClickOutside)
      return () => document.removeEventListener('mousedown', handleClickOutside)
    }
  }, [showExportMenu])

  const menuItemCls = "w-full flex items-center gap-3 px-4 py-2 text-xs font-mono text-slate-500 hover:text-slate-300 hover:bg-white/[0.03] transition-colors text-left"

  return (
    <>
      <header
        className="h-14 flex items-center justify-between px-5 relative z-50 flex-shrink-0"
        style={{
          background: '#0a0b10',
          borderBottom: '1px solid rgba(6,182,212,0.1)',
        }}
      >
        {/* Left: Hamburger (mobile) + Logo */}
        <div className="flex items-center gap-2">
          {/* Hamburger — mobile only */}
          <button
            onClick={onToggleMobileSidebar}
            className="md:hidden p-2 -ml-1 text-slate-500 hover:text-cyan-400 hover:bg-white/5 rounded transition-colors"
            title="Toggle sidebar"
          >
            {mobileSidebarOpen ? <XIcon className="w-4 h-4" /> : <Menu className="w-4 h-4" />}
          </button>
          <span
            className="font-mono font-bold text-base tracking-tight select-none"
            style={{ fontFamily: "'JetBrains Mono', ui-monospace, monospace" }}
          >
            <span style={{ color: '#06b6d4' }}>md</span>
            <span style={{ color: 'rgba(100,116,139,0.5)' }}>/</span>
            <span style={{ color: 'rgba(100,116,139,0.35)', fontSize: '0.8em', marginLeft: '1px' }}>editor</span>
          </span>
        </div>

        {/* Right: Actions */}
        <div className="flex items-center gap-1">
          {/* Quick terminal */}
          <button
            onClick={() => setGlobalTerminalOpen(v => !v)}
            className={`p-2 rounded transition-colors ${globalTerminalOpen ? 'text-cyan-400 bg-cyan-500/10' : 'text-slate-600 hover:text-cyan-400 hover:bg-white/5'}`}
            title="Quick Terminal (Claude)"
          >
            <SquareTerminal className="w-4 h-4" />
          </button>

          {/* Tasks */}
          <button
            onClick={() => navigate('/tasks')}
            className="p-2 text-slate-600 hover:text-cyan-400 hover:bg-white/5 rounded transition-colors"
            title="Task Tracker"
          >
            <Kanban className="w-4 h-4" />
          </button>

          {/* New Note */}
          <button
            onClick={handleNewNote}
            className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-mono bg-cyan-500/15 text-cyan-400 border border-cyan-500/25 rounded hover:bg-cyan-500/25 hover:border-cyan-500/40 transition-colors"
            title="New Note (Cmd+N)"
          >
            <span className="text-cyan-600 text-[10px]">+</span>
            <span>new</span>
          </button>

          {/* Search */}
          <button
            onClick={handleSearch}
            className="p-2 text-slate-600 hover:text-cyan-400 hover:bg-white/5 rounded transition-colors"
            title="Search All Notes (Cmd+Shift+F)"
          >
            <Search className="w-4 h-4" />
          </button>

          {/* Export Dropdown — hidden on mobile */}
          <div className="relative hidden md:block" ref={exportMenuRef}>
            <button
              onClick={() => setShowExportMenu(!showExportMenu)}
              className="flex items-center gap-1.5 px-3 py-1.5 text-xs font-mono text-slate-500 hover:text-slate-300 hover:bg-white/5 rounded transition-colors"
              title="Export"
            >
              <i className="fas fa-download text-[10px]" />
              <span>export</span>
              <ChevronDown className={`w-3 h-3 transition-transform duration-150 ${showExportMenu ? 'rotate-180' : ''}`} />
            </button>

            {showExportMenu && (
              <div
                className="absolute right-0 mt-1.5 w-52 rounded-lg overflow-hidden z-[100]"
                style={{
                  background: '#0d0f17',
                  border: '1px solid rgba(255,255,255,0.08)',
                  boxShadow: '0 8px 32px rgba(0,0,0,0.6), 0 0 0 1px rgba(6,182,212,0.05)',
                }}
              >
                <div className="px-3 py-2 border-b border-white/[0.05]">
                  <span className="text-[9px] font-mono font-semibold tracking-widest text-slate-700 uppercase">
                    Export as
                  </span>
                </div>
                <div className="py-1">
                  <button onClick={() => handleExport('md')} className={menuItemCls}>
                    <span className="text-slate-700 w-4 text-center font-mono text-[10px]">.md</span>
                    <span>Markdown</span>
                  </button>
                  <button onClick={() => handleExport('pdf')} className={menuItemCls}>
                    <span className="text-slate-700 w-4 text-center font-mono text-[10px]">pdf</span>
                    <span>PDF</span>
                  </button>
                  <button onClick={() => handleExport('html')} className={menuItemCls}>
                    <span className="text-slate-700 w-4 text-center font-mono text-[10px]">htm</span>
                    <span>HTML preview</span>
                  </button>
                  <button onClick={() => handleExport('docx')} className={menuItemCls}>
                    <span className="text-slate-700 w-4 text-center font-mono text-[10px]">doc</span>
                    <span>Word (.docx)</span>
                  </button>
                  <div className="my-1 border-t border-white/[0.05]" />
                  <button onClick={() => handleExport('zip')} className={menuItemCls}>
                    <span className="text-slate-700 w-4 text-center font-mono text-[10px]">zip</span>
                    <span>All notes as ZIP</span>
                  </button>
                  <div className="my-1 border-t border-white/[0.05]" />
                  <div className="px-3 py-1.5">
                    <span className="text-[9px] font-mono font-semibold tracking-widest text-slate-700 uppercase">Database</span>
                  </div>
                  <button onClick={handleExportDB} className={menuItemCls}>
                    <span className="text-slate-700 w-4 text-center font-mono text-[10px]">db</span>
                    <span>DB Backup (notes + files)</span>
                  </button>
                  <button onClick={() => { setShowExportMenu(false); setShowImportDB(true) }} className={menuItemCls}>
                    <span className="text-slate-700 w-4 text-center font-mono text-[10px]">↑</span>
                    <span>Restore from backup</span>
                  </button>
                </div>
              </div>
            )}
          </div>
        </div>
      </header>

      <NewNoteModal
        visible={showNewNoteModal}
        onClose={() => setShowNewNoteModal(false)}
        folders={folders.map((f) => ({ path: f.path, name: f.name }))}
        onCreate={handleCreateNote}
      />

      <SearchModal
        visible={showSearchModal}
        onClose={() => setShowSearchModal(false)}
        onNoteSelect={handleSearchNoteSelect}
      />
      <ImportDBModal
        visible={showImportDB}
        onClose={() => setShowImportDB(false)}
        onImported={() => window.location.reload()}
      />
      <GlobalTerminalPanel
        visible={globalTerminalOpen}
        onClose={() => setGlobalTerminalOpen(false)}
        onMobileSidebarClose={onCloseMobileSidebar}
      />

      <SessionsModal
        visible={sessionsModalOpen}
        onClose={() => setSessionsModalOpen(false)}
        onOpenSession={(id, isLive, name) => {
          // Live → attach to running worker (no transcript needed).
          // Historical → open viewer; user picks Continue/Fork from there.
          if (isLive) attachToLive(id, name)
          else openTranscript(id)
        }}
        currentProjectCwd={currentNote?.projectPath || undefined}
      />
      <TranscriptViewer
        visible={!!viewerSessionId}
        sessionId={viewerSessionId}
        scrollToLine={viewerScrollLine}
        onClose={() => {
          setViewerSessionId(null)
          setViewerScrollLine(undefined)
        }}
        onContinue={(id, name) => {
          setResumeFrom(null)
          // Leave viewer mounted — modal back-stack returns here when
          // the resume modal closes. ResumeChatModal z-2200 covers
          // TranscriptViewer z-2100 visually.
          setResumeMode('resume')
          setResumeSessionId(id)
          setResumeSessionName(name)
        }}
        onFork={(id, name) => {
          setResumeFrom(null)
          setResumeMode('fork')
          setResumeSessionId(id)
          setResumeSessionName(name)
        }}
        onAttachLive={(id, name) => attachToLive(id, name)}
      />
      <ResumeChatModal
        visible={!!resumeSessionId}
        sessionId={resumeSessionId}
        sessionName={resumeSessionName}
        resumeFrom={resumeFrom}
        mode={resumeMode}
        onClose={() => {
          setResumeSessionId(null)
          setResumeSessionName('')
          setResumeFrom(null)
          setResumeMode('resume')
        }}
      />
    </>
  )
}

export default Header
