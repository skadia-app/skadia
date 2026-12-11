import { useCallback, useMemo } from 'react'
import { useLocation, useNavigate } from 'react-router-dom'
import type { ValueMetricName } from '@/api/valueCheck'
import { parseValueReviewHash, valueReviewHash } from '@/lib/valueReview'

/** Marks a history entry that this hook pushed, so closing can step back to the page. */
const PUSHED_STATE = { valueReviewDialog: true }

export interface ValueReviewDialogState {
  /** What the URL asks for: null when the dialog is closed, else the metric to start at. */
  request: { metric: ValueMetricName | null } | null
  /** Opens the dialog (at `metric` when given); a history entry, so Back closes it. */
  open: (metric: ValueMetricName | null) => void
  close: () => void
}

/**
 * Open state of the value corrections dialog of an activity, kept in the URL
 * hash so the dialog can be linked to. Opening pushes a history entry, and
 * closing steps back over it; a dialog reached by a link (no pushed entry)
 * closes by removing the hash in place.
 */
export function useValueReviewDialog(): ValueReviewDialogState {
  const location = useLocation()
  const navigate = useNavigate()
  const request = useMemo(() => parseValueReviewHash(location.hash), [location.hash])
  const pushed = (location.state as { valueReviewDialog?: boolean } | null)?.valueReviewDialog === true

  const open = useCallback(
    (metric: ValueMetricName | null) => {
      navigate(
        { pathname: location.pathname, search: location.search, hash: valueReviewHash(metric) },
        { state: PUSHED_STATE },
      )
    },
    [navigate, location.pathname, location.search],
  )

  const close = useCallback(() => {
    if (pushed) navigate(-1)
    else navigate({ pathname: location.pathname, search: location.search, hash: '' }, { replace: true })
  }, [navigate, pushed, location.pathname, location.search])

  return { request, open, close }
}
