import { afterEach, describe, expect, it } from 'vitest'
import { resetAuthSession } from '@/lib/authSession'
import { makeFakeRoute } from '@/test-utils/routeFixtures'
import {
  clearGpxHandoff,
  consumeGpxPlannerHandoff,
  consumeGpxReturnSelection,
  peekGpxPlannerHandoff,
  stageGpxPlannerHandoff,
  stageGpxReturnSelection,
  syncGpxHandoffLocation,
} from './handoff'
import { initialSelection } from './selection'

const selection = () =>
  initialSelection({
    metadataName: 'Tour',
    lines: [],
    waypoints: [],
    notices: [],
  })

afterEach(() => {
  clearGpxHandoff()
  resetAuthSession()
})

describe('ephemeral GPX planner handoff', () => {
  it('consumes a staged handoff strictly once for the same account and auth session', () => {
    const draft = makeFakeRoute({ id: '', name: 'Ridge' })
    const sel = selection()
    const id = stageGpxPlannerHandoff({ userId: 'u1', draft, selection: sel })
    expect(id).not.toBeNull()
    expect(peekGpxPlannerHandoff('u1')?.draft).toBe(draft)

    const consumed = consumeGpxPlannerHandoff(id!, 'u1')
    expect(consumed?.draft).toBe(draft)
    expect(consumed?.selection).toBe(sel)

    // One-time consumption: second read returns null.
    expect(peekGpxPlannerHandoff('u1')).toBeNull()
    expect(consumeGpxPlannerHandoff(id!, 'u1')).toBeNull()
  })

  it('rejects and clears a handoff on account switch or session reset even for the same user id', () => {
    const id = stageGpxPlannerHandoff({ userId: 'u1', draft: makeFakeRoute({ id: '' }), selection: selection() })
    expect(peekGpxPlannerHandoff('u2')).toBeNull()
    expect(consumeGpxPlannerHandoff(id!, 'u1')).toBeNull()

    const id2 = stageGpxPlannerHandoff({ userId: 'u1', draft: makeFakeRoute({ id: '' }), selection: selection() })
    resetAuthSession()
    expect(peekGpxPlannerHandoff('u1')).toBeNull()
    expect(consumeGpxPlannerHandoff(id2!, 'u1')).toBeNull()
  })

  it('clears staged handoff and return selection on pagehide and unrelated navigation', () => {
    stageGpxPlannerHandoff({ userId: 'u1', draft: makeFakeRoute({ id: '' }), selection: selection() })
    window.dispatchEvent(new PageTransitionEvent('pagehide'))
    expect(peekGpxPlannerHandoff('u1')).toBeNull()

    stageGpxPlannerHandoff({ userId: 'u1', draft: makeFakeRoute({ id: '' }), selection: selection() })
    syncGpxHandoffLocation('/routes')
    expect(peekGpxPlannerHandoff('u1')).not.toBeNull()
    syncGpxHandoffLocation('/dashboard')
    expect(peekGpxPlannerHandoff('u1')).toBeNull()

    // Leaving /map back to /routes after reaching /map clears unconsumed handoff.
    stageGpxPlannerHandoff({ userId: 'u1', draft: makeFakeRoute({ id: '' }), selection: selection() })
    syncGpxHandoffLocation('/map')
    expect(peekGpxPlannerHandoff('u1')).not.toBeNull()
    syncGpxHandoffLocation('/routes')
    expect(peekGpxPlannerHandoff('u1')).toBeNull()
  })

  it('preserves and consumes return selection once and clears it on session reset or unrelated route', () => {
    const sel = selection()
    stageGpxReturnSelection({ userId: 'u1', selection: sel, reason: 'unavailable' })
    syncGpxHandoffLocation('/routes')
    const returned = consumeGpxReturnSelection('u1')
    expect(returned).toMatchObject({ selection: sel, reason: 'unavailable' })
    expect(consumeGpxReturnSelection('u1')).toBeNull()

    stageGpxReturnSelection({ userId: 'u1', selection: sel, reason: 'failed' })
    syncGpxHandoffLocation('/activities')
    expect(consumeGpxReturnSelection('u1')).toBeNull()

    stageGpxReturnSelection({ userId: 'u1', selection: sel, reason: 'busy' })
    resetAuthSession()
    expect(consumeGpxReturnSelection('u1')).toBeNull()
  })
})
