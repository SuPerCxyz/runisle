import { useLocation, useNavigate } from 'react-router-dom'
import { useQuery } from '@tanstack/react-query'
import { Boxes, Check, ChevronsUpDown, FolderKanban } from 'lucide-react'
import { useApi, usePreferences } from '@/lib/context'
import { queryPath, resource, type Page, type Project } from '@/lib/api'
import {
  DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuLabel,
  DropdownMenuSeparator, DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { SidebarMenu, SidebarMenuButton, SidebarMenuItem, useSidebar } from '@/components/ui/sidebar'

// The upstream team switcher maps to the current tenant's authorized projects.
export function TeamSwitcher({ tenant }: { tenant: string }) {
  const { isMobile, setOpenMobile } = useSidebar()
  const { actor, api } = useApi()
  const { t } = usePreferences()
  const navigate = useNavigate()
  const selected = useLocation().pathname.match(/^\/projects\/([^/]+)/)?.[1]
  const projects = useQuery({
    queryKey: ['projects', actor.tenant_id, 'switcher', actor.user_id], gcTime: 0, retry: false,
    queryFn: ({ signal }) => api.read<Page<Project>>(queryPath('/projects', { state: 'active', limit: 200 }), signal),
  })
  const active = projects.data?.items.find((item) => item.project_id === selected)
  function go(url: string) {
    setOpenMobile(false)
    navigate(url)
  }
  return (
    <SidebarMenu>
      <SidebarMenuItem>
        <DropdownMenu>
          <DropdownMenuTrigger asChild>
            <SidebarMenuButton size='lg' aria-label={t('切换项目', 'Switch project')}
              className='data-[state=open]:bg-sidebar-accent data-[state=open]:text-sidebar-accent-foreground'>
              <div className='flex aspect-square size-8 items-center justify-center rounded-lg bg-sidebar-primary text-sidebar-primary-foreground'>
                <Boxes className='size-4' />
              </div>
              <div className='grid min-w-0 flex-1 text-start text-sm leading-tight'>
                <span className='truncate font-semibold'>RunIsle</span>
                <span className='truncate text-xs'>{active?.name ?? tenant}</span>
              </div>
              <ChevronsUpDown className='ms-auto' />
            </SidebarMenuButton>
          </DropdownMenuTrigger>
          <DropdownMenuContent className='w-(--radix-dropdown-menu-trigger-width) min-w-56 rounded-lg'
            align='start' side={isMobile ? 'bottom' : 'right'} sideOffset={4}>
            <DropdownMenuLabel className='text-xs text-muted-foreground'>{t('切换项目', 'Switch project')}</DropdownMenuLabel>
            {projects.isPending && <DropdownMenuItem disabled>{t('正在加载…', 'Loading…')}</DropdownMenuItem>}
            {projects.isError && <DropdownMenuItem onSelect={() => void projects.refetch()}>{t('重试', 'Try again')}</DropdownMenuItem>}
            {projects.isSuccess && projects.data.items.map((project) =>
              <DropdownMenuItem key={project.project_id} onSelect={() => go(resource('projects', project.project_id))} className='gap-2 p-2'>
                <div className='flex size-6 shrink-0 items-center justify-center rounded-sm border'><FolderKanban className='size-4' /></div>
                <span className='truncate'>{project.name}</span>
                {active === project && <Check className='ms-auto' />}
              </DropdownMenuItem>)}
            <DropdownMenuSeparator />
            <DropdownMenuItem className='gap-2 p-2' onSelect={() => go('/projects')}>
              <FolderKanban />{t('全部项目', 'All projects')}
            </DropdownMenuItem>
          </DropdownMenuContent>
        </DropdownMenu>
      </SidebarMenuItem>
    </SidebarMenu>
  )
}
