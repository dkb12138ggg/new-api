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
import {
  ArrowDownToLine,
  ArrowUpFromLine,
  BarChart3,
  Database,
} from 'lucide-react'
import { lazy, Suspense, useCallback, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { z } from 'zod'

import { StaticDataTable } from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { SectionPageLayout } from '@/components/layout'
import { LoadingState } from '@/components/loading-state'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { PanelWrapper } from '@/features/dashboard/components/ui/panel-wrapper'
import { StatCard } from '@/features/dashboard/components/ui/stat-card'
import { CompactDateTimeRangePicker } from '@/features/usage-logs/components/compact-date-time-range-picker'
import { useStatus } from '@/hooks/use-status'
import { toIntlLocale } from '@/i18n/languages'
import { api } from '@/lib/api'
import dayjs from '@/lib/dayjs'
import { formatDateStr, formatNumber } from '@/lib/format'
import { ROLE } from '@/lib/roles'
import { requireServerSuccess } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

import { TokenUsageByKeyView, type TokenUsageByKey } from './by-key-view'

const TrendChart = lazy(() => import('./trend-chart'))
const dailyUsageSchema = z
  .array(
    z.object({
      date: z.iso.date(),
      input_tokens: z.int(),
      output_tokens: z.int(),
      cache_read_tokens: z.int().nonnegative(),
    })
  )
  .min(1)
const timezone = Intl.DateTimeFormat().resolvedOptions().timeZone

type DailyUsage = z.infer<typeof dailyUsageSchema>[number]
type UsagePeriod = {
  start: string
  end: string
  input: number
  output: number
  cacheRead: number
}

function groupUsage(data: DailyUsage[], weekly: boolean): UsagePeriod[] {
  const periods: UsagePeriod[] = []
  for (const day of data) {
    // The server already returns local calendar dates. Use UTC only for date arithmetic.
    const previous = periods.at(-1)
    const startsPeriod = weekly
      ? new Date(day.date).getUTCDay() === 1
      : day.date.endsWith('-01')
    if (previous && !startsPeriod) {
      previous.end = day.date
      previous.input += day.input_tokens
      previous.output += day.output_tokens
      previous.cacheRead += day.cache_read_tokens
    } else {
      periods.push({
        start: day.date,
        end: day.date,
        input: day.input_tokens,
        output: day.output_tokens,
        cacheRead: day.cache_read_tokens,
      })
    }
  }
  return periods
}

export function TokenUsage() {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [selection, setSelection] = useState<{ start: Date; end: Date }>()
  const [weekly, setWeekly] = useState(true)
  const [view, setView] = useState<'period' | 'key'>('period')
  const [selectedToken, setSelectedToken] = useState<TokenUsageByKey | null>(
    null
  )
  const { status, loading: statusLoading } = useStatus()
  const adminId = useAuthStore((s) => {
    const user = s.auth.user
    return user && user.role >= ROLE.ADMIN ? user.id : undefined
  })
  const maxDays = Math.max(1, status?.log_max_range_days ?? 365)
  const today = dayjs()
  const start =
    selection?.start ??
    today.subtract(Math.min(30, maxDays) - 1, 'day').toDate()
  const end = selection?.end ?? today.toDate()
  const startDate = formatDateStr(start)
  const endDate = formatDateStr(end)
  const usage = useQuery({
    queryKey: [
      'token-usage',
      adminId,
      startDate,
      endDate,
      timezone,
      selectedToken?.token_id,
    ],
    enabled: view === 'period' && adminId !== undefined && !statusLoading,
    queryFn: async ({ signal }) => {
      const { data } = await api.get('/api/log/token-usage', {
        params: {
          start_date: startDate,
          end_date: endDate,
          timezone,
          token_id: selectedToken?.token_id,
        },
        signal,
      })
      return dailyUsageSchema.parse(requireServerSuccess(data).data)
    },
  })
  const handleViewTrend = useCallback((token: TokenUsageByKey) => {
    setSelectedToken(token)
    setView('period')
  }, [])
  const periods = useMemo(
    () => groupUsage(usage.data ?? [], weekly),
    [usage.data, weekly]
  )
  const input = periods.reduce((sum, period) => sum + period.input, 0)
  const output = periods.reduce((sum, period) => sum + period.output, 0)
  const cacheRead = periods.reduce((sum, period) => sum + period.cacheRead, 0)
  const dateFormat = new Intl.DateTimeFormat(locale, {
    dateStyle: 'medium',
    timeZone: 'UTC',
  })
  const rangeLabel = (start: string, end: string) =>
    dateFormat.formatRange(new Date(start), new Date(end))
  const firstPeriod = periods.at(0)
  const lastPeriod = periods.at(-1)
  const metrics = [
    { title: t('Total Tokens'), value: input + output, icon: BarChart3 },
    { title: t('Input Tokens'), value: input, icon: ArrowDownToLine },
    { title: t('Output Tokens'), value: output, icon: ArrowUpFromLine },
    { title: t('Cache Read'), value: cacheRead, icon: Database },
  ]

  return (
    <SectionPageLayout stackActionsOnMobile>
      <SectionPageLayout.Title>{t('Token Usage')}</SectionPageLayout.Title>
      <SectionPageLayout.Actions>
        <ToggleGroup
          aria-label={t('Usage View')}
          size='sm'
          variant='outline'
          value={[view]}
          onValueChange={([value]) => {
            if (value === 'period' || value === 'key') setView(value)
          }}
        >
          <ToggleGroupItem value='period'>{t('By Period')}</ToggleGroupItem>
          <ToggleGroupItem value='key'>{t('By Key')}</ToggleGroupItem>
        </ToggleGroup>
        <CompactDateTimeRangePicker
          dateOnly
          start={start}
          end={end}
          validateRange={(range) => {
            if (!range.start || !range.end) return t('Invalid time range')
            const from = formatDateStr(range.start)
            const to = formatDateStr(range.end)
            if (from > to || to > today.format('YYYY-MM-DD')) {
              return t('Invalid time range')
            }
            const days = (Date.parse(to) - Date.parse(from)) / 86_400_000
            if (days > maxDays) {
              return t('The time range cannot exceed {{days}} days', {
                days: formatNumber(maxDays, locale),
              })
            }
          }}
          onChange={(range) => {
            if (range.start && range.end) {
              setSelection({ start: range.start, end: range.end })
            }
          }}
        />
        {view === 'period' && (
          <ToggleGroup
            aria-label={t('Period')}
            size='sm'
            variant='outline'
            value={[weekly ? 'weekly' : 'monthly']}
            onValueChange={([value]) => {
              if (value) setWeekly(value === 'weekly')
            }}
          >
            <ToggleGroupItem value='weekly'>{t('Weekly')}</ToggleGroupItem>
            <ToggleGroupItem value='monthly'>{t('Monthly')}</ToggleGroupItem>
          </ToggleGroup>
        )}
      </SectionPageLayout.Actions>
      <SectionPageLayout.Content>
        {view === 'key' ? (
          <TokenUsageByKeyView
            adminId={adminId}
            enabled={!statusLoading}
            startDate={startDate}
            endDate={endDate}
            timezone={timezone}
            locale={locale}
            onViewTrend={handleViewTrend}
          />
        ) : (
          <div className='space-y-4'>
            {selectedToken && (
              <div className='flex flex-wrap items-center gap-2'>
                <Badge variant='secondary'>
                  {t('Viewing trends for {{key}}', {
                    key:
                      selectedToken.token_id === 0
                        ? t('No Key / System')
                        : selectedToken.token_name,
                  })}
                </Badge>
                {selectedToken.key_masked && (
                  <code className='text-muted-foreground text-xs'>
                    {selectedToken.key_masked}
                  </code>
                )}
                <Button
                  variant='ghost'
                  size='sm'
                  onClick={() => setSelectedToken(null)}
                >
                  {t('Clear key filter')}
                </Button>
              </div>
            )}
            {usage.isPending && (
              <div role='status'>
                <LoadingState />
              </div>
            )}
            {usage.isError && (
              <ErrorState
                title={t('Failed to query statistics')}
                onRetry={() => void usage.refetch()}
              />
            )}
            {!usage.isError && firstPeriod && lastPeriod && (
              <div className='space-y-4'>
                <div className='bg-card grid divide-y rounded-xl border md:grid-cols-4 md:divide-x md:divide-y-0'>
                  {metrics.map((metric) => (
                    <div key={metric.title} className='min-w-0 p-3 sm:p-4'>
                      <StatCard
                        compactMobile
                        title={metric.title}
                        value={formatNumber(metric.value, locale)}
                        icon={metric.icon}
                        description={rangeLabel(
                          firstPeriod.start,
                          lastPeriod.end
                        )}
                      />
                    </div>
                  ))}
                </div>
                {input + output === 0 && cacheRead === 0 ? (
                  <EmptyState bordered title={t('No token usage recorded')} />
                ) : (
                  <>
                    <PanelWrapper
                      title={t('Usage Trend')}
                      description={
                        weekly
                          ? t('Weeks start on Monday · {{timezone}}', {
                              timezone,
                            })
                          : timezone
                      }
                    >
                      <Suspense
                        fallback={<LoadingState className='h-64 sm:h-80' />}
                      >
                        <TrendChart periods={periods} weekly={weekly} />
                      </Suspense>
                    </PanelWrapper>
                    <StaticDataTable
                      data={[...periods].reverse()}
                      getRowKey={(period) => period.start}
                      className='overflow-x-auto'
                      containerProps={{
                        tabIndex: 0,
                        role: 'region',
                        'aria-label': t('Token Usage'),
                      }}
                      tableClassName='[&_td:first-child_div]:whitespace-normal [&_th]:whitespace-normal'
                      tableProps={{
                        withContainer: false,
                        'aria-label': t('Token Usage'),
                      }}
                      columns={[
                        {
                          id: 'period',
                          header: t('Period'),
                          cell: (period) =>
                            rangeLabel(period.start, period.end),
                        },
                        {
                          id: 'input',
                          header: t('Input Tokens'),
                          className: 'text-right',
                          cellClassName: 'text-right tabular-nums',
                          cell: (period) => formatNumber(period.input, locale),
                        },
                        {
                          id: 'output',
                          header: t('Output Tokens'),
                          className: 'text-right',
                          cellClassName: 'text-right tabular-nums',
                          cell: (period) => formatNumber(period.output, locale),
                        },
                        {
                          id: 'cacheRead',
                          header: t('Cache Read'),
                          className: 'text-right',
                          cellClassName: 'text-right tabular-nums',
                          cell: (period) =>
                            formatNumber(period.cacheRead, locale),
                        },
                        {
                          id: 'total',
                          header: t('Total Tokens'),
                          className: 'text-right',
                          cellClassName:
                            'text-right font-semibold tabular-nums',
                          cell: (period) =>
                            formatNumber(period.input + period.output, locale),
                        },
                      ]}
                    />
                  </>
                )}
              </div>
            )}
          </div>
        )}
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
