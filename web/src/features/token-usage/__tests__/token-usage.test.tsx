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
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, it, vi } from 'vitest'

import { TooltipProvider } from '@/components/ui/tooltip'
import { api } from '@/lib/api'
import { ROLE } from '@/lib/roles'
import { useAuthStore } from '@/stores/auth-store'

import { TokenUsage } from '..'

// VChart's canvas rendering is covered in a browser. jsdom has no canvas.
vi.mock('@visactor/react-vchart', () => ({ VChart: () => null }))
vi.mock('@visactor/vchart', () => ({
  ThemeManager: { setCurrentTheme: () => undefined },
}))

function renderTokenUsage() {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  })
  useAuthStore
    .getState()
    .auth.setUser({ id: 123, username: 'alice', role: ROLE.ADMIN })
  render(
    <QueryClientProvider client={client}>
      <TooltipProvider>
        <TokenUsage />
      </TooltipProvider>
    </QueryClientProvider>
  )
  return client
}

const keyUsageItems = [
  {
    token_id: 42,
    token_name: 'production',
    key_masked: 'sk-abcd**********wxyz',
    deleted: false,
    user_id: 7,
    username: 'alice',
    input_tokens: 1200000,
    output_tokens: 350000,
    cache_read_tokens: 789,
    total_tokens: 1550000,
  },
  {
    token_id: 43,
    token_name: 'old key',
    key_masked: 'sk-efgh**********uvwx',
    deleted: true,
    user_id: 8,
    username: 'bob',
    input_tokens: 80,
    output_tokens: 20,
    cache_read_tokens: 0,
    total_tokens: 100,
  },
  {
    token_id: 0,
    token_name: '',
    key_masked: '',
    deleted: false,
    user_id: 7,
    username: 'alice',
    input_tokens: 5,
    output_tokens: 3,
    cache_read_tokens: 0,
    total_tokens: 8,
  },
]

function tokenUsageByKeyResponse(total = keyUsageItems.length) {
  return {
    success: true,
    data: {
      page: 1,
      page_size: 20,
      total,
      items: keyUsageItems,
    },
  }
}

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.useRealTimers()
  useAuthStore.getState().auth.reset()
  localStorage.clear()
})

it('switches from Monday-based weeks to calendar months using the keyboard', async () => {
  const request = vi.spyOn(api, 'get').mockImplementation(async (url) => ({
    data: {
      success: true,
      data:
        url === '/api/status'
          ? { log_max_range_days: 30 }
          : [
              {
                date: '2026-11-29',
                input_tokens: 10,
                output_tokens: 4,
                cache_read_tokens: 2,
              },
              {
                date: '2026-11-30',
                input_tokens: 20,
                output_tokens: 6,
                cache_read_tokens: 5,
              },
              {
                date: '2026-12-01',
                input_tokens: 40,
                output_tokens: 8,
                cache_read_tokens: 12,
              },
            ],
    },
  }))
  const client = renderTokenUsage()
  try {
    const table = await screen.findByRole('table', { name: 'Token Usage' })
    expect(within(table).getAllByRole('row')).toHaveLength(3)
    expect(within(table).getByRole('cell', { name: '74' })).toBeTruthy()
    expect(within(table).getByRole('cell', { name: '17' })).toBeTruthy()
    expect(screen.getByText('19')).toBeTruthy()

    const user = userEvent.setup()
    screen.getByRole('button', { name: 'Weekly', pressed: true }).focus()
    await user.keyboard('{ArrowRight} ')
    expect(
      screen.getByRole('button', { name: 'Monthly', pressed: true })
    ).toBeTruthy()

    const [, latest, previous] = within(table).getAllByRole('row')
    expect(
      within(latest)
        .getAllByRole('cell')
        .slice(1)
        .map((cell) => cell.textContent)
    ).toEqual(['40', '8', '12', '48'])
    expect(
      within(previous)
        .getAllByRole('cell')
        .slice(1)
        .map((cell) => cell.textContent)
    ).toEqual(['30', '10', '7', '40'])
    expect(
      request.mock.calls.filter(([url]) => url === '/api/log/token-usage')
    ).toHaveLength(1)
  } finally {
    client.clear()
  }
})

