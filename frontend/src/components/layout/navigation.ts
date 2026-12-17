import {
  Activity, Building2, CalendarClock, ClipboardList, CopyCheck, FolderKanban, HardDrive,
  KeyRound, Layers3, LayoutDashboard, Monitor, Plug, Server, ServerCog, Settings, SlidersHorizontal, SquareTerminal, Users,
} from 'lucide-react'
import { useApi, usePreferences } from '@/lib/context'
import type { NavGroup } from './types'

export function useNavigation(): NavGroup[] {
  const { actor } = useApi()
  const { t } = usePreferences()
  const admin = actor.role === 'admin'
  return [
    { title: t('资源', 'Resources'), items: [
      { url: '/overview', title: t('总览', 'Overview'), icon: LayoutDashboard },
      { url: '/projects', title: t('项目', 'Projects'), icon: FolderKanban },
      { url: '/sandboxes', title: t('沙箱', 'Sandboxes'), icon: SquareTerminal },
      { url: '/operations', title: t('操作', 'Operations'), icon: Activity },
    ] },
    { title: t('运行管理', 'Runtime'), items: [
      { url: '/lifecycle', title: t('生命周期', 'Lifecycle'), icon: CalendarClock },
      { title: t('存储', 'Storage'), icon: HardDrive, items: [
        { url: '/volumes', title: t('持久卷', 'Volumes'), icon: HardDrive },
        { url: '/snapshots', title: t('虚拟机快照', 'VM snapshots'), icon: CopyCheck },
      ] },
      { url: '/network-policies', title: t('网络策略', 'Network policies'), icon: Plug },
      { title: t('基础设施', 'Infrastructure'), icon: Server, items: [
        { url: '/runtime-providers', title: t('运行提供方', 'Runtime providers'), icon: Server },
        ...(admin ? [
          { url: '/hosts', title: t('Native 节点', 'Native Hosts'), icon: ServerCog },
          { url: '/browser-providers', title: t('浏览器提供方', 'Browser providers'), icon: Monitor },
        ] : []),
      ] },
      { title: t('镜像与环境', 'Images and environments'), icon: Layers3, items: [
        { url: '/image-catalog', title: t('镜像目录', 'Image catalog'), icon: Layers3 },
        { url: '/environment-profiles', title: t('环境配置', 'Environment profiles'), icon: SlidersHorizontal },
      ] },
      { url: '/mcp-console', title: t('MCP 连接', 'MCP connection'), icon: Plug },
    ] },
    ...(admin ? [{ title: t('管理', 'Administration'), items: [
      { url: '/tenants', title: t('当前租户', 'Current tenant'), icon: Building2 },
      { url: '/users', title: t('成员与角色', 'Members and roles'), icon: Users },
      { url: '/api-keys', title: t('API 密钥', 'API keys'), icon: KeyRound },
      { url: '/settings', title: t('租户设置', 'Tenant settings'), icon: Settings },
      { url: '/audit', title: t('审计日志', 'Audit log'), icon: ClipboardList },
    ] }] : []),
  ]
}
