import { render, screen } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import '@testing-library/jest-dom'
import { i18n } from '@/i18n/i18n'
import { makeFakeSuggestion } from '@/test-utils/routeFixtures'
import RouteComparisonPanel from '../RouteComparisonPanel'

vi.mock('@/providers/UserProvider', () => ({ useUser: () => ({ locale: 'en', units: 'metric' }) }))

const DISTANCE = 'Distance target not reachable'
const ASCENT = 'Ascent target not reachable'
const PARTIAL = 'Search area limited'

type Targets = { distance: boolean; ascent: boolean }

function show(targets: Targets[], partialSearch = false) {
  render(
    <RouteComparisonPanel
      suggestions={targets.map(({ distance, ascent }) =>
        makeFakeSuggestion({ distance_target_achieved: distance, ascent_target_achieved: ascent }),
      )}
      partialSearch={partialSearch}
      hoveredIndex={null}
      onHover={() => {}}
      onSelect={() => {}}
      onCancel={() => {}}
    />,
  )
}

describe('RouteComparisonPanel notices', () => {
  beforeEach(async () => {
    await i18n.changeLanguage('en')
  })

  it.each<[string, Targets[], string[]]>([
    ['all loops reach the targets', [{ distance: true, ascent: true }], []],
    [
      'one loop reaches each target',
      [
        { distance: false, ascent: true },
        { distance: true, ascent: false },
      ],
      [],
    ],
    [
      'no loop reaches the distance',
      [
        { distance: false, ascent: true },
        { distance: false, ascent: true },
      ],
      [DISTANCE],
    ],
    [
      'no loop reaches the ascent',
      [
        { distance: true, ascent: false },
        { distance: true, ascent: false },
      ],
      [ASCENT],
    ],
    ['no loop reaches either', [{ distance: false, ascent: false }], [ASCENT, DISTANCE]],
  ])('%s', (_, targets, expected) => {
    show(targets)
    const notes = screen.queryByRole('alert')?.textContent ?? ''
    expect([ASCENT, DISTANCE].filter(title => notes.includes(title))).toEqual(expected)
    expect(screen.queryByText(PARTIAL)).not.toBeInTheDocument()
  })

  it('says that the search was limited, not as a warning', () => {
    show([{ distance: true, ascent: true }], true)
    expect(screen.getByRole('status')).toHaveTextContent(PARTIAL)
    expect(screen.queryByRole('alert')).not.toBeInTheDocument()
  })

  it('says everything in one note', () => {
    show([{ distance: false, ascent: false }], true)
    const note = screen.getByRole('alert')
    for (const title of [ASCENT, DISTANCE, PARTIAL]) expect(note).toHaveTextContent(title)
    expect(screen.queryByRole('status')).not.toBeInTheDocument()
  })
})
