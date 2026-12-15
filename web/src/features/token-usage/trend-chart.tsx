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
import { VChart } from '@visactor/react-vchart'
import { useMemo } from 'react'
import { useTranslation } from 'react-i18next'

import { toIntlLocale } from '@/i18n/languages'
import { formatCompactNumber, formatNumber } from '@/lib/format'
import { useChartTheme } from '@/lib/use-chart-theme'
import { VCHART_OPTION } from '@/lib/vchart'

interface TrendChartProps {
  periods: { start: string; input: number; output: number; cacheRead: number }[]
  weekly: boolean
}

export default function TrendChart(props: TrendChartProps) {
  const { t, i18n } = useTranslation()
  const locale = toIntlLocale(i18n.resolvedLanguage || i18n.language)
  const input = t('Input Tokens')
  const output = t('Output Tokens')
  const cacheRead = t('Cache Read')
  const { resolvedTheme, themeReady } = useChartTheme()
  const spec = useMemo(() => {
    const formatter = new Intl.DateTimeFormat(locale, {
      month: 'short',
      day: props.weekly ? 'numeric' : undefined,
      year: props.weekly ? undefined : 'numeric',
      timeZone: 'UTC',
    })
    const values = props.periods.flatMap((period) => {
      const label = formatter.format(new Date(period.start))
      return [
        { label, series: input, tokens: period.input },
        { label, series: output, tokens: period.output },
        { label, series: cacheRead, tokens: period.cacheRead },
      ]
    })
    return {
      type: 'bar' as const,
      data: [{ values }],
      xField: ['label', 'series'],
      yField: 'tokens',
      seriesField: 'series',
      stack: false,
      animation: false,
      color: {
        type: 'ordinal',
        domain: [input, output, cacheRead],
        range: ['#527ee0', '#18a68c', '#e79932'],
      },
      legends: { visible: true, orient: 'top', position: 'start' },
      axes: [
        {
          orient: 'bottom',
          label: { autoHide: true },
          tick: { visible: false },
        },
        {
          orient: 'left',
          label: {
            formatMethod: (value: number | string) =>
              formatCompactNumber(Number(value), locale),
          },
        },
      ],
      tooltip: {
        dimension: {
          content: [
            {
              key: (datum: { series: string }) => datum.series,
              value: (datum: { tokens: number }) =>
                formatNumber(datum.tokens, locale),
            },
          ],
        },
      },
      theme: resolvedTheme === 'dark' ? 'dark' : 'light',
      background: 'transparent',
    }
  }, [
    input,
    output,
    cacheRead,
    locale,
    props.periods,
    props.weekly,
    resolvedTheme,
  ])

  return (
    <div aria-hidden='true' className='h-64 sm:h-80'>
      {themeReady && (
        <VChart key={resolvedTheme} spec={spec} option={VCHART_OPTION} />
      )}
    </div>
  )
}
