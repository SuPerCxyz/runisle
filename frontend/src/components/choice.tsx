import { Children, isValidElement, type ComponentProps, type ReactNode } from 'react'
import { cn } from '@/lib/utils'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from './ui/select'

// Prefix every option so the empty value remains a selectable filter reset.
export function ChoiceItem({ value, children, disabled }: {
  value?: string; children: ReactNode; disabled?: boolean
}) {
  return <SelectItem value={'v:' + (value ?? String(children))} disabled={disabled}>{children}</SelectItem>
}

type ChoiceProps = Pick<ComponentProps<'button'>, 'className' | 'children' | 'disabled' | 'id' | 'aria-label'> & {
  value: string; onValueChange: (value: string) => void; required?: boolean
}

export function Choice({ value, onValueChange, disabled, required, className, children, ...props }: ChoiceProps) {
  const emptyOption = Children.toArray(children).find((child) =>
    isValidElement<ComponentProps<typeof ChoiceItem>>(child) && child.props.value === '')
  const placeholder = isValidElement<ComponentProps<typeof ChoiceItem>>(emptyOption) ? emptyOption.props.children : '—'
  return <Select value={required && !value ? '' : 'v:' + value}
    onValueChange={(item) => { if (item.startsWith('v:')) onValueChange(item.slice(2)) }}
    disabled={disabled} required={required}>
    <SelectTrigger {...props} className={cn('min-w-0 max-w-full w-full', className)}>
      <SelectValue placeholder={placeholder} />
    </SelectTrigger>
    <SelectContent>{children}</SelectContent>
  </Select>
}
