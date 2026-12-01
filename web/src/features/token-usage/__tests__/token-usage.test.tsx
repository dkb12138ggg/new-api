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
import { cleanup, render, screen, within } from '@testing-library/react'
import userEvent from '@testing-library/user-event'
import { afterEach, expect, it, vi } from 'vitest'

import { TooltipProvider } from '@/components/ui/tooltip'
import { api } from '@/lib/api'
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
  useAuthStore.getState().auth.setUser({ id: 123, username: 'alice', role: 1 })
  render(
    <QueryClientProvider client={client}>
      <TooltipProvider>
        <TokenUsage />
      </TooltipProvider>
    </QueryClientProvider>
  )
  return client
}

afterEach(() => {
  cleanup()
  useAuthStore.getState().auth.reset()
  localStorage.clear()
})

it('switches from daily rows to Monday-based weekly totals using the keyboard', async () => {
  const request = vi.spyOn(api, 'get').mockImplementation(async (url) => ({
    data: {
      success: true,
      data:
        url === '/api/status'
          ? { log_max_range_days: 30 }
          : [
              { date: '2026-11-29', input_tokens: 10, output_tokens: 4 },
              { date: '2026-11-30', input_tokens: 20, output_tokens: 6 },
              { date: '2026-12-01', input_tokens: 40, output_tokens: 8 },
            ],
    },
  }))
  const client = renderTokenUsage()
  try {
    const table = await screen.findByRole('table', { name: 'Token Usage' })
    expect(within(table).getAllByRole('row')).toHaveLength(4)

    const user = userEvent.setup()
    screen.getByRole('button', { name: 'Daily', pressed: true }).focus()
    await user.keyboard('{ArrowRight} ')
    expect(
      screen.getByRole('button', { name: 'Weekly', pressed: true })
    ).toBeTruthy()

    const [, latest, previous] = within(table).getAllByRole('row')
    expect(
      within(latest)
        .getAllByRole('cell')
        .slice(1)
        .map((cell) => cell.textContent)
    ).toEqual(['60', '14', '74'])
    expect(
      within(previous)
        .getAllByRole('cell')
        .slice(1)
        .map((cell) => cell.textContent)
    ).toEqual(['10', '4', '14'])
    expect(
      request.mock.calls.filter(([url]) => url === '/api/log/self/token-usage')
    ).toHaveLength(1)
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
        data: [{ date: '2026-12-01', input_tokens: 0, output_tokens: 0 }],
      },
    }
  })
  const client = renderTokenUsage()
  try {
    expect(await screen.findByRole('button', { name: 'Retry' })).toBeTruthy()
    expect(
      screen.getByRole('combobox', { name: 'Date Range' }).textContent
    ).toContain('Today')
    await userEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByText('No token usage recorded')).toBeTruthy()
    expect(screen.queryByRole('table')).toBeNull()
  } finally {
    client.clear()
  }
})