it('keeps the date picker open for an invalid range and queries the exact dates when confirmed', async () => {
  const request = vi.spyOn(api, 'get').mockImplementation(async (url) => ({
    data: {
      success: true,
      data:
        url === '/api/status'
          ? { log_max_range_days: 7 }
          : [
              {
                date: '2024-02-29',
                input_tokens: 0,
                output_tokens: 0,
                cache_read_tokens: 0,
              },
            ],
    },
  }))
  const client = renderTokenUsage()
  try {
    await screen.findByText('No token usage recorded')
    const user = userEvent.setup()
    await user.click(screen.getByRole('button', { name: /^Date Range / }))
    const start = screen.getByLabelText('Start Date')
    const end = screen.getByLabelText('End Date')
    fireEvent.change(start, { target: { value: '2024-02-22' } })
    fireEvent.change(end, { target: { value: '2024-03-01' } })
    await user.click(screen.getByRole('button', { name: 'Confirm' }))
    expect(screen.getByRole('alert').textContent).toContain(
      'The time range cannot exceed'
    )
    expect(start.getAttribute('aria-invalid')).toBe('true')
    expect(
      request.mock.calls.filter(([url]) => url === '/api/log/token-usage')
    ).toHaveLength(1)

    fireEvent.change(start, { target: { value: '2024-02-23' } })
    await user.click(screen.getByRole('button', { name: 'Confirm' }))
    await screen.findByText('No token usage recorded')
    expect(request).toHaveBeenLastCalledWith(
      '/api/log/token-usage',
      expect.objectContaining({
        params: expect.objectContaining({
          start_date: '2024-02-23',
          end_date: '2024-03-01',
        }),
      })
    )
  } finally {
    client.clear()
  }
})

it.each([{ log_max_range_days: 365 }, {}])(
  'queries a full leap year with the default range limit (%j)',
  async (status) => {
    const request = vi.spyOn(api, 'get').mockImplementation(async (url) => ({
      data: {
        success: true,
        data:
          url === '/api/status'
            ? status
            : [
                {
                  date: '2024-01-01',
                  input_tokens: 0,
                  output_tokens: 0,
                  cache_read_tokens: 0,
                },
              ],
      },
    }))
    const client = renderTokenUsage()
    try {
      await screen.findByText('No token usage recorded')
      const user = userEvent.setup()
      await user.click(screen.getByRole('button', { name: /^Date Range / }))
      fireEvent.change(screen.getByLabelText('Start Date'), {
        target: { value: '2024-01-01' },
      })
      fireEvent.change(screen.getByLabelText('End Date'), {
        target: { value: '2024-12-31' },
      })
      await user.click(screen.getByRole('button', { name: 'Confirm' }))
      expect(request).toHaveBeenLastCalledWith(
        '/api/log/token-usage',
        expect.objectContaining({
          params: expect.objectContaining({
            start_date: '2024-01-01',
            end_date: '2024-12-31',
          }),
        })
      )
    } finally {
      client.clear()
    }
  }
)

it('applies the current-month preset through today', async () => {
  vi.setSystemTime(new Date(2026, 11, 8, 12))
  const request = vi.spyOn(api, 'get').mockImplementation(async (url) => ({
    data: {
      success: true,
      data:
        url === '/api/status'
          ? { log_max_range_days: 30 }
          : [
              {
                date: '2026-12-08',
                input_tokens: 0,
                output_tokens: 0,
                cache_read_tokens: 0,
              },
            ],
    },
  }))
  const client = renderTokenUsage()
  try {
    await screen.findByText('No token usage recorded')
    await userEvent.click(screen.getByRole('button', { name: /^Date Range / }))
    await userEvent.click(screen.getByRole('button', { name: 'Current month' }))
    await waitFor(() => {
      expect(request).toHaveBeenLastCalledWith(
        '/api/log/token-usage',
        expect.objectContaining({
          params: expect.objectContaining({
            start_date: '2026-12-01',
            end_date: '2026-12-08',
          }),
        })
      )
    })
  } finally {
    client.clear()
  }
})

it('retries a failed request and shows the empty state when no tokens were recorded', async () => {
  let failed = false
  vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/status') {
      return { data: { success: true, data: { log_max_range_days: 1 } } }
    }
    if (!failed) {
      failed = true
      return { data: { success: false, message: 'Failed to query statistics' } }
    }
    return {
      data: {
        success: true,
        data: [
          {
            date: '2026-12-01',
            input_tokens: 0,
            output_tokens: 0,
            cache_read_tokens: 0,
          },
        ],
      },
    }
  })
  const client = renderTokenUsage()
  try {
    expect(await screen.findByRole('button', { name: 'Retry' })).toBeTruthy()
    const [start, end] =
      screen
        .getByRole('button', { name: /^Date Range / })
        .textContent?.match(/\d{4}-\d{2}-\d{2}/g) ?? []
    expect(start).toBeTruthy()
    expect(start).toBe(end)
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByText('No token usage recorded')).toBeTruthy()
    expect(screen.queryByRole('table')).toBeNull()
  } finally {
    client.clear()
  }
})

