import { rowTitle } from '../editor/fields'
import { mutedClass } from '../controls'
import { useLabels } from '../catalog/controls'
import { staysEmpty, type Node } from './plan'

/** How the result differs from the template and from what is mounted now. */
function summarize(nodes: readonly Node[]) {
  const slots = nodes.filter(node => node.slot)
  const added = slots.filter(node => node.mode === 'new' || node.mode === 'existing')
  const taken = (node: Node) => node.mode !== 'skip' && node.mode !== 'store'
  // Positions that exclude each other: one filled is enough, none filled is one open decision.
  const undecided = new Map<string, Node[]>()
  const open: Node[] = []
  for (const node of slots.filter(staysEmpty)) {
    const group = node.slot?.alternative
    if (!group) open.push(node)
    else if (!slots.some(other => other.parent === node.parent && other.slot?.alternative === group && taken(other)))
      undecided.set(group, [...(undecided.get(group) ?? []), node])
  }
  return {
    // Bike conflicts are decided during review. A second side can share a local slot.
    created: added.filter(node => !node.occupant || node.bike),
    replaced: added.filter(node => node.occupant && !node.bike),
    kept: slots.flatMap(node => (node.mode === 'keep' && node.occupant ? [node.occupant] : node.sharing)),
    removed: slots.filter(node => node.mode === 'store'),
    fromStock: added.filter(node => node.mode === 'existing' && node.existing),
    undecided: [...undecided.values()],
    open,
  }
}

/** What applying the template does, in numbers, and where it leaves the template. */
export function Summary({ nodes }: { nodes: readonly Node[] }) {
  const { t } = useLabels()
  const { created, replaced, kept, removed, fromStock, undecided, open } = summarize(nodes)
  // A line breaks between two positions, not inside the name of one.
  const title = (node: Node) => node.label.replaceAll(' ', '\u00a0')
  const titles = (list: readonly Node[]) => list.map(title).join(', ')
  const lines = [
    replaced.length &&
      t('workshop.apply.summary.replaced', {
        names: replaced
          .map(node =>
            t('workshop.apply.summary.swap', {
              position: node.label,
              before: node.occupant ? rowTitle(node.occupant) : '',
              after: node.existing ? rowTitle(node.existing) : (node.identity?.name ?? ''),
            }),
          )
          .join(', '),
      }),
    removed.length && t('workshop.apply.summary.removed', { names: titles(removed) }),
    fromStock.length &&
      t('workshop.apply.summary.fromStock', {
        names: fromStock.map(node => `${node.label}: ${node.existing ? rowTitle(node.existing) : ''}`).join(', '),
      }),
    ...undecided.map(group => t('workshop.apply.summary.undecided', { names: group.map(title).join(' / ') })),
    open.length && t('workshop.apply.summary.open', { names: titles(open) }),
  ].filter(line => typeof line === 'string')
  const untouched = ![created, replaced, removed, fromStock].some(list => list.length)
  return (
    <section aria-label={t('workshop.apply.summary.title')} className="space-y-1">
      <p className="font-medium" role="status">
        {[
          t('workshop.apply.summary.new', { count: created.length }),
          t('workshop.apply.summary.replacedCount', { count: replaced.length }),
          t('workshop.apply.summary.kept', { count: kept.length }),
        ].join(' · ')}
      </p>
      {untouched && open.length + undecided.length > 0 && <p>{t('workshop.apply.summary.nothing')}</p>}
      {lines.length > 0 && (
        <ul className={'space-y-1 text-pretty wrap-anywhere ' + mutedClass}>
          {lines.map(line => (
            <li key={line}>{line}</li>
          ))}
        </ul>
      )}
    </section>
  )
}
