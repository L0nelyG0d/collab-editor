import { render } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { MemoryRouter } from 'react-router-dom'
import { AppWithServices } from '../App'
import type { Services } from '../services/ServicesContext'

/** Renders the whole app at `path` against the given services. */
export function renderApp(services: Services, path = '/') {
  const user = userEvent.setup()
  const utils = render(
    <MemoryRouter initialEntries={[path]}>
      <AppWithServices services={services} />
    </MemoryRouter>,
  )
  return { user, ...utils }
}
