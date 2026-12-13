import { createContext, useContext, useState, useEffect, useMemo, useCallback } from 'react'
import type { ReactNode } from 'react'
import type { Note } from '../types/note'
import type { FolderNode } from '../types/folder'
import { notesAPI } from '../api/notes'
import { foldersAPI } from '../api/folders'
import { useSyncWebSocket } from '../hooks/useSyncWebSocket'

// Helper function to flatten folder tree into array
function flattenFolderTree(node: FolderNode): FolderNode[] {
  const result: FolderNode[] = []

  function traverse(n: FolderNode) {
    if (n.path) { // Skip root node
      result.push(n)
    }
    if (n.children) {
      n.children.forEach(traverse)
    }
  }

  traverse(node)
  return result
}

interface NotesContextValue {
  notes: Note[]
  currentNote: Note | null
  folderTree: FolderNode
  folders: FolderNode[] // Flattened array for legacy components
  loading: boolean
  error: string | null

  // Notes operations
  fetchNotes: () => Promise<void>
  createNote: (title: string, folder?: string, content?: string) => Promise<Note>
  updateNote: (id: string, content?: string, tags?: string[]) => Promise<void>
  deleteNote: (id: string) => Promise<void>
  setCurrentNote: (note: Note | null) => void

  // Folders operations
  fetchFolders: () => Promise<void>
  createFolder: (path: string) => Promise<void>
  deleteFolder: (path: string) => Promise<void>
}

const NotesContext = createContext<NotesContextValue | undefined>(undefined)

export function NotesProvider({ children }: { children: ReactNode }) {
  const [notes, setNotes] = useState<Note[]>([])
  const [currentNote, setCurrentNote] = useState<Note | null>(null)
  const [folderTree, setFolderTree] = useState<FolderNode>({ name: '', path: '', children: [] })
  const [loading, setLoading] = useState(false)
  const [error, setError] = useState<string | null>(null)

  // Flatten folder tree for legacy components
  const folders = useMemo(() => flattenFolderTree(folderTree), [folderTree])

  // Fetch notes on mount
  useEffect(() => {
    fetchNotes()
    fetchFolders()
  }, [])

  const fetchNotes = async () => {
    try {
      setLoading(true)
      setError(null)
      const data = await notesAPI.listNotes()
      setNotes(data)
    } catch (err) {
      // Surface the failure; do NOT substitute fabricated notes. Showing mock
      // data made a backend outage look like real content, and editing a mock
      // fired PUT /api/notes/<fake-id> against a row that does not exist. Leave
      // whatever was loaded before untouched so a transient re-fetch error does
      // not wipe the list.
      setError('Failed to fetch notes')
      console.error('Error fetching notes:', err)
    } finally {
      setLoading(false)
    }
  }

  const fetchFolders = async () => {
    try {
      const data = await foldersAPI.getFolders()
      setFolderTree(data)
    } catch (err) {
      // Same reasoning as fetchNotes: never replace the tree with mock folders.
      setError('Failed to fetch folders')
      console.error('Error fetching folders:', err)
    }
  }

  const createNote = async (
    title: string,
    folder?: string,
    content?: string
  ): Promise<Note> => {
    try {
      setError(null)
      const newNote = await notesAPI.createNote({
        title,
        folder,
        content,
      })
      setNotes((prev) => {
        const list = prev || []
        return list.some(n => n.id === newNote.id) ? list : [...list, newNote]
      })

      // Refresh folders list if folder was specified (backend auto-creates it)
      if (folder) {
        await fetchFolders()
      }

      return newNote
    } catch (err) {
      setError('Failed to create note')
      console.error('Error creating note:', err)
      throw err
    }
  }

  const updateNote = async (id: string, content?: string, tags?: string[]) => {
    try {
      setError(null)
      const updateData: { content?: string; tags?: string[] } = {}
      if (content !== undefined) updateData.content = content
      if (tags !== undefined) updateData.tags = tags

      const updated = await notesAPI.updateNote(id, updateData)

      setNotes((prev) =>
        (prev || []).map((note) => (note.id === id ? updated : note))
      )

      setCurrentNote(prev => prev?.id === id ? updated : prev)
    } catch (err) {
      setError('Failed to update note')
      console.error('Error updating note:', err)
      throw err
    }
  }

  const deleteNote = async (id: string) => {
    try {
      setError(null)
      await notesAPI.deleteNote(id)
      setNotes((prev) => (prev || []).filter((note) => note.id !== id))

      setCurrentNote(prev => prev?.id === id ? null : prev)
    } catch (err) {
      setError('Failed to delete note')
      console.error('Error deleting note:', err)
      throw err
    }
  }

  const createFolder = async (path: string) => {
    try {
      setError(null)
      await foldersAPI.createFolder({ path })
      await fetchFolders()
    } catch (err) {
      setError('Failed to create folder')
      console.error('Error creating folder:', err)
      throw err
    }
  }

  const deleteFolder = async (path: string) => {
    try {
      setError(null)
      await foldersAPI.deleteFolder(path)
      await fetchFolders()
    } catch (err) {
      setError('Failed to delete folder')
      console.error('Error deleting folder:', err)
      throw err
    }
  }

  // WebSocket event handlers for real-time sync
  const handleNoteCreated = useCallback((note: Note) => {
    console.log('[Sync] Note created:', note.id)
    setNotes((prev) => {
      // Avoid duplicates
      if (prev.some(n => n.id === note.id)) {
        return prev
      }
      return [...prev, note]
    })
  }, [])

  const handleNoteUpdated = useCallback((note: Note) => {
    console.log('[Sync] Note updated:', note.id)
    setNotes((prev) => prev.map((n) => (n.id === note.id ? note : n)))
    setCurrentNote(prev => prev?.id === note.id ? note : prev)
  }, [])

  const handleNoteDeleted = useCallback((noteId: string) => {
    console.log('[Sync] Note deleted:', noteId)
    setNotes((prev) => prev.filter((n) => n.id !== noteId))
    setCurrentNote(prev => prev?.id === noteId ? null : prev)
  }, [])

  const handleFolderCreated = useCallback(() => {
    console.log('[Sync] Folder created, refreshing folders')
    fetchFolders()
  }, [])

  const handleFolderDeleted = useCallback(() => {
    console.log('[Sync] Folder deleted, refreshing folders and notes')
    fetchFolders()
    fetchNotes()
  }, [])

  // Subscribe to WebSocket events
  useSyncWebSocket({
    onNoteCreated: handleNoteCreated,
    onNoteUpdated: handleNoteUpdated,
    onNoteDeleted: handleNoteDeleted,
    onFolderCreated: handleFolderCreated,
    onFolderDeleted: handleFolderDeleted,
  })

  const value: NotesContextValue = {
    notes,
    currentNote,
    folderTree,
    folders,
    loading,
    error,
    fetchNotes,
    createNote,
    updateNote,
    deleteNote,
    setCurrentNote,
    fetchFolders,
    createFolder,
    deleteFolder,
  }

  return <NotesContext.Provider value={value}>{children}</NotesContext.Provider>
}

export function useNotes() {
  const context = useContext(NotesContext)
  if (context === undefined) {
    throw new Error('useNotes must be used within NotesProvider')
  }
  return context
}

