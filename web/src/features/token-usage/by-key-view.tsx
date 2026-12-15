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
import { useQuery } from '@tanstack/react-query'
import type {
  ColumnDef,
  PaginationState,
  SortingState,
  Updater,
} from '@tanstack/react-table'
import { useCallback, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { z } from 'zod'

import {
  DataTableColumnHeader,
  DataTablePage,
  useDataTable,
} from '@/components/data-table'
import { ErrorState } from '@/components/error-state'
import { LoadingState } from '@/components/loading-state'
import { StatusBadge } from '@/components/status-badge'
import { Button } from '@/components/ui/button'
import { api } from '@/lib/api'
import { formatNumber } from '@/lib/format'
import { requireServerSuccess } from '@/lib/server-error-message'

const tokenUsageByKeySchema = z.object({
  token_id: z.int(),
  token_name: z.string(),
  key_masked: z.string(),
  deleted: z.boolean(),
  user_id: z.int(),
  username: z.string(),
  input_tokens: z.int(),
  output_tokens: z.int(),
  cache_read_tokens: z.int().nonnegative(),
  total_tokens: z.int(),
})
const tokenUsageByKeyPageSchema = z.object({
  page: z.int(),
  page_size: z.int(),
  total: z.int(),
  items: z.array(tokenUsageByKeySchema),
})

export type TokenUsageByKey = z.infer<typeof tokenUsageByKeySchema>

type TokenUsageByKeyViewProps = {
  adminId: number | undefined
  enabled: boolean
  startDate: string
  endDate: string
  timezone: string
  locale: string | undefined
  onViewTrend: (item: TokenUsageByKey) => void
}

export function TokenUsageByKeyView(props: TokenUsageByKeyViewProps) {
  const { t } = useTranslation()
  const locale = props.locale
  const onViewTrend = props.onViewTrend
  const [keyword, setKeyword] = useState('')
  const [sorting, setSorting] = useState<SortingState>([
    { id: 'total_tokens', desc: true },
  ])
  const [pagination, setPagination] = useState<PaginationState>({
    pageIndex: 0,
    pageSize: 20,
  })
  const sort = sorting[0] ?? { id: 'total_tokens', desc: true }
  const sortBy =
    sort.id === 'input_tokens' ||
    sort.id === 'output_tokens' ||
    sort.id === 'cache_read_tokens'
      ? sort.id
      : 'total_tokens'
  const usage = useQuery({
    queryKey: [
      'token-usage-by-key',
      props.adminId,
      props.startDate,
      props.endDate,
      props.timezone,
      pagination.pageIndex,
      pagination.pageSize,
      keyword,
      sortBy,
      sort.desc ? 'desc' : 'asc',
    ],
    enabled: props.enabled && props.adminId !== undefined,
    queryFn: async ({ signal }) => {
      const { data } = await api.get('/api/log/token-usage/by-key', {
        params: {
          start_date: props.startDate,
          end_date: props.endDate,
          timezone: props.timezone,
          p: pagination.pageIndex + 1,
          page_size: pagination.pageSize,
          keyword: keyword.trim() || undefined,
          sort_by: sortBy,
          sort_order: sort.desc ? 'desc' : 'asc',
        },
        signal,
      })
      return tokenUsageByKeyPageSchema.parse(requireServerSuccess(data).data)
    },
    placeholderData: (previousData) => previousData,
  })

  const onGlobalFilterChange = useCallback((updater: Updater<string>) => {
    setKeyword(updater)
    setPagination((previous) => ({ ...previous, pageIndex: 0 }))
  }, [])
  const onPaginationChange = useCallback(
    (updater: Updater<PaginationState>) => {
      setPagination((previous) =>
        typeof updater === 'function' ? updater(previous) : updater
      )
    },
    []
  )
  const onSortingChange = useCallback((updater: Updater<SortingState>) => {
    setSorting(updater)
    setPagination((previous) => ({ ...previous, pageIndex: 0 }))
  }, [])

  const columns = useMemo<ColumnDef<TokenUsageByKey>[]>(
    () => [
      {
        id: 'api_key',
        accessorKey: 'token_id',
        header: t('API Key'),
        enableSorting: false,
        meta: { mobileTitle: true },
        cell: ({ row }) => {
          const item = row.original
          const name =
            item.token_id === 0 ? t('No Key / System') : item.token_name
          return (
            <div className='min-w-[180px] space-y-1'>
              <div className='flex flex-wrap items-center gap-2'>
                <span className='font-medium'>{name || t('Unnamed key')}</span>
                {item.deleted && (
                  <StatusBadge
                    label={t('Deleted')}
                    variant='warning'
                    copyable={false}
                  />
                )}
              </div>
              {item.key_masked && (
                <code className='text-muted-foreground text-xs'>
                  {item.key_masked}
                </code>
              )}
            </div>
          )
        },
        size: 240,
      },
      {
        accessorKey: 'username',
        header: t('Username'),
        enableSorting: false,
        cell: ({ row }) => row.original.username || '—',
        size: 150,
      },
      {
        accessorKey: 'input_tokens',
        header: ({ column }) => (
          <DataTableColumnHeader
            column={column}
            title={t('Input Tokens')}
            className='justify-end'
          />
        ),
        cell: ({ row }) => formatNumber(row.original.input_tokens, locale),
        size: 150,
      },
      {
        accessorKey: 'output_tokens',
        header: ({ column }) => (
          <DataTableColumnHeader
            column={column}
            title={t('Output Tokens')}
            className='justify-end'
          />
        ),
        cell: ({ row }) => formatNumber(row.original.output_tokens, locale),
        size: 150,
      },
      {
        accessorKey: 'cache_read_tokens',
        header: ({ column }) => (
          <DataTableColumnHeader
            column={column}
            title={t('Cache Read')}
            className='justify-end'
          />
        ),
        cell: ({ row }) => formatNumber(row.original.cache_read_tokens, locale),
        size: 150,
      },
      {
        accessorKey: 'total_tokens',
        header: ({ column }) => (
          <DataTableColumnHeader
            column={column}
            title={t('Total Tokens')}
            className='justify-end'
          />
        ),
        cell: ({ row }) => (
          <span className='font-semibold tabular-nums'>
            {formatNumber(row.original.total_tokens, locale)}
          </span>
        ),
        size: 150,
      },
      {
        id: 'actions',
        header: t('Actions'),
        enableSorting: false,
        cell: ({ row }) => (
          <Button
            variant='outline'
            size='sm'
            onClick={() => onViewTrend(row.original)}
          >
            {t('View Trend')}
          </Button>
        ),
        size: 130,
      },
    ],
    [locale, onViewTrend, t]
  )

  const { table } = useDataTable({
    data: usage.data?.items ?? [],
    columns,
    getRowId: (row) => String(row.token_id),
    initialSorting: [{ id: 'total_tokens', desc: true }],
    sorting,
    onSortingChange,
    columnFilters: [],
    globalFilter: keyword,
    onGlobalFilterChange,
    pagination,
    onPaginationChange,
    manualFiltering: true,
    manualPagination: true,
    manualSorting: true,
    totalCount: usage.data?.total ?? 0,
  })

  if (usage.isPending && !usage.data) {
    return (
      <div role='status'>
        <LoadingState />
      </div>
    )
  }
  if (usage.isError) {
    return (
      <ErrorState
        title={t('Failed to query statistics')}
        onRetry={() => void usage.refetch()}
      />
    )
  }

  return (
    <DataTablePage
      table={table}
      columns={columns}
      isLoading={usage.isLoading}
      isFetching={usage.isFetching}
      emptyTitle={t('No token usage recorded')}
      emptyDescription={t('No token usage recorded for this date range.')}
      skeletonKeyPrefix='token-usage-by-key'
      applyHeaderSize
      paginationInFooter={false}
      toolbarProps={{
        searchPlaceholder: t(
          'Search by key name, username, or full API key...'
        ),
        searchDebounceMs: 400,
        hideViewOptions: true,
      }}
      getColumnClassName={(columnId) =>
        columnId === 'input_tokens' ||
        columnId === 'output_tokens' ||
        columnId === 'cache_read_tokens' ||
        columnId === 'total_tokens'
          ? 'text-right tabular-nums'
          : undefined
      }
    />
  )
}
