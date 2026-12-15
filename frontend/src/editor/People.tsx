import { inkFor } from '../collab/inks'
import type { Peer } from '../collab/useCollab'

/**
 * On narrow screens (EditorPage.css, max-width 600px) a longer list shows this
 * many people, then "+N" for the rest; the CSS hides from the fourth on.
 */
const NARROW_SHOWN = 3

function initials(name: string): string {
  const parts = name.split(/[-_\s]+/).filter(Boolean)
  const letters = parts.length > 1 ? parts[0][0] + parts[1][0] : name.slice(0, 2)
  return letters.toUpperCase()
}

/** Who is in the document now, each in their ink. */
export function People({ peers }: { peers: Peer[] }) {
  if (peers.length === 0) return null
  // "+1" would take the place of the one badge it stands for.
  const more = peers.length > NARROW_SHOWN + 1 ? peers.slice(NARROW_SHOWN) : []
  return (
    <ul className={more.length > 0 ? 'people people--more' : 'people'} aria-label="People in this document">
      {peers.map((p) => (
        <li key={p.id} className="people__person" style={{ ['--person-ink' as string]: inkFor(p.id) }} title={p.isSelf ? `${p.name} (you)` : p.name}>
          <span className="people__badge" aria-hidden="true">
            {initials(p.name)}
          </span>
          <span className="visually-hidden">{p.isSelf ? `${p.name} (you)` : p.name}</span>
        </li>
      ))}
      {/* Screen readers already hear every name above, so the count is for the eye only. */}
      {more.length > 0 && (
        <li className="people__more" aria-hidden="true" title={more.map((p) => p.name).join(', ')}>
          <span className="people__badge people__badge--more">+{more.length}</span>
        </li>
      )}
    </ul>
  )
}
