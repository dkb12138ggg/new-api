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
import { ArrowDownToLine, ArrowUpFromLine, BarChart3 } from 'lucide-react'
import { lazy, Suspense, useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'
import { z } from 'zod'

import { StaticDataTable } from '@/components/data-table'
import { EmptyState } from '@/components/empty-state'
import { ErrorState } from '@/components/error-state'
import { SectionPageLayout } from '@/components/layout'
import { LoadingState } from '@/components/loading-state'
import {
  Select,
  SelectContent,
  SelectItem,
  SelectTrigger,
  SelectValue,
} from '@/components/ui/select'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { PanelWrapper } from '@/features/dashboard/components/ui/panel-wrapper'
import { StatCard } from '@/features/dashboard/components/ui/stat-card'
import { useStatus } from '@/hooks/use-status'
import { toIntlLocale } from '@/i18n/languages'
import { api } from '@/lib/api'
import { formatNumber } from '@/lib/format'
import { requireServerSuccess } from '@/lib/server-error-message'
import { useAuthStore } from '@/stores/auth-store'

const TrendChart = lazy(() => import('./trend-chart'))
const dailyUsageSchema = z
  .array(
    z.object({
      date: z.iso.date(),
      input_tokens: z.int(),
      output_tokens: z.int(),
    })
  )
  .min(1)
const PRESETS = [7, 30, 90]
const timezone = Intl.DateTimeFormat().resolvedOptions().timeZone

type DailyUsage = z.infer<typeof dailyUsageSchema>[number]
type UsagePeriod = { start: string; end: string; input: number; output: number }

function groupUsage(data: DailyUsage[], weekly: boolean): UsagePeriod[] {
  const periods: UsagePeriod[] = []
  for (const day of data) {
    // The server already returns local calendar dates. Use UTC only for date arithmetic.
    const previous = periods.at(-1)
    if (weekly && previous && new Date(day.date).getUTCDay() !== 1) {
      previous.end = day.date
      previous.input += day.input_tokens
      previous.output += day.output_tokens
    } else {
      periods.push({
        start: day.date,
        end: day.date,
        input: day.input_tokens,
        output: day.output_tokens,
      })
    }
  }
  return periods
}

export function TokenUsage() {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const [selectedDays, setSelectedDays] = useState(30)
  const [weekly, setWeekly] = useState(false)
  const { status, loading: statusLoading } = useStatus()
  const userId = useAuthStore((s) => s.auth.user?.id)
  const maxDays = Math.max(1, status?.log_max_range_days ?? 90)
  const days = Math.min(selectedDays, maxDays)
  const options = [
    ...new Set(PRESETS.map((preset) => Math.min(preset, maxDays))),
  ].map((value) => ({
    value,
    label:
      value === 1
        ? t('Today')
        : t('Last {{days}} days', { days: formatNumber(value, locale) }),
  }))
  const usage = useQuery({
    queryKey: ['token-usage', userId, days, timezone],
    enabled: !!userId && !statusLoading,
    queryFn: async ({ signal }) => {
      const { data } = await api.get('/api/log/self/token-usage', {
        params: { days, timezone },
        signal,
      })
      return dailyUsageSchema.parse(requireServerSuccess(data).data)
    },
  })
  const periods = useMemo(
    () => groupUsage(usage.data ?? [], weekly),
    [usage.data, weekly]
  )
  const input = periods.reduce((sum, period) => sum + period.input, 0)
  const output = periods.reduce((sum, period) => sum + period.output, 0)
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
  ]

  return (
    <SectionPageLayout stackActionsOnMobile>
      <SectionPageLayout.Title>{t('Token Usage')}</SectionPageLayout.Title>
      <SectionPageLayout.Actions>
        <Select
          items={options}
          value={days}
          onValueChange={(value) => {
            if (value !== null) setSelectedDays(value)
          }}
        >
          <SelectTrigger aria-label={t('Date Range')}>
            <SelectValue />
          </SelectTrigger>
          <SelectContent align='end'>
            {options.map((option) => (
              <SelectItem key={option.value} value={option.value}>
                {option.label}
              </SelectItem>
            ))}
          </SelectContent>
        </Select>
        <ToggleGroup
          aria-label={t('Period')}
          size='sm'
          variant='outline'
          value={[weekly ? 'weekly' : 'daily']}
          onValueChange={([value]) => {
            if (value) setWeekly(value === 'weekly')
          }}
        >
          <ToggleGroupItem value='daily'>{t('Daily')}</ToggleGroupItem>
          <ToggleGroupItem value='weekly'>{t('Weekly')}</ToggleGroupItem>
        </ToggleGroup>
      </SectionPageLayout.Actions>
      <SectionPageLayout.Content>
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
            <div className='bg-card grid divide-y rounded-xl border sm:grid-cols-3 sm:divide-x sm:divide-y-0'>
              {metrics.map((metric) => (
                <div key={metric.title} className='min-w-0 p-3 sm:p-4'>
                  <StatCard
                    compactMobile
                    title={metric.title}
                    value={formatNumber(metric.value, locale)}
                    icon={metric.icon}
                    description={rangeLabel(firstPeriod.start, lastPeriod.end)}
                  />
                </div>
              ))}
            </div>
            {input + output === 0 ? (
              <EmptyState bordered title={t('No token usage recorded')} />
            ) : (
              <>
                <PanelWrapper
                  title={t('Usage Trend')}
                  description={
                    weekly
                      ? t('Weeks start on Monday · {{timezone}}', { timezone })
                      : timezone
                  }
                >
                  <Suspense
                    fallback={<LoadingState className='h-64 sm:h-80' />}
                  >
                    <TrendChart periods={periods} />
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
                      cell: (period) => rangeLabel(period.start, period.end),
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
                      id: 'total',
                      header: t('Total Tokens'),
                      className: 'text-right',
                      cellClassName: 'text-right font-semibold tabular-nums',
                      cell: (period) =>
                        formatNumber(period.input + period.output, locale),
                    },
                  ]}
                />
              </>
            )}
          </div>
        )}
      </SectionPageLayout.Content>
    </SectionPageLayout>
  )
}
