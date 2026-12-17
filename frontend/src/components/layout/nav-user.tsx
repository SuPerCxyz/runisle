import { ChevronsUpDown, FolderKey, KeyRound, LogOut, Settings2, Users } from 'lucide-react'
import { useNavigate } from 'react-router-dom'
import { useApi, usePreferences } from '@/lib/context'
import { Avatar, AvatarFallback } from '@/components/ui/avatar'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel,
  DropdownMenuSeparator, DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { SidebarMenu, SidebarMenuButton, SidebarMenuItem, useSidebar } from '@/components/ui/sidebar'

export type AccountActions = { logout: () => void; username?: string; changePassword: () => void }

export function NavUser({ username, logout, changePassword, compact }: AccountActions & { compact?: boolean }) {
  const { isMobile, setOpenMobile } = useSidebar()
  const { actor } = useApi()
  const { t } = usePreferences()
  const navigate = useNavigate()
  const title = username ?? actor.user_id
  const role = actor.role === 'admin' ? t('管理员', 'Administrator') : actor.role === 'member' ? t('成员', 'Member') : t('查看者', 'Viewer')
  const label = t('账户菜单', 'Account menu')
  const avatar = <Avatar className={compact ? 'size-8' : 'size-8 rounded-lg'}>
    <AvatarFallback className={compact ? '' : 'rounded-lg'}>{(username ?? role).slice(0, 2).toUpperCase()}</AvatarFallback>
  </Avatar>
  const details = <div className='grid min-w-0 flex-1 text-start text-sm leading-tight'>
    <span className='truncate font-semibold'>{title}</span><span className='truncate text-xs'>{role}</span>
  </div>
  const menu = <DropdownMenu>
    <DropdownMenuTrigger asChild>
      {compact ? <Button variant='ghost' data-sign-out-trigger aria-label={label} className='relative size-8 rounded-full'>{avatar}</Button> :
        <SidebarMenuButton size='lg' aria-label={label}
          className='data-[state=open]:bg-sidebar-accent data-[state=open]:text-sidebar-accent-foreground'>
          {avatar}{details}<ChevronsUpDown className='ms-auto size-4' />
        </SidebarMenuButton>}
    </DropdownMenuTrigger>
    <DropdownMenuContent className='w-(--radix-dropdown-menu-trigger-width) min-w-56 rounded-lg'
      side={compact || isMobile ? 'bottom' : 'right'} align='end' sideOffset={4}>
      <DropdownMenuLabel className='p-0 font-normal'>
        <div className='flex items-center gap-2 px-1 py-1.5 text-start text-sm'>{avatar}{details}</div>
      </DropdownMenuLabel>
      <DropdownMenuSeparator />
      {actor.role === 'admin' && <DropdownMenuItem onSelect={() => { setOpenMobile(false); navigate('/tenants') }}>
        <Users />{t('当前租户', 'Current tenant')}
      </DropdownMenuItem>}
      <DropdownMenuItem onSelect={() => { setOpenMobile(false); navigate('/sandboxes?view=defaults') }}>
        <Settings2 />{t('我的沙箱配置', 'My sandbox settings')}
      </DropdownMenuItem>
      {actor.role !== 'viewer' && <DropdownMenuItem onSelect={() => { setOpenMobile(false); navigate('/sandboxes?view=repository-access') }}>
        <FolderKey />{t('我的仓库授权', 'My repository access')}
      </DropdownMenuItem>}
      {username && <DropdownMenuItem onSelect={() => { setOpenMobile(false); changePassword() }}>
        <KeyRound />{t('修改密码', 'Change password')}
      </DropdownMenuItem>}
      <DropdownMenuItem className='text-destructive focus:text-destructive' onSelect={() => { setOpenMobile(false); logout() }}>
        <LogOut />{t('退出登录', 'Sign out')}
      </DropdownMenuItem>
    </DropdownMenuContent>
  </DropdownMenu>
  return compact ? menu : <SidebarMenu><SidebarMenuItem>{menu}</SidebarMenuItem></SidebarMenu>
}
