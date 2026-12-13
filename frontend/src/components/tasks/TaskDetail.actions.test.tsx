// @vitest-environment jsdom
import { describe, it, expect, vi, afterEach } from 'vitest'
import { render, screen, fireEvent, waitFor, cleanup } from '@testing-library/react'
import type { Task } from '../../types/task'
import { ScheduleSection } from './TaskDetail'
import { tasksAPI } from '../../api/tasks'

vi.mock('../../api/tasks', () => ({
  tasksAPI: { runNow: vi.fn(), cancel: vi.fn(), update: vi.fn() },
}))

const task = { id: 't1', title: 'T', status: 'todo' } as unknown as Task

describe('ScheduleSection run-now error handling', () => {
  afterEach(() => {
    cleanup()
    vi.clearAllMocks()
  })

  it('surfaces an error and clears the spinner when runNow fails', async () => {
    vi.mocked(tasksAPI.runNow).mockRejectedValue(new Error('backend 500'))
    const setRunningNow = vi.fn()

    render(
      <ScheduleSection
        task={task}
        update={vi.fn().mockResolvedValue(undefined)}
        runningNow={false}
        setRunningNow={setRunningNow}
      />
    )

    fireEvent.click(screen.getByText('Run now'))

    // The old handler swallowed the error (catch {}) and cleared the spinner
    // on a blind 2s timer regardless of outcome. Now a failure must be shown
    // and the spinner cleared because the call failed, not on a timer.
    await waitFor(() => {
      expect(screen.getByTestId('task-action-error')).toBeTruthy()
    })
    expect(setRunningNow).toHaveBeenCalledWith(false)
  })
})
