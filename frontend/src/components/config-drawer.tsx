import { type SVGProps } from 'react'
import { RadioGroup } from 'radix-ui'
import { CircleCheck, RotateCcw, Settings } from 'lucide-react'
import { IconLayoutCompact } from '@/assets/custom/icon-layout-compact'
import { IconLayoutDefault } from '@/assets/custom/icon-layout-default'
import { IconLayoutFull } from '@/assets/custom/icon-layout-full'
import { IconSidebarFloating } from '@/assets/custom/icon-sidebar-floating'
import { IconSidebarInset } from '@/assets/custom/icon-sidebar-inset'
import { IconSidebarSidebar } from '@/assets/custom/icon-sidebar-sidebar'
import { IconThemeDark } from '@/assets/custom/icon-theme-dark'
import { IconThemeLight } from '@/assets/custom/icon-theme-light'
import { IconThemeSystem } from '@/assets/custom/icon-theme-system'
import { cn } from '@/lib/utils'
import { type Collapsible, useLayout } from '@/context/layout-provider'
import { usePreferences } from '@/lib/context'
import { Button } from '@/components/ui/button'
import {
  Sheet,
  SheetContent,
  SheetDescription,
  SheetFooter,
  SheetHeader,
  SheetTitle,
  SheetTrigger,
} from '@/components/ui/sheet'
import templateLicense from '../../LICENSE.shadcn-admin.txt?raw'
import interLicense from '../../LICENSE.inter.txt?raw'
import manropeLicense from '../../LICENSE.manrope.txt?raw'
import shadcnLicense from '../../LICENSE.shadcn.md?raw'
import { Disclosure } from './disclosure'
import { useSidebar } from './ui/sidebar'

const { Root: Radio, Item } = RadioGroup

export function ConfigDrawer() {
  const { setOpen } = useSidebar()
  const { t, setTheme } = usePreferences()
  const { resetLayout } = useLayout()

  const handleReset = () => {
    setOpen(true)
    setTheme('light')
    resetLayout()
  }

  return (
    <Sheet>
      <SheetTrigger asChild>
        <Button
          size='icon'
          variant='ghost'
          aria-label={t('打开外观设置', 'Open theme settings')}
          className='rounded-full'
        >
          <Settings aria-hidden='true' />
        </Button>
      </SheetTrigger>
      <SheetContent className='flex flex-col'>
        <SheetHeader className='pb-0 text-start'>
          <SheetTitle>{t('外观设置', 'Theme Settings')}</SheetTitle>
          <SheetDescription>
            {t('调整管理台的主题和布局。', 'Adjust the appearance and layout to suit your preferences.')}
          </SheetDescription>
        </SheetHeader>
        <div className='space-y-6 overflow-y-auto px-4'>
          <ThemeConfig />
          <SidebarConfig />
          <LayoutConfig />
          <Disclosure title={t('第三方许可', 'Third-party licenses')}>
            <pre className='text-xs whitespace-pre-wrap wrap-anywhere'>{[templateLicense, shadcnLicense, interLicense, manropeLicense].join('\n\n')}</pre>
          </Disclosure>
        </div>
        <SheetFooter className='gap-2'>
          <Button
            variant='destructive'
            onClick={handleReset}
            aria-label={t('恢复默认设置', 'Reset all settings to default values')}
          >
            {t('恢复默认', 'Reset')}
          </Button>
        </SheetFooter>
      </SheetContent>
    </Sheet>
  )
}

function SectionTitle({
  title,
  showReset = false,
  onReset,
  resetAriaLabel,
  className,
}: {
  title: string
  showReset?: boolean
  onReset?: () => void
  /** Shown on the small per-section reset (RotateCcw) for accessibility and tests. */
  resetAriaLabel?: string
  className?: string
}) {
  return (
    <div
      className={cn(
        'mb-2 flex items-center gap-2 text-sm font-semibold text-muted-foreground',
        className
      )}
    >
      {title}
      {showReset && onReset && (
        <Button
          type='button'
          size='icon'
          variant='secondary'
          className='size-4 rounded-full'
          onClick={onReset}
          aria-label={resetAriaLabel}
        >
          <RotateCcw className='size-3' />
        </Button>
      )}
    </div>
  )
}

function RadioGroupItem({
  item,
  isTheme = false,
}: {
  item: {
    value: string
    label: string
    icon: (props: SVGProps<SVGSVGElement>) => React.ReactElement
  }
  isTheme?: boolean
}) {
  return (
    <Item
      value={item.value}
      className={cn('group outline-none', 'transition duration-200 ease-in')}
      aria-label={item.label}
      aria-describedby={`${item.value}-description`}
    >
      <div
        className={cn(
          'relative rounded-[6px] ring-[1px] ring-border',
          'group-data-[state=checked]:shadow-2xl group-data-[state=checked]:ring-primary',
          'group-focus-visible:ring-2'
        )}
        role='img'
        aria-hidden='true'
      >
        <CircleCheck
          className={cn(
            'size-6 fill-primary stroke-white',
            'group-data-[state=unchecked]:hidden',
            'absolute top-0 right-0 translate-x-1/2 -translate-y-1/2'
          )}
          aria-hidden='true'
        />
        <item.icon
          className={cn(
            !isTheme &&
              'fill-primary stroke-primary group-data-[state=unchecked]:fill-muted-foreground group-data-[state=unchecked]:stroke-muted-foreground'
          )}
          aria-hidden='true'
        />
      </div>
      <div
        className='mt-1 text-xs'
        id={`${item.value}-description`}
        aria-live='polite'
      >
        {item.label}
      </div>
    </Item>
  )
}

