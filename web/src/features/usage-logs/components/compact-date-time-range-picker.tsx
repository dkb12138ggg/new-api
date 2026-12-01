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
import { CalendarDays } from 'lucide-react'
import { useMemo, useState } from 'react'
import { useTranslation } from 'react-i18next'

import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import {
  Popover,
  PopoverContent,
  PopoverTrigger,
} from '@/components/ui/popover'
import dayjs from '@/lib/dayjs'
import { formatDateStr } from '@/lib/format'
import { cn } from '@/lib/utils'

type DateTimeRange = { start?: Date; end?: Date }

interface CompactDateTimeRangePickerProps {
  start?: Date
  end?: Date
  onChange: (range: DateTimeRange) => void
  className?: string
  dateOnly?: boolean
  validateRange?: (range: DateTimeRange) => string | undefined
}

function toInputValue(date: Date | undefined, dateOnly: boolean): string {
  if (!date) return ''
  return dateOnly
    ? formatDateStr(date)
    : dayjs(date).format('YYYY-MM-DDTHH:mm:ss')
}

function fromInputValue(value: string, dateOnly: boolean): Date | undefined {
  if (!value) return undefined
  const date = new Date(dateOnly ? `${value}T12:00:00` : value)
  if (Number.isNaN(date.getTime())) return undefined
  if (dateOnly && formatDateStr(date) !== value) return undefined
  return date
}

