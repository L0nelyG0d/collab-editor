import { render, screen } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ErrorBoundary } from './ErrorBoundary'

function Boom(): never {
  throw new TypeError('ts[(t & 31)] is not a function')
}

describe('ErrorBoundary', () => {
  // React logs caught render errors; keep the test output quiet.
  let spy: ReturnType<typeof vi.spyOn>
  beforeEach(() => {
    spy = vi.spyOn(console, 'error').mockImplementation(() => {})
  })
  afterEach(() => spy.mockRestore())

  it('replaces a crashed page with a plain message and a way back', () => {
    render(
      <MemoryRouter>
        <ErrorBoundary>
          <Boom />
        </ErrorBoundary>
      </MemoryRouter>,
    )
    expect(screen.getByRole('alert')).toHaveTextContent('This page stopped working.')
    expect(screen.getByRole('link', { name: 'Back to documents' })).toHaveAttribute('href', '/')
    expect(screen.queryByText(/is not a function/)).not.toBeInTheDocument()
  })

  it('renders its children when nothing goes wrong', () => {
    render(
      <MemoryRouter>
        <ErrorBoundary>
          <p>Fine</p>
        </ErrorBoundary>
      </MemoryRouter>,
    )
    expect(screen.getByText('Fine')).toBeInTheDocument()
  })
})
