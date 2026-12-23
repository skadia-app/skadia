/** The number of a part beside its name, as in "Chain #3". */
export function PartNumber({ of: { number } }: { of: { number?: number } }) {
  if (number === undefined) return null
  return (
    <>
      {' '}
      <span className="ms-0.5 whitespace-nowrap text-xs font-medium text-neutral-500 dark:text-neutral-400">
        #{number}
      </span>
    </>
  )
}
