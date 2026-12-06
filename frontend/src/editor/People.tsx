import { inkFor } from '../collab/inks'
import type { Peer } from '../collab/useCollab'

function initials(name: string): string {
  const parts = name.split(/[-_\s]+/).filter(Boolean)
  const letters = parts.length > 1 ? parts[0][0] + parts[1][0] : name.slice(0, 2)
  return letters.toUpperCase()
}

/** Who is in the document now, each in their ink. */
export function People({ peers }: { peers: Peer[] }) {
  if (peers.length === 0) return null
  return (
    <ul className="people" aria-label="People in this document">
      {peers.map((p) => (
        <li key={p.id} className="people__person" style={{ ['--person-ink' as string]: inkFor(p.id) }} title={p.isSelf ? `${p.name} (you)` : p.name}>
          <span className="people__badge" aria-hidden="true">
            {initials(p.name)}
          </span>
          <span className="visually-hidden">{p.isSelf ? `${p.name} (you)` : p.name}</span>
        </li>
      ))}
    </ul>
  )
}
