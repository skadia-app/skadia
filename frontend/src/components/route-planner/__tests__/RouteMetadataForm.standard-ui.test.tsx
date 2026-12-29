import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { fireEvent, render, screen } from '@testing-library/react'
import { describe, expect, it, vi } from 'vitest'
import { fetchTags } from '@/api/tags'
import { OPEN_SPORT_TYPE } from '@/lib/sportTaxonomy'
import RouteMetadataForm, { RouteElectricField, RouteNameField, RouteSportField } from '../RouteMetadataForm'

vi.mock('@/api/tags', () => ({
  fetchTags: vi.fn().mockResolvedValue([]),
}))

function renderForm() {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  })

  return render(
    <QueryClientProvider client={queryClient}>
      <RouteMetadataForm
        values={{
          name: '',
          description: '',
          sport_type: 'hiking',
          sub_type: '',
          is_electric: false,
          difficulty: '',
          tag_ids: [],
        }}
        onChange={vi.fn()}
      />
    </QueryClientProvider>,
  )
}

describe('RouteMetadataForm standard route UI', () => {
  it('lets a selection edit individual names and shared sport details without fetching tags or taking focus', () => {
    vi.mocked(fetchTags).mockClear()
    const name = vi.fn()
    const sport = vi.fn()
    const electric = vi.fn()
    render(
      <>
        <RouteNameField label="First" value="Line" onChange={name} />
        <RouteNameField label="Second" value="" onChange={name} />
        <RouteSportField value={{ sport_type: OPEN_SPORT_TYPE, sub_type: '' }} onChange={sport} />
        <RouteElectricField value={false} onChange={electric} />
      </>,
    )
    expect(document.activeElement).toBe(document.body)
    const input = screen.getByLabelText(/Second/)
    const entered = '  ' + '⛰'.repeat(201) + '  '
    fireEvent.change(input, { target: { value: entered } })
    expect(name).toHaveBeenCalledWith(entered)
    const select = screen.getByRole('combobox')
    expect(select).toHaveDisplayValue('Sportart wählen')
    fireEvent.change(select, { target: { value: 'cycling:mountain' } })
    expect(sport).toHaveBeenCalledWith({ sport_type: 'cycling', sub_type: 'mountain' })
    fireEvent.change(select, { target: { value: 'hiking:' } })
    expect(sport).toHaveBeenLastCalledWith({ sport_type: 'hiking', sub_type: '' })
    fireEvent.click(screen.getByRole('checkbox'))
    expect(electric).toHaveBeenCalledWith(true)
    expect(fetchTags).not.toHaveBeenCalled()
  })

  it('keeps route save metadata focused on route-relevant fields', () => {
    renderForm()

    expect(screen.getByPlaceholderText(/Alpenüberquerung/)).toHaveFocus()
    expect(screen.getByText('E-Antrieb')).toBeInTheDocument()
    expect(screen.queryByText('Indoor')).not.toBeInTheDocument()
    expect(screen.queryByText('Virtuell')).not.toBeInTheDocument()
    expect(screen.queryByText('Pendeln')).not.toBeInTheDocument()
    expect(screen.queryByText('Routing-Profil')).not.toBeInTheDocument()
  })
})