function ThemeConfig() {
  const { theme, setTheme, t } = usePreferences()
  const defaultTheme = 'light'
  return (
    <div>
      <SectionTitle
        title={t('主题', 'Theme')}
        showReset={theme !== defaultTheme}
        onReset={() => setTheme(defaultTheme)}
        resetAriaLabel={t('重置主题', 'Reset theme preference to default')}
      />
      <Radio
        value={theme}
        onValueChange={(v) => setTheme(v as typeof theme)}
        className='grid w-full max-w-md grid-cols-3 gap-4'
        aria-label={t('选择主题', 'Select theme preference')}
        aria-describedby='theme-description'
      >
        {[
          {
            value: 'system',
            label: t('跟随系统', 'System'),
            icon: IconThemeSystem,
          },
          {
            value: 'light',
            label: t('浅色', 'Light'),
            icon: IconThemeLight,
          },
          {
            value: 'dark',
            label: t('深色', 'Dark'),
            icon: IconThemeDark,
          },
        ].map((item) => (
          <RadioGroupItem key={item.value} item={item} isTheme />
        ))}
      </Radio>
      <div id='theme-description' className='sr-only'>
        {t('跟随系统、浅色或深色', 'Choose between system preference, light mode, or dark mode')}
      </div>
    </div>
  )
}

function SidebarConfig() {
  const { t } = usePreferences()
  const { defaultVariant, variant, setVariant } = useLayout()
  return (
    <div className='max-md:hidden'>
      <SectionTitle
        title={t('侧边栏', 'Sidebar')}
        showReset={defaultVariant !== variant}
        onReset={() => setVariant(defaultVariant)}
        resetAriaLabel={t('重置侧边栏', 'Reset sidebar style to default')}
      />
      <Radio
        value={variant}
        onValueChange={setVariant}
        className='grid w-full max-w-md grid-cols-3 gap-4'
        aria-label={t('选择侧边栏样式', 'Select sidebar style')}
        aria-describedby='sidebar-description'
      >
        {[
          {
            value: 'inset',
            label: t('内嵌', 'Inset'),
            icon: IconSidebarInset,
          },
          {
            value: 'floating',
            label: t('浮动', 'Floating'),
            icon: IconSidebarFloating,
          },
          {
            value: 'sidebar',
            label: t('侧边栏', 'Sidebar'),
            icon: IconSidebarSidebar,
          },
        ].map((item) => (
          <RadioGroupItem key={item.value} item={item} />
        ))}
      </Radio>
      <div id='sidebar-description' className='sr-only'>
        {t('内嵌、浮动或标准侧边栏', 'Choose between inset, floating, or standard sidebar layout')}
      </div>
    </div>
  )
}

function LayoutConfig() {
  const { t } = usePreferences()
  const { open, setOpen } = useSidebar()
  const { defaultCollapsible, collapsible, setCollapsible } = useLayout()

  const radioState = open ? 'default' : collapsible

  return (
    <div className='max-md:hidden'>
      <SectionTitle
        title={t('布局', 'Layout')}
        showReset={radioState !== 'default'}
        onReset={() => {
          setOpen(true)
          setCollapsible(defaultCollapsible)
        }}
        resetAriaLabel={t('重置布局', 'Reset layout options to default')}
      />
      <Radio
        value={radioState}
        onValueChange={(v) => {
          if (v === 'default') {
            setOpen(true)
            return
          }
          setOpen(false)
          setCollapsible(v as Collapsible)
        }}
        className='grid w-full max-w-md grid-cols-3 gap-4'
        aria-label={t('选择布局', 'Select layout style')}
        aria-describedby='layout-description'
      >
        {[
          {
            value: 'default',
            label: t('默认', 'Default'),
            icon: IconLayoutDefault,
          },
          {
            value: 'icon',
            label: t('紧凑', 'Compact'),
            icon: IconLayoutCompact,
          },
          {
            value: 'offcanvas',
            label: t('全宽', 'Full layout'),
            icon: IconLayoutFull,
          },
        ].map((item) => (
          <RadioGroupItem key={item.value} item={item} />
        ))}
      </Radio>
      <div id='layout-description' className='sr-only'>
        {t('展开侧边栏、只显示图标或使用全宽布局', 'Choose between default expanded, compact icon-only, or full layout mode')}
      </div>
    </div>
  )
}