it('switches to the Key view and renders masked, deleted, and system entries', async () => {
  vi.spyOn(api, 'get').mockImplementation(async (url) => ({
    data:
      url === '/api/status'
        ? { success: true, data: { log_max_range_days: 30 } }
        : tokenUsageByKeyResponse(),
  }))
  const client = renderTokenUsage()
  try {
    await userEvent.click(screen.getByRole('button', { name: 'By Key' }))
    await screen.findByText('sk-abcd**********wxyz')

    const table = screen.getByRole('table')
    expect(within(table).getByText('production')).toBeTruthy()
    expect(
      within(table).getByRole('button', { name: 'Cache Read' })
    ).toBeTruthy()
    expect(within(table).getByText('789')).toBeTruthy()
    expect(within(table).getByText('Deleted')).toBeTruthy()
    expect(within(table).getByText('No Key / System')).toBeTruthy()
    expect(within(table).queryByText('sk-abcdefghijkwxyz')).toBeNull()
  } finally {
    client.clear()
  }
})

it('sends Key search, server sorting, and pagination to the API', async () => {
  const request = vi.spyOn(api, 'get').mockImplementation(async (url) => ({
    data:
      url === '/api/status'
        ? { success: true, data: { log_max_range_days: 30 } }
        : tokenUsageByKeyResponse(21),
  }))
  const client = renderTokenUsage()
  try {
    await userEvent.click(screen.getByRole('button', { name: 'By Key' }))
    await screen.findByText('production')

    const search = screen.getByPlaceholderText(
      'Search by key name, username, or full API key...'
    )
    fireEvent.change(search, { target: { value: 'alice' } })
    await waitFor(() => {
      expect(request).toHaveBeenCalledWith(
        '/api/log/token-usage/by-key',
        expect.objectContaining({
          params: expect.objectContaining({ keyword: 'alice', p: 1 }),
        })
      )
    })

    await userEvent.click(screen.getByRole('button', { name: 'Total Tokens' }))
    await userEvent.click(await screen.findByRole('menuitem', { name: 'Asc' }))
    await waitFor(() => {
      expect(request).toHaveBeenLastCalledWith(
        '/api/log/token-usage/by-key',
        expect.objectContaining({
          params: expect.objectContaining({
            sort_by: 'total_tokens',
            sort_order: 'asc',
          }),
        })
      )
    })

    await userEvent.click(
      await screen.findByRole('button', { name: /Go to page 2/ })
    )
    await waitFor(() => {
      expect(request).toHaveBeenLastCalledWith(
        '/api/log/token-usage/by-key',
        expect.objectContaining({ params: expect.objectContaining({ p: 2 }) })
      )
    })
  } finally {
    client.clear()
  }
})

it('drills into one Key trend and clears the selected Key filter', async () => {
  const request = vi.spyOn(api, 'get').mockImplementation(async (url) => {
    if (url === '/api/status') {
      return { data: { success: true, data: { log_max_range_days: 30 } } }
    }
    if (url === '/api/log/token-usage/by-key') {
      return { data: tokenUsageByKeyResponse() }
    }
    return {
      data: {
        success: true,
        data: [
          {
            date: '2026-12-10',
            input_tokens: 12,
            output_tokens: 3,
            cache_read_tokens: 9,
          },
        ],
      },
    }
  })
  const client = renderTokenUsage()
  try {
    await userEvent.click(screen.getByRole('button', { name: 'By Key' }))
    const table = await screen.findByRole('table')
    await userEvent.click(
      within(table).getAllByRole('button', { name: 'View Trend' })[0]
    )

    await waitFor(() => {
      expect(request).toHaveBeenCalledWith(
        '/api/log/token-usage',
        expect.objectContaining({
          params: expect.objectContaining({ token_id: 42 }),
        })
      )
    })
    expect(screen.getByText('Viewing trends for production')).toBeTruthy()

    await userEvent.click(
      screen.getByRole('button', { name: 'Clear key filter' })
    )
    await waitFor(() => {
      expect(request).toHaveBeenLastCalledWith(
        '/api/log/token-usage',
        expect.objectContaining({
          params: expect.not.objectContaining({ token_id: expect.anything() }),
        })
      )
    })
  } finally {
    client.clear()
  }
})
