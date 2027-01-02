import { StrictMode, useContext, useEffect, useState } from 'react'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { BrowserRouter, Route, Routes, useLocation, useNavigate, useParams } from 'react-router-dom'
import { afterEach, expect, it, vi } from 'vitest'
import { MapActivityRoutes, OpenTourActivity } from './MapActivityRoutes'

afterEach(() => {
  cleanup()
  history.replaceState(null, '', '/')
})

function setup() {
  const listening = vi.fn()
  function MapOwner() {
    const open = useContext(OpenTourActivity)!
    const [draft, setDraft] = useState(false)
    const navigate = useNavigate()
    useEffect(() => {
      window.addEventListener('keydown', listening)
      return () => window.removeEventListener('keydown', listening)
    }, [])
    return (
      <>
        <button onClick={() => setDraft(true)}>{draft ? 'Edited' : 'Fresh'}</button>
        <button onClick={() => open('one')}>Hit</button>
        <button onClick={() => navigate('/activities/one')}>Ordinary</button>
      </>
    )
  }
  function Detail() {
    const { id } = useParams()
    const navigate = useNavigate()
    const { search } = useLocation()
    return (
      <>
        <div>{id + search}</div>
        <button onClick={() => navigate('?tab=power', { replace: true })}>Tab</button>
        <button onClick={() => navigate('/activities/two', { replace: true })}>Recording</button>
        <button onClick={() => navigate('/activities/two')}>Other</button>
        <button onClick={() => navigate('/activities/one/edit')}>Editor</button>
        <button onClick={() => navigate('/map')}>New map</button>
      </>
    )
  }
  history.replaceState(null, '', '/map')
  render(
    <StrictMode>
      <BrowserRouter>
        <Routes>
          <Route element={<MapActivityRoutes />}>
            <Route path="map" element={<MapOwner />} />
            <Route path="activities/:id" element={<Detail />} />
          </Route>
          <Route path="activities/:id/edit" element={<div>Editing</div>} />
        </Routes>
      </BrowserRouter>
    </StrictMode>,
  )
  fireEvent.click(screen.getByText('Fresh'))
  return listening
}

it('keeps only an explicit visit across replacements and consumes it on browser Back', async () => {
  const listening = setup()
  fireEvent.click(screen.getByText('Hit'))
  await screen.findByText('one')
  expect(location.pathname).toBe('/activities/one')
  expect(history.state.usr).toBeNull()
  expect(screen.getByText('Edited')).not.toBeVisible()
  fireEvent.keyDown(window, { key: 'a' })
  expect(listening).not.toHaveBeenCalled()
  fireEvent.click(screen.getByText('Tab'))
  await screen.findByText('one?tab=power')
  fireEvent.click(screen.getByText('Recording'))
  await screen.findByText('two')
  await act(async () => {
    const returned = new Promise(resolve => window.addEventListener('popstate', resolve, { once: true }))
    history.back()
    await returned
  })
  expect(await screen.findByRole('button', { name: 'Edited' })).toBeVisible()
  expect(location.pathname).toBe('/map')
  fireEvent.keyDown(window, { key: 'b' })
  expect(listening).toHaveBeenCalledOnce()
  history.forward()
  await screen.findByText('two')
  expect(screen.queryByText('Edited')).toBeNull()
  history.back()
  expect(await screen.findByText('Fresh')).toBeVisible()
})

it.each([
  ['Other', 'two'],
  ['Editor', 'Editing'],
  ['New map', 'Fresh'],
])('discards the visit on %s', async (button, label) => {
  setup()
  fireEvent.click(screen.getByText('Hit'))
  await screen.findByText('one')
  fireEvent.click(screen.getByText(button))
  await screen.findByText(label)
  expect(screen.queryByText('Edited')).toBeNull()
  await act(async () => {
    const returned = new Promise(resolve => window.addEventListener('popstate', resolve, { once: true }))
    history.go(-2)
    await returned
  })
  await screen.findByText('Hit')
  expect(screen.queryByText('Edited')).toBeNull()
})

it('unmounts the map for ordinary activity links', async () => {
  setup()
  fireEvent.click(screen.getByText('Ordinary'))
  await screen.findByText('one')
  expect(screen.queryByText('Edited')).toBeNull()
  history.back()
  await screen.findByText('Fresh')
})

it('discards the hidden map when leaving the document', async () => {
  setup()
  fireEvent.click(screen.getByText('Hit'))
  await screen.findByText('one')
  fireEvent(window, new Event('pagehide'))
  expect(screen.queryByText('Edited')).toBeNull()
  history.back()
  await screen.findByText('Fresh')
})
