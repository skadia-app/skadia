import { readFileSync } from 'node:fs'
import { describe, expect, it } from 'vitest'
import { ApiError } from '@/api/client'
import { MAX_WORKSHOP_CHANGES, WORKSHOP_PAGE_LIMIT, workshopWriteProblem } from './workshopGuard'

const part = '0b9c7a4e-1f2d-4c3b-9a8e-7d6c5b4a3f21'
const gear = '5e4d3c2b-1a09-48f7-a6e5-d4c3b2a19087'

function problem(status: number, body: Record<string, unknown>) {
  return new ApiError(status, JSON.stringify(body), body)
}

describe('workshopWriteProblem', () => {
  it('recognises the problem code of a guarded legacy write', () => {
    const body = {
      type: 'https://skadia.io/errors/workshop_preview_required',
      status: 409,
      code: 'workshop_preview_required',
    }
    expect(workshopWriteProblem(problem(409, body))?.kind).toBe('previewRequired')
  })

  it('ignores other conflicts and errors', () => {
    for (const other of [
      new ApiError(409, '{}', { code: 'gear.name_ambiguous' }),
      new ApiError(422, '{}', { code: 'workshop_preview_required' }),
      new ApiError(409, 'workshop_preview_required'),
      new Error('workshop_preview_required'),
    ])
      expect(workshopWriteProblem(other)).toBeUndefined()
  })

  it('sends gear with several rotations to the workshop', () => {
    expect(workshopWriteProblem(problem(409, { error: 'workshop_rotation_position' }))).toEqual({
      kind: 'previewRequired',
      reason: 'rotation',
      issues: [],
    })
  })

  it('reads the reason and the part a refused write addressed', () => {
    expect(
      workshopWriteProblem(
        problem(409, {
          code: 'workshop_preview_required',
          reason: 'mount',
          instance: `/api/v1/gear/components/${part}`,
        }),
      ),
    ).toEqual({ kind: 'previewRequired', reason: 'mount', issues: [], target: { kind: 'part', id: part } })
    expect(
      workshopWriteProblem(
        problem(409, { code: 'workshop_preview_required', reason: 'history', instance: `/api/v1/gear/${gear}/status` }),
      ),
    ).toMatchObject({ target: { kind: 'gear', id: gear } })
  })

  it('prefers the item a blocking issue names over the address', () => {
    const issue = { key: 'k', code: 'overlap', severity: 'blocking', target: { kind: 'part', id: 'p-1' } }
    expect(
      workshopWriteProblem(
        problem(409, {
          code: 'workshop_preview_required',
          reason: 'review',
          issues: [issue, null, { nope: 1 }],
          instance: `/api/v1/gear/${gear}`,
        }),
      ),
    ).toEqual({ kind: 'previewRequired', reason: 'review', issues: [issue], target: issue.target })
  })

  it('maps the other workshop answers of problem and machine bodies', () => {
    expect(workshopWriteProblem(problem(409, { code: 'workshop_busy' }))).toEqual({ kind: 'busy' })
    expect(workshopWriteProblem(problem(409, { code: 'workshop_changed' }))).toEqual({ kind: 'changed' })
    expect(workshopWriteProblem(problem(409, { error: 'workshop_changed' }))).toEqual({ kind: 'changed' })
    expect(workshopWriteProblem(problem(422, { code: 'workshop_invalid' }))).toEqual({ kind: 'invalid', issues: [] })
    const details = { reason: 'history', issues: [{ code: 'overlap' }] }
    expect(workshopWriteProblem(problem(422, { error: 'workshop_invalid', details }))).toEqual({
      kind: 'invalid',
      ...details,
    })
    const entry = { gearId: 'bike', operationId: 'op-7', at: 'soon' }
    expect(
      workshopWriteProblem(problem(422, { error: 'workshop_invalid', details: { reason: 'history', ...entry } })),
    ).toMatchObject({ entry: { target: { kind: 'gear', id: 'bike' }, operationId: 'op-7', at: undefined } })
    const named = (names: unknown) => {
      const read = workshopWriteProblem(
        problem(422, { error: 'workshop_invalid', details: { reason: 'history', partId: 'chain', names } }),
      )
      return read?.kind === 'invalid' ? read.entry : undefined
    }
    expect(named({ chain: { name: 'Chain', number: 3 } })?.names).toEqual({ chain: { name: 'Chain', number: 3 } })
    for (const names of [undefined, null, 'chain', {}, { chain: null }, { chain: { name: 7 } }])
      expect(named(names)).toMatchObject({ target: { kind: 'part', id: 'chain' }, names: undefined })
    expect(workshopWriteProblem(problem(409, { error: 'workshop_busy', details: { running: 'import' } }))).toEqual({
      kind: 'busy',
      importing: true,
    })
    expect(workshopWriteProblem(problem(404, { error: 'workshop_not_found' }))).toEqual({ kind: 'notFound' })
    expect(workshopWriteProblem(problem(500, { code: 'workshop_busy' }))).toBeUndefined()
    expect(workshopWriteProblem(problem(409, { code: 'gear.name_ambiguous' }))).toBeUndefined()
  })
})

describe('workshop limits', () => {
  const source = (file: string) => readFileSync(`../services/api/internal/database/${file}`, 'utf8')

  it('match the limits the server enforces', () => {
    expect(source('workshop_write.go')).toContain(`const MaxWorkshopChanges = ${MAX_WORKSHOP_CHANGES}\n`)
    expect(source('workshop_view.go')).toContain(`q.Limit > ${WORKSHOP_PAGE_LIMIT} `)
  })
})