export function CompactDateTimeRangePicker({
  start,
  end,
  onChange,
  className,
  dateOnly = false,
  validateRange,
}: CompactDateTimeRangePickerProps) {
  const { t } = useTranslation()
  const [open, setOpen] = useState(false)
  const [draftStart, setDraftStart] = useState(toInputValue(start, dateOnly))
  const [draftEnd, setDraftEnd] = useState(toInputValue(end, dateOnly))
  const [error, setError] = useState<string>()
  const startLabel = dateOnly ? t('Start Date') : t('Start Time')
  const endLabel = dateOnly ? t('End Date') : t('End Time')

  const label = useMemo(() => {
    if (!start && !end) return t('Date Range')
    if (dateOnly) {
      return `${toInputValue(start, true) || '-'} ~ ${toInputValue(end, true) || '-'}`
    }
    const startText = start ? dayjs(start).format('YYYY-MM-DD HH:mm:ss') : '-'
    const endText = end ? dayjs(end).format('YYYY-MM-DD HH:mm:ss') : '-'
    return `${startText} ~ ${endText}`
  }, [dateOnly, end, start, t])

  const mobileLabel = useMemo(() => {
    if (dateOnly || !start || !end) return label
    if (dayjs(start).isSame(end, 'day')) {
      return `${dayjs(start).format('MM/DD HH:mm:ss')}–${dayjs(end).format('HH:mm:ss')}`
    }
    return label
  }, [dateOnly, start, end, label])

  const handleOpenChange = (nextOpen: boolean) => {
    if (nextOpen) {
      setDraftStart(toInputValue(start, dateOnly))
      setDraftEnd(toInputValue(end, dateOnly))
      setError(undefined)
    }
    setOpen(nextOpen)
  }

  const applyRange = (range: DateTimeRange) => {
    const message = validateRange?.(range)
    if (message) {
      setError(message)
      return
    }
    onChange(range)
    setOpen(false)
  }

  const applyPreset = (kind: 'today' | '7d' | 'week' | '30d' | 'month') => {
    const now = dayjs()
    const presets = {
      today: {
        start: now.startOf('day').toDate(),
        end: now.endOf('day').toDate(),
      },
      '7d': {
        start: now.subtract(6, 'day').startOf('day').toDate(),
        end: now.endOf('day').toDate(),
      },
      week: {
        start: (dateOnly
          ? now.subtract((now.day() + 6) % 7, 'day').startOf('day')
          : now.startOf('week')
        ).toDate(),
        end: (dateOnly ? now.endOf('day') : now.endOf('week')).toDate(),
      },
      '30d': {
        start: now.subtract(29, 'day').startOf('day').toDate(),
        end: now.endOf('day').toDate(),
      },
      month: {
        start: now.startOf('month').toDate(),
        end: (dateOnly ? now.endOf('day') : now.endOf('month')).toDate(),
      },
    }
    const range = presets[kind]
    setDraftStart(toInputValue(range.start, dateOnly))
    setDraftEnd(toInputValue(range.end, dateOnly))
    applyRange(range)
  }

  return (
    <Popover open={open} onOpenChange={handleOpenChange}>
      <PopoverTrigger
        render={
          <Button
            type='button'
            variant='outline'
            aria-label={dateOnly ? `${t('Date Range')} ${label}` : label}
            className={cn(
              'w-full justify-start gap-2 px-2.5 text-sm leading-5 font-normal tabular-nums',
              !start && !end && 'text-muted-foreground',
              className
            )}
          />
        }
      >
        <CalendarDays className='text-muted-foreground size-4 shrink-0' />
        <span className='hidden truncate sm:block'>{label}</span>
        <span className='min-w-0 [overflow-wrap:anywhere] whitespace-normal sm:hidden'>
          {mobileLabel}
        </span>
      </PopoverTrigger>
      <PopoverContent
        align='start'
        className='w-[min(520px,calc(100vw-2rem))] p-3'
      >
        <div className='space-y-3'>
          <div className='grid gap-2 sm:grid-cols-[1fr_auto_1fr] sm:items-end'>
            <div className='space-y-1.5'>
              <div className='text-muted-foreground text-xs'>{startLabel}</div>
              <Input
                type={dateOnly ? 'date' : 'datetime-local'}
                step={dateOnly ? undefined : 1}
                value={draftStart}
                aria-label={startLabel}
                aria-invalid={!!error || undefined}
                onChange={(e) => {
                  setDraftStart(e.target.value)
                  setError(undefined)
                }}
                className='h-8 text-sm leading-5 tabular-nums'
              />
            </div>
            <span className='text-muted-foreground hidden pb-2 text-xs sm:block'>
              ~
            </span>
            <div className='space-y-1.5'>
              <div className='text-muted-foreground text-xs'>{endLabel}</div>
              <Input
                type={dateOnly ? 'date' : 'datetime-local'}
                step={dateOnly ? undefined : 1}
                value={draftEnd}
                aria-label={endLabel}
                aria-invalid={!!error || undefined}
                onChange={(e) => {
                  setDraftEnd(e.target.value)
                  setError(undefined)
                }}
                className='h-8 text-sm leading-5 tabular-nums'
              />
            </div>
          </div>

          {error && (
            <p role='alert' className='text-destructive text-xs'>
              {error}
            </p>
          )}

          <div className='flex flex-wrap gap-1.5'>
            <Button
              type='button'
              variant='secondary'
              size='sm'
              className='h-7 flex-1 px-2 text-xs'
              onClick={() => applyPreset('today')}
            >
              {t('Today')}
            </Button>
            <Button
              type='button'
              variant='secondary'
              size='sm'
              className='h-7 flex-1 px-2 text-xs'
              onClick={() => applyPreset('7d')}
            >
              {t('7 Days')}
            </Button>
            <Button
              type='button'
              variant='secondary'
              size='sm'
              className='h-7 flex-1 px-2 text-xs'
              onClick={() => applyPreset('week')}
            >
              {t('This week')}
            </Button>
            <Button
              type='button'
              variant='secondary'
              size='sm'
              className='h-7 flex-1 px-2 text-xs'
              onClick={() => applyPreset('30d')}
            >
              {t('30 Days')}
            </Button>
            <Button
              type='button'
              variant='secondary'
              size='sm'
              className='h-7 flex-1 px-2 text-xs'
              onClick={() => applyPreset('month')}
            >
              {t('Current month')}
            </Button>
          </div>

          <div className='flex justify-end'>
            <Button
              size='sm'
              className='h-8'
              onClick={() =>
                applyRange({
                  start: fromInputValue(draftStart, dateOnly),
                  end: fromInputValue(draftEnd, dateOnly),
                })
              }
            >
              {t('Confirm')}
            </Button>
          </div>
        </div>
      </PopoverContent>
    </Popover>
  )
}
