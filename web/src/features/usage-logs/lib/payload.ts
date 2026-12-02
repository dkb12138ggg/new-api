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
import { isAxiosError } from 'axios'
import { z } from 'zod'

import { api } from '@/lib/api'

export type PayloadPart = 'meta' | 'request' | 'response'

export interface PayloadLocation {
  requestId: string
  userId: number
}

const payloadMetadata = z.object({
  websocket: z.boolean().optional(),
  request_truncated: z.boolean(),
  response_truncated: z.boolean(),
  request_skipped: z.boolean().optional(),
  response_skipped: z.boolean().optional(),
  request_bytes: z.number().int().nonnegative().optional(),
  response_bytes: z.number().int().nonnegative().optional(),
  request_content_type: z.string().optional(),
  response_content_type: z.string().optional(),
  request_content_encoding: z.string().optional(),
  response_content_encoding: z.string().optional(),
})

function payloadEndpoint(location: PayloadLocation, part: PayloadPart) {
  const query = new URLSearchParams({ user_id: String(location.userId), part })
  return `/api/log/${encodeURIComponent(location.requestId)}/payload?${query}`
}

export async function loadPayload(
  location: PayloadLocation,
  part: PayloadPart,
  signal: AbortSignal
) {
  const response = await api.get<string>(payloadEndpoint(location, part), {
    responseType: 'text',
    transformResponse: [(value: unknown) => z.string().parse(value)],
    validateStatus: (status) =>
      status === 200 || status === 404 || status === 503,
    signal,
    disableDuplicate: true,
  })
  if (response.status !== 200) return null
  return {
    body: response.data,
    truncated: response.headers['x-payload-preview-truncated'] === 'true',
  }
}

export async function loadPayloadMetadata(
  location: PayloadLocation,
  signal: AbortSignal
) {
  const result = await loadPayload(location, 'meta', signal)
  return result && payloadMetadata.parse(JSON.parse(result.body))
}

type SavePicker = (options: { suggestedName: string }) => Promise<{
  createWritable: () => Promise<WritableStream<Uint8Array>>
}>

export async function downloadPayload(
  location: PayloadLocation,
  part: Exclude<PayloadPart, 'meta'>,
  signal: AbortSignal,
  encoded: boolean
) {
  const filename = `${location.requestId}-${part}.${encoded ? 'bin' : 'txt'}`
  const picker = (window as Window & { showSaveFilePicker?: SavePicker })
    .showSaveFilePicker
  const file =
    picker && (await picker.call(window, { suggestedName: filename }))
  const url = `${payloadEndpoint(location, part)}&download=1`
  signal.throwIfAborted()
  const config = { signal, disableDuplicate: true, skipErrorHandler: true }
  if (file) {
    const { data } = await api
      .get<ReadableStream<Uint8Array> | null>(url, {
        ...config,
        adapter: 'fetch',
        responseType: 'stream',
      })
      .catch(async (error: unknown) => {
        const body: unknown = isAxiosError(error) ? error.response?.data : null
        if (body instanceof ReadableStream) {
          await body.cancel().catch(() => undefined)
        }
        throw error
      })
    if (!data) throw new Error('Download failed')
    let destination: WritableStream<Uint8Array>
    try {
      destination = await file.createWritable()
    } catch (error) {
      await data.cancel().catch(() => undefined)
      throw error
    }
    await data.pipeTo(destination, { signal })
    return
  }
  const response = await api.get<Blob>(url, { ...config, responseType: 'blob' })
  signal.throwIfAborted()
  const objectUrl = URL.createObjectURL(response.data)
  const link = document.createElement('a')
  link.href = objectUrl
  link.download = filename
  document.body.append(link)
  try {
    link.click()
  } finally {
    link.remove()
    window.setTimeout(() => URL.revokeObjectURL(objectUrl), 60_000)
  }
}

export function mergeSseText(body: string): string {
  const output: string[] = []
  for (const event of body.split(/(?:\r?\n){2}/)) {
    const data = event
      .split(/\r?\n/)
      .filter((line) => line.startsWith('data:'))
      .map((line) => line.slice(5).replace(/^ /, ''))
      .join('\n')
    if (!data || data === '[DONE]') continue
    let parsed: unknown
    try {
      parsed = JSON.parse(data)
    } catch (error) {
      if (error instanceof SyntaxError) continue
      throw error
    }
    const delta = sseDelta.safeParse(parsed)
    if (!delta.success) continue
    const value = delta.data
    if (
      value.type === 'response.output_text.delta' &&
      typeof value.delta === 'string'
    ) {
      output.push(value.delta)
    } else if (
      value.type === 'content_block_delta' &&
      typeof value.delta === 'object'
    ) {
      if (value.delta.text) output.push(value.delta.text)
    } else if (value.choices) {
      for (const choice of value.choices) {
        if (choice.delta?.content) output.push(choice.delta.content)
        if (choice.text) output.push(choice.text)
      }
    } else if (value.candidates) {
      for (const candidate of value.candidates) {
        for (const part of candidate.content?.parts ?? []) {
          if (part.text && !part.thought) output.push(part.text)
        }
      }
    }
  }
  return output.join('')
}

const sseDelta = z.object({
  type: z.string().optional(),
  delta: z
    .union([z.string(), z.object({ text: z.string().optional() })])
    .optional(),
  choices: z
    .array(
      z.object({
        delta: z.object({ content: z.string().nullish() }).optional(),
        text: z.string().nullish(),
      })
    )
    .optional(),
  candidates: z
    .array(
      z.object({
        content: z
          .object({
            parts: z
              .array(
                z.object({
                  text: z.string().nullish(),
                  thought: z.boolean().optional(),
                })
              )
              .optional(),
          })
          .nullish(),
      })
    )
    .optional(),
})

export function formatPayloadJson(body: string): string | null {
  try {
    const data: unknown = JSON.parse(body)
    const formatted = JSON.stringify(data, null, 2)
    return formatted.length <= 512 * 1024 ? formatted : null
  } catch (error) {
    if (error instanceof SyntaxError || error instanceof RangeError) return null
    throw error
  }
}
