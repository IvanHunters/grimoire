// @vitest-environment jsdom
import { describe, it, expect, vi, beforeEach, afterEach } from 'vitest'
import { render, screen, waitFor, cleanup } from '@testing-library/react'
import { NotesProvider, useNotes } from './NotesContext'
import { notesAPI } from '../api/notes'
import { foldersAPI } from '../api/folders'

vi.mock('../api/notes', () => ({ notesAPI: { listNotes: vi.fn() } }))
vi.mock('../api/folders', () => ({ foldersAPI: { getFolders: vi.fn() } }))
vi.mock('../hooks/useSyncWebSocket', () => ({ useSyncWebSocket: () => {} }))

function Probe() {
  const { notes, folders, error } = useNotes()
  return (
    <div>
      <span data-testid="count">{notes.length}</span>
      <span data-testid="folders">{folders.length}</span>
      <span data-testid="error">{error ?? ''}</span>
    </div>
  )
}

describe('NotesProvider error handling', () => {
  beforeEach(() => {
    vi.clearAllMocks()
  })

  afterEach(() => {
    cleanup()
  })

  it('surfaces the error and does NOT substitute mock data when the API fails', async () => {
    vi.mocked(notesAPI.listNotes).mockRejectedValue(new Error('backend down'))
    vi.mocked(foldersAPI.getFolders).mockRejectedValue(new Error('backend down'))

    render(
      <NotesProvider>
        <Probe />
      </NotesProvider>
    )

    await waitFor(() => {
      expect(screen.getByTestId('error').textContent).not.toBe('')
    })
    // The bug substituted fabricated notes/folders ("1".."4") so a backend
    // outage looked like real data. On failure the lists must stay empty.
    // (The exact error string races between the two concurrent fetches; the
    // regression is the mock substitution, so assert the lists, not the text.)
    expect(screen.getByTestId('count').textContent).toBe('0')
    expect(screen.getByTestId('folders').textContent).toBe('0')
  })

  it('shows the fetched notes on success', async () => {
    vi.mocked(notesAPI.listNotes).mockResolvedValue([
      { id: 'a', path: 'a.md', title: 'A', folder: '', content: '', created_at: '', updated_at: '' },
    ] as never)
    vi.mocked(foldersAPI.getFolders).mockResolvedValue({ name: '', path: '', children: [] } as never)

    render(
      <NotesProvider>
        <Probe />
      </NotesProvider>
    )

    await waitFor(() => {
      expect(screen.getByTestId('count').textContent).toBe('1')
    })
    expect(screen.getByTestId('error').textContent).toBe('')
  })
})
