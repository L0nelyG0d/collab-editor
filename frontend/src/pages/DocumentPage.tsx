import { useEffect, useState } from 'react'
import { Link, useParams } from 'react-router-dom'
import { AppHeader } from '../components/AppHeader'
import { describeError } from '../services/messages'
import { useApi } from '../services/ServicesContext'
import type { DocumentInfo } from '../services/types'

/** Placeholder until the editor lands (issue #7): shows the document's title. */
export function DocumentPage() {
  const { id = '' } = useParams()
  const api = useApi()
  const [doc, setDoc] = useState<DocumentInfo | null>(null)
  const [error, setError] = useState<string | null>(null)

  useEffect(() => {
    let cancelled = false
    api.getDocument(id).then(
      (d) => !cancelled && setDoc(d),
      (err) => !cancelled && setError(describeError(err, 'open')),
    )
    return () => {
      cancelled = true
    }
  }, [api, id])

  return (
    <div className="app">
      <AppHeader />
      <main className="dashboard">
        <div className="dashboard__sheet">
          {error ? (
            <p className="notice notice--error" role="alert">
              {error}
            </p>
          ) : (
            <h1>{doc ? doc.title : 'Opening document…'}</h1>
          )}
          <p>
            <Link to="/">Back to documents</Link>
          </p>
        </div>
      </main>
    </div>
  )
}
