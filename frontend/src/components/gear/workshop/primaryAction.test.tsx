import { render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { CareForm, PrimaryAction } from './controls'

// Every form of the workshop, the merge dialogs and the form for new equipment.
const sources = {
  ...import.meta.glob<string>(['./**/*.tsx', '../merge/*.tsx', '!./**/*.test.tsx'], {
    query: '?raw',
    import: 'default',
    eager: true,
  }),
  ...import.meta.glob<string>('../../GearForm.tsx', { query: '?raw', import: 'default', eager: true }),
}

/** The opening tags of native buttons; a `>` inside braces, as in an arrow function, does not end the tag. */
function buttonTags(source: string) {
  const tags: string[] = []
  for (let start = source.indexOf('<button'); start >= 0; start = source.indexOf('<button', start + 1)) {
    let end = start
    for (let depth = 0; end < source.length; end++) {
      if (source[end] === '{') depth++
      else if (source[end] === '}') depth--
      else if (source[end] === '>' && depth === 0) break
    }
    tags.push(source.slice(start, end + 1))
  }
  return tags
}
const goesOn = (tag: string) => /type="submit"|primaryClass|destructiveClass|bg-accent-DEFAULT[^/]/.test(tag)

describe('buttons that go on', () => {
  it('are switched off in one place only, which names the reason', () => {
    expect(Object.keys(sources).length).toBeGreaterThan(100)
    const silent = Object.entries(sources).flatMap(([file, source]) =>
      file === './controls.tsx'
        ? []
        : buttonTags(source)
            .filter(tag => goesOn(tag) && tag.includes('disabled='))
            .map(() => file),
    )
    expect(silent).toEqual([])
  })

  it('name what is missing as long as they are off', () => {
    const submit = vi.fn(event => event.preventDefault())
    const form = (problem?: string) => (
      <CareForm onSubmit={submit} onClose={() => {}} problem={problem}>
        <p>Fields</p>
      </CareForm>
    )
    const { rerender } = render(form('Choose a type.'))
    const button = () => screen.getByRole('button', { name: 'Änderungen prüfen' })
    expect(button()).toBeDisabled()
    expect(button()).toHaveAccessibleDescription('Choose a type.')
    expect(screen.getByRole('status')).toHaveTextContent('Choose a type.')

    rerender(form())
    expect(button()).toBeEnabled()
    expect(button()).not.toHaveAccessibleDescription()
    button().click()
    expect(submit).toHaveBeenCalledOnce()
  })

  it('show that they are at work instead of their label', () => {
    render(<PrimaryAction problem={undefined} label="Save" busy="Saving…" />)
    expect(screen.getByRole('button', { name: 'Saving…' })).toBeDisabled()
  })
})
