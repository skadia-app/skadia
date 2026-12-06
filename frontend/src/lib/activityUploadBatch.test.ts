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

  it.each(['enriched', 'replaced'])('maps an enriched or replaced existing activity (%s) to updated', status => {
    expect(classifyUploadResponse({ status, activity_id: 'act-2' })).toEqual({
      state: 'updated',
      activityId: 'act-2',
    })
  })

  it('maps a monitoring FIT file without activity to processed', () => {
    expect(classifyUploadResponse({ status: 'completed', data_type: 'non_activity', fit_type: 32 })).toEqual({
      state: 'processed',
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
  it.each([
    'unsupported or unreadable file: unsupported format: notes.fit',
    'unsupported or unreadable file: unsupported format after decompression: notes.fit.gz',
  ])('maps an unsupported format rejection (400) to unsupported', detail => {
    expect(classifyUploadError(problem(400, detail))).toEqual({ state: 'unsupported' })
  })

  it('treats a corrupt gzip file under the same 400 prefix as a failure with its reason', () => {
    const detail = 'unsupported or unreadable file: decompress .gz: gzip: invalid header'
    expect(classifyUploadError(problem(400, detail))).toEqual({ state: 'failed', error: detail })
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

  it('does not surface non-JSON bodies such as proxy error pages, only the status', () => {
    const html = '<html><body><h1>502 Bad Gateway</h1></body></html>'
    expect(classifyUploadError(new ApiError(502, html))).toEqual({ state: 'failed', httpStatus: 502 })
    expect(classifyUploadError(new ApiError(413, ''))).toEqual({ state: 'failed', httpStatus: 413 })
  })

  it('reports a JSON error without a usable reason by status', () => {
    expect(classifyUploadError(new ApiError(500, '{"foo":1}', { foo: 1 }))).toEqual({
      state: 'failed',
      httpStatus: 500,
    })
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
      entry('updated'),
      entry('processed'),
      entry('duplicate'),
      entry('unsupported'),
      entry('failed'),
    ])
    expect(summary).toEqual({
      total: 7,
      settled: 7,
      imported: 2,
      updated: 1,
      processed: 1,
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
