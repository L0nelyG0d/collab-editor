import { Component, type ErrorInfo, type ReactNode } from 'react'
import { Link } from 'react-router-dom'

interface State {
  failed: boolean
}

/**
 * Keeps one bad piece of data (a damaged version, an unexpected document)
 * from blanking the whole app: the page is replaced by a plain message.
 */
export class ErrorBoundary extends Component<{ children: ReactNode }, State> {
  state: State = { failed: false }

  static getDerivedStateFromError(): State {
    return { failed: true }
  }

  componentDidCatch(error: Error, info: ErrorInfo) {
    console.error('Page crashed', error, info.componentStack)
  }

  render() {
    if (!this.state.failed) return this.props.children
    return (
      <main className="shell">
        <div className="notice notice--error" role="alert">
          <p>This page stopped working. Edits that reached the server are safe; open the document again to continue.</p>
          <p>
            <Link to="/" onClick={() => this.setState({ failed: false })}>
              Back to documents
            </Link>
          </p>
        </div>
      </main>
    )
  }
}
