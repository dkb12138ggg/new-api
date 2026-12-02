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
import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { AxiosError, AxiosHeaders, type AxiosResponse } from 'axios'
import { createInstance } from 'i18next'
import { I18nextProvider } from 'react-i18next'
import { Toaster } from 'sonner'
import { beforeEach, afterEach, expect, test, vi } from 'vitest'

import { api } from '@/lib/api'

import { PayloadSheet } from '../dialogs/payload-sheet'

const request = { requestId: '20261202080000archived', userId: 4 }
let client: QueryClient
let i18n: ReturnType<typeof createInstance>

beforeEach(async () => {
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  i18n = createInstance()
  await i18n.init({ lng: 'en', resources: { en: { translation: {} } } })
})
afterEach(() => {
  client.clear()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
})

function renderSheet() {
  render(
    <I18nextProvider i18n={i18n}>
      <QueryClientProvider client={client}>
        <PayloadSheet {...request} />
        <Toaster />
      </QueryClientProvider>
    </I18nextProvider>
  )
  fireEvent.click(screen.getByRole('button', { name: 'View archived payload' }))
}

test('shows formatted JSON and lets the admin switch from raw SSE to merged text', async () => {
  vi.spyOn(api, 'get').mockImplementation(async (url: string) => {
    if (url.includes('part=meta')) {
      return {
        status: 200,
        headers: {},
        data: JSON.stringify({
          request_truncated: false,
          response_truncated: true,
          response_content_type: 'Text/Event-Stream; charset=UTF-8',
        }),
      }
    }
    if (url.includes('part=request')) {
      return { status: 200, headers: {}, data: '{"input":"original"}' }
    }
    return {
      status: 200,
      headers: { 'x-payload-preview-truncated': 'true' },
      data: 'data: {"type":"response.output_text.delta","delta":"Hello"}\n\ndata: {"choices":[{"text":null,"delta":{"content":" world"}}]}\n\ndata: {"candidates":[{"content":null},{"content":{"parts":[{"text":null},{"text":"!"}]}}]}\n\n',
    }
  })
  renderSheet()
  expect(await screen.findByText(/"input": "original"/)).toBeVisible()
  const format = screen.getByRole('button', { name: 'Format JSON' })
  expect(format).toHaveAttribute('aria-pressed', 'true')
  fireEvent.click(format)
  expect(format).toHaveAttribute('aria-pressed', 'false')
  expect(screen.getByText('{"input":"original"}')).toBeVisible()
  fireEvent.click(screen.getByRole('tab', { name: 'Response' }))
  expect(screen.getByRole('tab', { name: 'Response' })).toHaveAttribute(
    'aria-selected',
    'true'
  )
  expect(
    await screen.findByText(/data:.*response.output_text.delta/)
  ).toBeVisible()
  const merge = screen.getByRole('button', { name: 'Merged text' })
  expect(merge).toHaveAttribute('aria-pressed', 'false')
  fireEvent.click(merge)
  expect(merge).toHaveAttribute('aria-pressed', 'true')
  expect(screen.getByText('Hello world!')).toBeVisible()
  expect(
    screen.getByText('Preview truncated. Download the full archive.')
  ).toBeVisible()
  expect(screen.getByText('Archived body was truncated')).toBeVisible()
})

test('shows that an absent archive is unavailable and offers no download', async () => {
  vi.spyOn(api, 'get').mockResolvedValue({ status: 404, headers: {}, data: '' })
  renderSheet()
  expect(await screen.findByText('Payload archive unavailable')).toBeVisible()
  expect(
    screen.queryByRole('button', { name: 'Download' })
  ).not.toBeInTheDocument()
})

test.each(['meta', 'request'])(
  'shows rate limiting when %s is throttled',
  async (part) => {
    vi.spyOn(api, 'get').mockImplementation(async (url: string) => {
      if (url.includes(`part=${part}`)) {
        throw { response: { status: 429 } }
      }
      return {
        status: 200,
        headers: {},
        data: '{"request_truncated":false,"response_truncated":false}',
      }
    })
    renderSheet()
    expect(await screen.findByText('Too many requests')).toBeVisible()
    expect(
      screen.queryByText('Payload archive unavailable')
    ).not.toBeInTheDocument()
  }
)

test('does not fetch an empty part or offer JSON formatting for NDJSON', async () => {
  const get = vi.spyOn(api, 'get').mockImplementation(async (url: string) => {
    if (url.includes('part=meta')) {
      return {
        status: 200,
        headers: {},
        data: JSON.stringify({
          request_truncated: false,
          request_bytes: 0,
          response_truncated: false,
          response_bytes: 14,
          response_content_type: 'application/x-ndjson',
        }),
      }
    }
    return { status: 200, headers: {}, data: '{"event":"x"}\n' }
  })
  renderSheet()
  expect(await screen.findByText('Payload body is empty')).toBeVisible()
  expect(get).toHaveBeenCalledTimes(1)
  fireEvent.click(screen.getByRole('tab', { name: 'Response' }))
  expect(await screen.findByText('{"event":"x"}')).toBeVisible()
  expect(screen.queryByRole('button', { name: 'Format JSON' })).toBeNull()
})

test('cancels the error stream and shows rate limiting when download is throttled', async () => {
  const cancel = vi.fn()
  const createWritable = vi.fn()
  vi.stubGlobal('showSaveFilePicker', async () => ({ createWritable }))
  vi.spyOn(api, 'get').mockImplementation(async (url: string) => {
    if (url.includes('download=1')) {
      const headers = new AxiosHeaders()
      const response: AxiosResponse<ReadableStream<Uint8Array>> = {
        status: 429,
        statusText: 'Too Many Requests',
        headers,
        config: { headers },
        data: new ReadableStream({ cancel }),
      }
      throw new AxiosError(
        'Request failed with status code 429',
        'ERR_BAD_REQUEST',
        response.config,
        undefined,
        response
      )
    }
    return {
      status: 200,
      headers: {},
      data: url.includes('part=meta')
        ? '{"request_truncated":false,"response_truncated":false}'
        : 'preview',
    }
  })
  renderSheet()
  fireEvent.click(await screen.findByRole('button', { name: 'Download' }))
  expect(await screen.findByText('Too many requests')).toBeVisible()
  expect(cancel).toHaveBeenCalledTimes(1)
  expect(createWritable).not.toHaveBeenCalled()
  expect(screen.getByText('preview')).toBeVisible()
})

test('closing the sheet aborts its independent download stream', async () => {
  const cancel = vi.fn()
  const stream = new ReadableStream<Uint8Array>({ cancel })
  vi.stubGlobal('showSaveFilePicker', () =>
    Promise.resolve({
      createWritable: () => Promise.resolve(new WritableStream()),
    })
  )
  const get = vi.spyOn(api, 'get').mockImplementation(async (url: string) => {
    if (url.includes('part=meta')) {
      return {
        status: 200,
        headers: {},
        data: JSON.stringify({
          request_truncated: false,
          response_truncated: false,
        }),
      }
    }
    return {
      status: 200,
      headers: {},
      data: url.includes('download=1') ? stream : 'preview',
    }
  })
  renderSheet()
  fireEvent.click(await screen.findByRole('button', { name: 'Download' }))
  await waitFor(() =>
    expect(get).toHaveBeenCalledWith(
      expect.stringContaining('download=1'),
      expect.objectContaining({
        disableDuplicate: true,
        signal: expect.any(AbortSignal),
      })
    )
  )
  fireEvent.click(screen.getByRole('button', { name: 'Close' }))
  await waitFor(() => expect(cancel).toHaveBeenCalledTimes(1))
})
