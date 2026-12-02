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
import { useMutation, useQuery } from '@tanstack/react-query'
import { useEffect, useMemo, useRef, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { CopyButton } from '@/components/copy-button'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { Button } from '@/components/ui/button'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetHeader,
  SheetTitle,
  SheetTrigger,
} from '@/components/ui/sheet'
import { Tabs, TabsContent, TabsList, TabsTrigger } from '@/components/ui/tabs'
import { Toggle } from '@/components/ui/toggle'
import { handleServerError } from '@/lib/handle-server-error'
import { getServerErrorStatus } from '@/lib/server-error-message'

import {
  downloadPayload,
  formatPayloadJson,
  loadPayload,
  loadPayloadMetadata,
  mergeSseText,
  type PayloadLocation,
} from '../../lib/payload'

export function PayloadSheet(props: PayloadLocation) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  return (
    <Sheet open={open} onOpenChange={setOpen}>
      <SheetTrigger render={<Button variant='outline' size='sm' />}>
        {t('View archived payload')}
      </SheetTrigger>
      <SheetContent className='w-full sm:max-w-3xl'>
        <SheetHeader className='pr-24'>
          <SheetTitle>{t('Archived payload')}</SheetTitle>
          <SheetDescription>{props.requestId}</SheetDescription>
        </SheetHeader>
        {open && <PayloadPreview key={props.requestId} {...props} />}
      </SheetContent>
    </Sheet>
  )
}

function PayloadPreview(props: PayloadLocation) {
  const { t } = useTranslation()
  const [selectedPart, setPart] = useState<'request' | 'response'>('request')
  const [merged, setMerged] = useState(false)
  const [formatted, setFormatted] = useState(true)
  const queryKey = ['archive-payload', props.requestId, props.userId]
  const meta = useQuery({
    queryKey: [...queryKey, 'meta'],
    queryFn: ({ signal }) => loadPayloadMetadata(props, signal),
    gcTime: 0,
    retry: false,
    meta: { errorToast: false },
  })
  const part = meta.data?.websocket ? 'response' : selectedPart
  const skipped = meta.data?.[`${part}_skipped`]
  const empty = meta.data?.[`${part}_bytes`] === 0
  const encoded = Boolean(meta.data?.[`${part}_content_encoding`])
  const archiveTruncated = meta.data?.[`${part}_truncated`]
  const mediaType = meta.data?.[`${part}_content_type`]
    ?.split(';', 1)[0]
    ?.trim()
    .toLowerCase()
  const isSse = mediaType === 'text/event-stream'
  const preview = useQuery({
    queryKey: [...queryKey, part],
    queryFn: ({ signal }) => loadPayload(props, part, signal),
    gcTime: 0,
    retry: false,
    meta: { errorToast: false },
    enabled: Boolean(meta.data && !skipped && !empty && !encoded),
  })
  const abortDownload = useRef<AbortController | null>(null)
  useEffect(() => () => abortDownload.current?.abort(), [])
  const download = useMutation({
    mutationFn: async () => {
      const controller = new AbortController()
      abortDownload.current = controller
      try {
        await downloadPayload(props, part, controller.signal, encoded)
      } finally {
        abortDownload.current = null
      }
    },
    onError: (error) => {
      if (getServerErrorStatus(error) === 429) {
        handleServerError(error, undefined, { title: t('Too many requests') })
      } else {
        handleServerError(error, t('Download failed'))
      }
    },
  })
  const body = preview.data?.body ?? ''
  const isNdjson = mediaType === 'application/x-ndjson' || meta.data?.websocket
  const json = useMemo(
    () =>
      isSse || isNdjson || archiveTruncated || preview.data?.truncated
        ? null
        : formatPayloadJson(body),
    [isSse, isNdjson, archiveTruncated, preview.data?.truncated, body]
  )
  const sseText = useMemo(
    () => (isSse && merged ? mergeSseText(body) : body),
    [isSse, merged, body]
  )
  const display = formatted && json !== null ? json : sseText
  const loading = meta.isFetching || preview.isFetching
  const unavailable =
    meta.isError ||
    preview.isError ||
    meta.data === null ||
    preview.data === null
  const rateLimited = getServerErrorStatus(meta.error ?? preview.error) === 429
  const downloadable = !skipped && !empty && (encoded || !!preview.data)

  return (
    <Tabs
      className='min-h-0 flex-1 gap-3 px-4 pb-4'
      value={part}
      onValueChange={(value) => {
        if (value === 'request' || value === 'response') setPart(value)
      }}
    >
      <div className='flex flex-wrap items-center justify-between gap-2'>
        <TabsList aria-label={t('Archived payload')}>
          {!meta.data?.websocket && (
            <TabsTrigger value='request'>{t('Request')}</TabsTrigger>
          )}
          <TabsTrigger value='response'>
            {meta.data?.websocket ? 'WebSocket' : t('Response')}
          </TabsTrigger>
        </TabsList>
        {downloadable && (
          <div className='flex items-center gap-2'>
            {preview.data && isSse && (
              <Toggle
                variant='outline'
                size='sm'
                pressed={merged}
                onPressedChange={setMerged}
              >
                {t('Merged text')}
              </Toggle>
            )}
            {preview.data && json !== null && json !== body && (
              <Toggle
                variant='outline'
                size='sm'
                pressed={formatted}
                onPressedChange={setFormatted}
              >
                {t('Format JSON')}
              </Toggle>
            )}
            {preview.data && <CopyButton value={display} />}
            <Button
              variant='outline'
              size='sm'
              disabled={download.isPending}
              onClick={() => download.mutate()}
            >
              {t('Download')}
            </Button>
          </div>
        )}
      </div>
      <TabsContent value={part} className='flex min-h-0 flex-col gap-2'>
        {loading && <LoadingState />}
        {unavailable && (
          <ErrorState
            title={
              rateLimited
                ? t('Too many requests')
                : t('Payload archive unavailable')
            }
          />
        )}
        {skipped && <EmptyState title={t('Payload body was skipped')} />}
        {!skipped && empty && <EmptyState title={t('Payload body is empty')} />}
        {!skipped && !empty && encoded && (
          <EmptyState title={t('Download the encoded payload to view it')} />
        )}
        {archiveTruncated && (
          <p role='status' className='text-muted-foreground text-sm'>
            {t('Archived body was truncated')}
          </p>
        )}
        {preview.data && (
          <>
            {preview.data.truncated && (
              <p role='status' className='text-muted-foreground text-sm'>
                {t('Preview truncated. Download the full archive.')}
              </p>
            )}
            <pre
              tabIndex={0}
              className='bg-muted/50 min-h-0 flex-1 overflow-auto rounded-md border p-3 text-xs wrap-anywhere whitespace-pre-wrap'
            >
              {display}
            </pre>
          </>
        )}
      </TabsContent>
    </Tabs>
  )
}
