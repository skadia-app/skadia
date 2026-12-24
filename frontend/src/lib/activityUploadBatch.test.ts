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
    expect(
      classifyUploadResponse({ activity: { id: 'act-1' }, warnings: ['time_overlap'], overlap_activity_id: 'act-0' }),
    ).toEqual({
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

  it.each(['enriched', 'replaced'])('maps an enriched or replaced existing activity (%s) to updated', status => {
    expect(classifyUploadResponse({ status, activity_id: 'act-2' })).toEqual({
      state: 'updated',
      activityId: 'act-2',
    })
  })

  it.each([
    ['duplicate', 'duplicate'],
    ['enriched', 'updated'],
  ])('tells that an edited activity (%s) kept its recording', (status, state) => {
    expect(classifyUploadResponse({ status, activity_id: 'act-4', edits_kept: true })).toEqual({
      state,
      activityId: 'act-4',
      editsKept: true,
    })
  })

  it('maps a monitoring FIT file without activity to processed', () => {
    expect(classifyUploadResponse({ status: 'completed', data_type: 'non_activity', fit_type: 32 })).toEqual({
      state: 'processed',
    })
  })

  it.each([
    ['duplicate', 'duplicate'],
    ['disabled', 'processed'],
  ])('maps a FIT file skipped as %s to %s', (skip_reason, state) => {
    expect(
      classifyUploadResponse({ status: 'completed', data_type: 'non_activity', fit_type: 34, skip_reason }),
    ).toEqual({ state })
  })

  it('maps a duplicate response to duplicate and keeps the existing activity id', () => {
    expect(classifyUploadResponse({ status: 'duplicate', activity_id: 'act-3' })).toEqual({
      state: 'duplicate',
      activityId: 'act-3',
    })
  })
})

describe('classifyUploadError', () => {
  it.each([
    'unsupported format',
    'unsupported or unreadable file: unsupported format: notes.fit',
    'unsupported or unreadable file: unsupported format after decompression: notes.fit.gz',
  ])('maps an unsupported format rejection (400) to unsupported', detail => {
    expect(classifyUploadError(problem(400, detail))).toEqual({ state: 'unsupported' })
  })

  it('keeps actionable reasons and discards free-form failure details', () => {
    expect(classifyUploadError(problem(422, 'missing track data'))).toEqual({
      state: 'failed',
      error: 'missing track data',
    })
    expect(
      classifyUploadError(problem(400, 'unsupported or unreadable file: decompress .gz: private response')),
    ).toEqual({ state: 'failed', httpStatus: 400 })
    expect(classifyUploadError(problem(413, 'file too large'))).toEqual({ state: 'failed', error: 'file too large' })
  })

  it('does not surface non-JSON bodies such as proxy error pages, only the status', () => {
    const html = '<html><body><h1>502 Bad Gateway</h1></body></html>'
    expect(classifyUploadError(new ApiError(502, html))).toEqual({ state: 'failed', httpStatus: 502 })
    expect(classifyUploadError(new ApiError(413, ''))).toEqual({ state: 'failed', error: 'file too large' })
  })

  it.each([
    ['storage_quota_exceeded', 'storage quota exceeded'],
    ['activity_photo_limit_reached', 'activity photo limit exceeded'],
  ])('prefers the registered problem code %s to arbitrary detail', (code, error) => {
    expect(classifyUploadError(new ApiError(409, 'private body', { code, detail: 'private detail' }))).toEqual({
      state: 'failed',
      error,
    })
  })

  it('reports a JSON error without a usable reason by status', () => {
    expect(classifyUploadError(new ApiError(500, '{"foo":1}', { foo: 1 }))).toEqual({
      state: 'failed',
      httpStatus: 500,
    })
  })

  it('categorizes a network error without its message', () => {
    expect(classifyUploadError(new TypeError('Failed to fetch'))).toEqual({ state: 'failed', error: 'network error' })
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
      entry('updated'),
      entry('processed'),
      entry('duplicate'),
      entry('unsupported'),
      entry('failed'),
      entry('cancelled'),
    ])
    expect(summary).toEqual({
      total: 8,
      settled: 8,
      imported: 2,
      updated: 1,
      processed: 1,
      duplicate: 1,
      unsupported: 1,
      failed: 1,
      cancelled: 1,
      finished: true,
    })
  })

  it('does not treat an empty batch as finished', () => {
    expect(summarizeBatch([]).finished).toBe(false)
  })
})
