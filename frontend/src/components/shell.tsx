import { Suspense, useEffect, useState } from 'react'
import { Outlet } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { useApi, usePreferences } from '@/lib/context'
import { resource, type Tenant } from '@/lib/api'
import { LayoutProvider, useLayout } from '@/context/layout-provider'
import { Header } from './layout/header'
import { Main } from './layout/main'
import { NavGroup } from './layout/nav-group'
import { NavUser, type AccountActions } from './layout/nav-user'
import { TeamSwitcher } from './layout/team-switcher'
import { useNavigation } from './layout/navigation'
import { ThemeSwitch } from './theme-switch'
import { ConfigDrawer } from './config-drawer'
import { Search } from './search'
import { CommandMenu } from './command-menu'
import { ConfirmDialog } from './confirm-dialog'
import { Button } from './ui/button'
import { Toaster } from './ui/sonner'
import {
  Sidebar, SidebarContent, SidebarFooter, SidebarHeader, SidebarInset,
  SidebarProvider, SidebarRail,
} from './ui/sidebar'

export function PreferencesActions() {
  const { language, setLanguage, t } = usePreferences()
  return <>
    <ThemeSwitch />
    <Button type='button' variant='ghost' size='icon' className='rounded-full text-xs'
      aria-label={t('切换至英文', 'Switch to Chinese')} onClick={() => setLanguage(language === 'en' ? 'zh-CN' : 'en')}>
      {language === 'en' ? '中文' : 'EN'}
    </Button>
  </>
}

export function ConsoleShell(actions: AccountActions) {
  return <LayoutProvider><SidebarProvider><AuthenticatedLayout {...actions} /></SidebarProvider></LayoutProvider>
}

function AuthenticatedLayout(actions: AccountActions) {
  const { actor, api } = useApi()
  const { t } = usePreferences()
  const { collapsible, variant } = useLayout()
  const groups = useNavigation()
  const [search, setSearch] = useState(false)
  const [confirm, setConfirm] = useState(false)
  const tenant = useQuery({
    queryKey: ['tenant', actor.tenant_id],
    queryFn: ({ signal }) => api.read<Tenant>(resource('tenants', actor.tenant_id), signal),
  })
  useEffect(() => {
    const down = (e: KeyboardEvent) => {
      if (e.isComposing || e.defaultPrevented || (!search && document.querySelector('[role=dialog],[role=alertdialog]'))) return
      if (e.key.toLowerCase() === 'k' && (e.metaKey || e.ctrlKey)) {
        e.preventDefault()
        setSearch((open) => !open)
      }
    }
    document.addEventListener('keydown', down)
    return () => document.removeEventListener('keydown', down)
  }, [search])
  const account = { ...actions, logout: () => setConfirm(true) }
  return <>
    <a href='#console-content' className='sr-only focus:not-sr-only focus:fixed focus:start-2 focus:top-2 focus:z-[60] focus:bg-background focus:p-3'>
      {t('跳转到主内容', 'Skip to main content')}
    </a>
    <Sidebar collapsible={collapsible} variant={variant}>
      <SidebarHeader><TeamSwitcher tenant={tenant.data?.name ?? actor.tenant_id} /></SidebarHeader>
      <SidebarContent>{groups.map((group) => <NavGroup key={group.title} {...group} />)}</SidebarContent>
      <SidebarFooter><NavUser {...account} /></SidebarFooter>
      <SidebarRail />
    </Sidebar>
    <SidebarInset className='@container/content min-w-0'>
      <Header fixed className='bg-background/95'>
        <span className='me-auto hidden max-w-64 truncate text-sm font-medium lg:block'>{tenant.data?.name ?? actor.tenant_id}</span>
        <Search data-command-trigger placeholder={t('搜索', 'Search')} className='ms-auto min-w-0' onClick={() => setSearch(true)} />
        <div className='flex shrink-0 items-center gap-0.5 sm:gap-1'>
          <PreferencesActions /><ConfigDrawer /><NavUser compact {...account} />
        </div>
      </Header>
      <Main id='console-content' tabIndex={-1} fluid className='min-w-0 outline-none'>
        <Suspense fallback={<div role='status'>{t('正在加载页面', 'Loading page')}</div>}><Outlet /></Suspense>
      </Main>
    </SidebarInset>
    <CommandMenu groups={groups} open={search} setOpen={setSearch} />
    <SignOutDialog open={confirm} onOpenChange={setConfirm} logout={actions.logout} />
    <Toaster />
  </>
}

export function SignOutDialog({ open, onOpenChange, logout }: {
  open: boolean; onOpenChange: (open: boolean) => void; logout: () => void
}) {
  const { t } = usePreferences()
  return <ConfirmDialog open={open} onOpenChange={onOpenChange} title={t('退出登录', 'Sign out')}
      onCloseAutoFocus={() => document.querySelector<HTMLButtonElement>('[data-sign-out-trigger]')?.focus()}
      desc={t('确定要退出当前账户吗？', 'Are you sure you want to sign out?')}
      cancelBtnText={t('取消', 'Cancel')} confirmText={t('退出登录', 'Sign out')} handleConfirm={logout} destructive />
}
