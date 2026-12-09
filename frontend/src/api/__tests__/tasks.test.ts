import { beforeEach, describe, expect, it, vi } from 'vitest'

const { apiClientMock } = vi.hoisted(() => ({
  apiClientMock: vi.fn(),
}))

vi.mock('@/api/client', async () => {
  const actual = await vi.importActual<typeof import('@/api/client')>('@/api/client')
  return { ...actual, apiClient: apiClientMock }
})

import { ApiError } from '@/api/client'
import {
  adminTaskScheduleClient,
  cancelUserTaskRun,
  createUserTaskSchedule,
  deleteUserTaskSchedule,
  fetchTaskDbJobs,
  fetchTaskRuns,
  fetchTaskSchedules,
  fetchUserTaskRuns,
  fetchUserTaskSchedules,
  fetchUserTasks,
  previewUserTaskSchedule,
  runUserTaskScheduleNow,
  taskApiErrorDetails,
  updateUserTaskSchedule,
  userTaskErrorText,
  userTaskScheduleClient,
} from '@/api/tasks'

const SCHEDULE_ID = '00000000-0000-4000-8000-000000000001'
const RUN_ID = '00000000-0000-4000-8000-000000000002'

function apiError(status: number, json: Record<string, unknown>): ApiError {
  return new ApiError(status, JSON.stringify(json), json)
}

describe('user task API', () => {
  beforeEach(() => {
    apiClientMock.mockReset()
    apiClientMock.mockResolvedValue(null)
  })

  it('reads the tasks, schedules and runs of the signed-in user outside /admin', async () => {
    expect(await fetchUserTasks()).toEqual([])
    expect(apiClientMock).toHaveBeenLastCalledWith('/tasks')

    expect(await fetchUserTaskSchedules()).toEqual([])
    expect(apiClientMock).toHaveBeenLastCalledWith('/task-schedules')

    expect(await fetchUserTaskRuns({ schedule_id: SCHEDULE_ID, status: 'failed', before: 'c' })).toEqual([])
    expect(apiClientMock).toHaveBeenLastCalledWith(
      `/task-runs?schedule_id=${SCHEDULE_ID}&status=failed&limit=50&before=c`,
    )
  })

  it('writes schedules through the user routes', async () => {
    const timing = { kind: 'calendar' as const, frequency: 'monthly' as const, day: 1, time: '03:00' }
    await createUserTaskSchedule({ task_key: 'activities.recompute', params: { sport_types: ['cycling'] }, timing })
    expect(apiClientMock).toHaveBeenLastCalledWith('/task-schedules', {
      method: 'POST',
      body: { task_key: 'activities.recompute', params: { sport_types: ['cycling'] }, timing },
    })

    await updateUserTaskSchedule(SCHEDULE_ID, { enabled: false })
    expect(apiClientMock).toHaveBeenLastCalledWith(`/task-schedules/${SCHEDULE_ID}`, {
      method: 'PATCH',
      body: { enabled: false },
    })

    await deleteUserTaskSchedule(SCHEDULE_ID)
    expect(apiClientMock).toHaveBeenLastCalledWith(`/task-schedules/${SCHEDULE_ID}`, { method: 'DELETE' })

    await runUserTaskScheduleNow(SCHEDULE_ID)
    expect(apiClientMock).toHaveBeenLastCalledWith(`/task-schedules/${SCHEDULE_ID}/run-now`, { method: 'POST' })

    await previewUserTaskSchedule(timing)
    expect(apiClientMock).toHaveBeenLastCalledWith('/task-schedules/preview', { method: 'POST', body: { timing } })

    await cancelUserTaskRun(RUN_ID)
    expect(apiClientMock).toHaveBeenLastCalledWith(`/task-runs/${RUN_ID}/cancel`, { method: 'POST' })
  })

  it('switches an event schedule on with the generic timing', async () => {
    await createUserTaskSchedule({
      task_key: 'activities.recompute',
      params: {},
      timing: { kind: 'event', event_key: 'geodata.changed' },
    })
    expect(apiClientMock).toHaveBeenLastCalledWith('/task-schedules', {
      method: 'POST',
      body: { task_key: 'activities.recompute', params: {}, timing: { kind: 'event', event_key: 'geodata.changed' } },
    })
  })

  it('gives the editor one client per API', async () => {
    const timing = { kind: 'once' as const, run_at: '2026-12-20T03:00:00Z' }
    await userTaskScheduleClient.preview(timing)
    expect(apiClientMock).toHaveBeenLastCalledWith('/task-schedules/preview', { method: 'POST', body: { timing } })
    await adminTaskScheduleClient.preview(timing)
    expect(apiClientMock).toHaveBeenLastCalledWith('/admin/task-schedules/preview', {
      method: 'POST',
      body: { timing },
    })
    await userTaskScheduleClient.update(SCHEDULE_ID, { label: 'x' })
    expect(apiClientMock).toHaveBeenLastCalledWith(`/task-schedules/${SCHEDULE_ID}`, {
      method: 'PATCH',
      body: { label: 'x' },
    })
  })
})

