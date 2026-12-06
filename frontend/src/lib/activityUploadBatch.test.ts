import { describe, expect, it } from 'vitest'
import { ApiError } from '@/api/client'
import {
  classifyUploadError,
  classifyUploadResponse,
  summarizeBatch,
  type UploadBatchEntry,
} from './activityUploadBatch'

function problem(status: number, detail: string): ApiError {
  const body = { type: 'about:blank', title: 'Error', status, detail }
  return new ApiError(status, JSON.stringify(body), body)
}

describe('classifyUploadResponse', () => {
  it('maps a newly created activity (UploadResponse) to imported', () => {
    expect(classifyUploadResponse({ activity: { id: 'act-1' }, warnings: ['time_overlap:act-0'] })).toEqual({
      state: 'imported',
      activityId: 'act-1',
    })
  })

  it('maps a multisport upload that returns the parent activity to imported', () => {
    expect(classifyUploadResponse({ id: 'parent-1', sport_type: 'multisport' })).toEqual({
      state: 'imported',
      activityId: 'parent-1',
    })
    expect(classifyUploadResponse({ parent_id: 'parent-2' })).toEqual({ state: 'imported', activityId: 'parent-2' })
  })

  it.each(['enriched', 'replaced'])('maps an updated existing activity (%s) to imported', status => {
    expect(classifyUploadResponse({ status, activity_id: 'act-2' })).toEqual({
      state: 'imported',
      activityId: 'act-2',
    })
  })

  it('maps a monitoring FIT file without activity to imported', () => {
    expect(classifyUploadResponse({ status: 'completed', data_type: 'non_activity', fit_type: 32 })).toEqual({
      state: 'imported',
      activityId: undefined,
    })
  })

  it('maps a duplicate response to duplicate and keeps the existing activity id', () => {
    expect(classifyUploadResponse({ status: 'duplicate', activity_id: 'act-3' })).toEqual({
      state: 'duplicate',
      activityId: 'act-3',
    })
  })
})

describe('classifyUploadError', () => {
  it('maps the unsupported-file rejection (400) to unsupported', () => {
    const err = problem(400, 'unsupported or unreadable file: unknown format')
    expect(classifyUploadError(err)).toEqual({ state: 'unsupported' })
  })

  it('keeps the server reason for parse failures (422)', () => {
    const err = problem(422, 'failed to parse FIT file: bad header')
    expect(classifyUploadError(err)).toEqual({ state: 'failed', error: 'failed to parse FIT file: bad header' })
  })

  it('keeps the server reason for other 400 responses', () => {
    const err = problem(400, "missing 'file' field")
    expect(classifyUploadError(err)).toEqual({ state: 'failed', error: "missing 'file' field" })
  })

  it('keeps the server reason for oversized files (413)', () => {
    const err = problem(413, 'file exceeds maximum upload size')
    expect(classifyUploadError(err)).toEqual({ state: 'failed', error: 'file exceeds maximum upload size' })
  })

  it('falls back to the raw body when the server sent no problem document', () => {
    expect(classifyUploadError(new ApiError(502, 'Bad Gateway'))).toEqual({ state: 'failed', error: 'Bad Gateway' })
  })

  it('reports network failures by message', () => {
    expect(classifyUploadError(new TypeError('Failed to fetch'))).toEqual({ state: 'failed', error: 'Failed to fetch' })
  })
})

describe('summarizeBatch', () => {
  const entry = (state: UploadBatchEntry['state']): UploadBatchEntry => ({ filename: `${state}.fit`, state })

  it('counts only entries in a final state as settled', () => {
    const summary = summarizeBatch([entry('imported'), entry('processing'), entry('waiting')])
    expect(summary).toMatchObject({ total: 3, settled: 1, imported: 1, finished: false })
  })

  it('tallies every outcome and reports the batch as finished', () => {
    const summary = summarizeBatch([
      entry('imported'),
      entry('imported'),
      entry('duplicate'),
      entry('unsupported'),
      entry('failed'),
    ])
    expect(summary).toEqual({
      total: 5,
      settled: 5,
      imported: 2,
      duplicate: 1,
      unsupported: 1,
      failed: 1,
      finished: true,
    })
  })

  it('does not treat an empty batch as finished', () => {
    expect(summarizeBatch([]).finished).toBe(false)
  })
})
