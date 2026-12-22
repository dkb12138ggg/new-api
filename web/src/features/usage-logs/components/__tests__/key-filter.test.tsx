/*
Copyright (C) 2023-2026 QuantumNous

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as
published by the Free Software Foundation, either version 3 of the
License, or (at your option) any later version.

This program is distributed in the hope that it will be useful,
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE. See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program. If not, see <https://www.gnu.org/licenses/>.

For commercial licensing, please contact support@quantumnous.com
*/
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { cleanup, render, screen, waitFor } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, it, vi } from 'vitest'

import { UsageLogs } from '@/features/usage-logs'
import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { Route as LogsRoute } from '@/routes/_authenticated/usage-logs/$section'
import { useAuthStore } from '@/stores/auth-store'

async function renderLogs(role: number) {
  vi.spyOn(window, 'scrollTo').mockImplementation(() => {})
  useAuthStore.getState().auth.setUser({ id: 1, username: 'tester', role })
  const get = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    let data: unknown = {}
    if (url === '/api/group/' || url === '/api/subscription/admin/plans') {
      data = []
    } else if (url.startsWith('/api/log')) {
      data = url.includes('/stat?')
        ? { quota: 0, rpm: 0, tpm: 0 }
        : { items: [], total: 201 }
    }
    return { data: { success: true, data } }
  })
  const root = createRootRoute()
  const auth = createRoute({ getParentRoute: () => root, id: '_authenticated' })
  const logs = createRoute({
    getParentRoute: () => auth,
    path: '/usage-logs/$section',
    validateSearch: LogsRoute.options.validateSearch,
    component: UsageLogs,
  })
  const router = createRouter({
    routeTree: root.addChildren([auth.addChildren([logs])]),
    history: createMemoryHistory({
      initialEntries: ['/usage-logs/common?page=2&token=prod'],
    }),
  })
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  render(
    <QueryClientProvider client={client}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  )
  const user = userEvent.setup()
  await user.click(await screen.findByRole('button', { name: /^Expand/ }))
  await waitFor(() => expect(client.isFetching()).toBe(0))
  return { user, router, client, get }
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  useAuthStore.setState(useAuthStore.getInitialState(), true)
  localStorage.clear()
})

it.each([
  { role: ROLE.ADMIN, path: '/api/log' },
  { role: ROLE.USER, path: '/api/log/self' },
])(
  'uses only the resolved ID for $path, statistics and pagination',
  async ({ role, path }) => {
    const post = vi.spyOn(api, 'post').mockResolvedValue({
      data: { success: true, data: { token_id: 42 } },
    })
    const { user, router, get, client } = await renderLogs(role)
    const key = 'sk-LogFilterTestValue'
    const input = screen.getByLabelText('API Key')
    expect(input).toHaveAttribute('type', 'password')
    await user.type(input, ` ${key} `)
    expect(post).not.toHaveBeenCalled()
    await user.keyboard('{Enter}')
    const clear = await screen.findByRole('button', {
      name: 'Clear key filter',
    })
    expect(clear).toHaveTextContent('42')
    expect(post).toHaveBeenCalledWith(
      `${path}/resolve-key`,
      { key },
      expect.anything()
    )
    expect(router.state.location.search).toMatchObject({
      page: 1,
      token: 'prod',
      tokenId: 42,
    })
    expect(router.state.location.href).not.toContain(key)
    expect(
      JSON.stringify(
        client
          .getQueryCache()
          .getAll()
          .map((query) => query.queryKey)
      )
    ).not.toContain(key)
    await user.click(screen.getByRole('button', { name: 'Go to next page' }))
    await waitFor(() => {
      const requests = get.mock.calls.map(
        ([url]) => new URL(url, 'http://localhost')
      )
      const filtered = requests.filter(
        (url) => url.searchParams.get('token_id') === '42'
      )
      expect(filtered.map((url) => url.pathname)).toContain(`${path}/stat`)
      expect(
        filtered
          .filter((url) => url.pathname === path)
          .map((url) => url.searchParams.get('p'))
      ).toEqual(expect.arrayContaining(['1', '2']))
    })
    expect(JSON.stringify(get.mock.calls)).not.toContain(key)
    expect(post).toHaveBeenCalledTimes(1)
    await user.click(clear)
    expect(screen.getByLabelText('API Key')).toHaveValue('')
    await user.click(screen.getByRole('button', { name: 'Search' }))
    await waitFor(() =>
      expect(router.state.location.search).not.toHaveProperty('tokenId')
    )
    expect(router.state.location.search).toMatchObject({ token: 'prod' })
  }
)

it('discards a pending key search when the filters are reset', async () => {
  let resolve!: (value: { data: unknown }) => void
  vi.spyOn(api, 'post').mockReturnValue(
    new Promise((done) => {
      resolve = done
    })
  )
  const { user, router } = await renderLogs(ROLE.USER)
  await user.type(screen.getByLabelText('API Key'), 'sk-pending')
  const search = screen.getByRole('button', { name: 'Search' })
  await user.click(search)
  expect(search).toBeDisabled()
  await user.click(screen.getByRole('button', { name: 'Reset' }))
  resolve({ data: { success: true, data: { token_id: 42 } } })
  await waitFor(() => expect(search).toBeEnabled())
  expect(screen.getByLabelText('API Key')).toHaveValue('')
  expect(router.state.location.search).not.toHaveProperty('tokenId')
  expect(router.state.location.search).not.toHaveProperty('token')
})