describe('admin task API', () => {
  beforeEach(() => {
    apiClientMock.mockReset()
    apiClientMock.mockResolvedValue(null)
  })

  it('filters the history by scope', async () => {
    await fetchTaskRuns({ scope: 'user' })
    expect(apiClientMock).toHaveBeenLastCalledWith('/admin/task-runs?scope=user&limit=50')
    await fetchTaskRuns({ scope: 'system', include_hidden: false })
    expect(apiClientMock).toHaveBeenLastCalledWith('/admin/task-runs?scope=system&include_hidden=false&limit=50')
  })

  it('lists users schedules by scope', async () => {
    expect(await fetchTaskSchedules('user')).toEqual([])
    expect(apiClientMock).toHaveBeenLastCalledWith('/admin/task-schedules?scope=user')
  })

  it('reads the database jobs, empty without any', async () => {
    expect(await fetchTaskDbJobs()).toEqual([])
    expect(apiClientMock).toHaveBeenLastCalledWith('/admin/task-db-jobs')
  })
})

describe('user task errors', () => {
  it('reads the details of a machine error, else the body', () => {
    expect(taskApiErrorDetails(apiError(409, { error: 'schedule_limit', details: { limit: 10 } }))).toEqual({
      limit: 10,
    })
    expect(taskApiErrorDetails(apiError(409, { error: 'schedule_limit', limit: 10 })).limit).toBe(10)
    expect(taskApiErrorDetails(new Error('boom'))).toEqual({})
  })

  it('maps the limit errors to their text and plural count', () => {
    expect(userTaskErrorText(apiError(409, { error: 'schedule_limit', details: { limit: 10 } }))).toEqual({
      key: 'workshopTasks.errors.schedule_limit',
      params: { count: 10 },
    })
    expect(
      userTaskErrorText(apiError(422, { error: 'interval_below_minimum', details: { min_interval_s: 604800 } })),
    ).toEqual({ key: 'workshopTasks.errors.interval_below_minimum', params: { count: 7 } })
    expect(
      userTaskErrorText(
        apiError(422, { error: 'once_too_close', details: { min_gap_s: 151200, conflict: 'last_run' } }),
      ),
    ).toEqual({ key: 'workshopTasks.errors.once_too_close', params: { count: 42 } })
    expect(userTaskErrorText(apiError(429, { error: 'rate_limited' }))).toEqual({
      key: 'workshopTasks.errors.rate_limited',
      params: {},
    })
    expect(userTaskErrorText(apiError(409, { error: 'event_schedule_exists' }))?.key).toBe(
      'workshopTasks.errors.event_schedule_exists',
    )
  })

  it('leaves the count out when the server sends none', () => {
    expect(userTaskErrorText(apiError(409, { error: 'schedule_limit' }))).toEqual({
      key: 'workshopTasks.errors.schedule_limit',
      params: {},
    })
  })

  it('returns null for errors with a generic text', () => {
    expect(userTaskErrorText(apiError(404, { error: 'not_found' }))).toBeNull()
    expect(userTaskErrorText(new Error('network'))).toBeNull()
  })
})
