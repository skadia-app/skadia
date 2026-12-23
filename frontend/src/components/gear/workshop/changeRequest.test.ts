import { expect, it } from 'vitest'
import { createWorkshopRequest } from './changeRequest'

it('numbers the changes of a batch from one in list order', () => {
  const target = { kind: 'part' as const, id: 'chain' }
  const at = '2026-05-01T08:00:00Z'
  const request = createWorkshopRequest('7', [
    { kind: 'cancel', target, at, supersedes: 'first', data: {} },
    { kind: 'status', target, at, data: { state: 'stored' } },
  ])
  expect(request).toMatchObject({
    revision: '7',
    changes: [
      { kind: 'cancel', order: 1 },
      { kind: 'status', order: 2 },
    ],
  })
})
