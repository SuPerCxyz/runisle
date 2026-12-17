import { ChevronDown } from 'lucide-react'
import type { ReactNode } from 'react'
import { Collapsible, CollapsibleContent, CollapsibleTrigger } from './ui/collapsible'

export function Disclosure({ title, children, className, dynamic }: { title: ReactNode; children: ReactNode; className?: string; dynamic?: boolean }) {
  return <Collapsible className={className}>
    <CollapsibleTrigger className='group flex w-full items-center justify-between gap-2 text-start text-sm font-medium'>
      <span>{title}</span>
      <ChevronDown className='size-4 transition-transform duration-200 group-data-[state=open]:rotate-180' />
    </CollapsibleTrigger>
    {/* Forms can gain fields while opening. Avoid clipping their focus targets. */}
    <CollapsibleContent className={dynamic ? 'motion-safe:animate-in motion-safe:fade-in-0' : 'CollapsibleContent'}><div className='pt-3'>{children}</div></CollapsibleContent>
  </Collapsible>
}
