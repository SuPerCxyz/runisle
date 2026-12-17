import { useState } from 'react'
import { format } from 'date-fns'
import { enUS, zhCN } from 'react-day-picker/locale'
import { Calendar as CalendarIcon, X } from 'lucide-react'
import { usePreferences } from '@/lib/context'
import { Button } from './ui/button'
import { Calendar } from './ui/calendar'
import { Input } from './ui/input'
import { Popover, PopoverContent, PopoverTrigger } from './ui/popover'

// Preserve local wall time and second precision for the existing API conversions.
export function DatePicker({ id, value, onValueChange, step = 60, required }: {
  id?: string; value: string; onValueChange: (value: string) => void; step?: number; required?: boolean
}) {
  const { language, t } = usePreferences()
  const [open, setOpen] = useState(false)
  const selected = value ? new Date(value) : undefined
  const time = value.split('T')[1]
  return (
    <div className='flex min-w-0 flex-wrap items-center gap-2'>
      <Popover open={open} onOpenChange={setOpen}>
        <PopoverTrigger asChild>
          <Button id={id} type='button' variant='outline' data-empty={!selected}
            className='min-w-36 flex-1 justify-start text-start font-normal data-[empty=true]:text-muted-foreground'>
            {selected ? format(selected, 'yyyy-MM-dd') : t('选择日期', 'Pick a date')}
            <CalendarIcon className='ms-auto size-4' />
          </Button>
        </PopoverTrigger>
        <PopoverContent className='w-auto p-0' align='start'>
          <Calendar mode='single' selected={selected} defaultMonth={selected}
            locale={language === 'zh-CN' ? zhCN : enUS} autoFocus
            onSelect={(day) => {
              if (day) onValueChange(format(day, 'yyyy-MM-dd') + 'T' + (time || format(new Date(), step === 1 ? 'HH:mm:ss' : 'HH:mm')))
              setOpen(false)
            }} />
        </PopoverContent>
      </Popover>
      <Input type='time' step={step} value={time ?? ''} required={required || !!value} disabled={!selected}
        aria-label={t('本地时间', 'Local time')} className='w-auto min-w-0 tabular-nums'
        onChange={(e) => onValueChange(e.target.value ? value.split('T')[0] + 'T' + e.target.value : '')} />
      {value && <Button type='button' size='icon' variant='ghost' aria-label={t('清除日期和时间', 'Clear date and time')}
        onClick={() => onValueChange('')}><X /></Button>}
    </div>
  )
}
