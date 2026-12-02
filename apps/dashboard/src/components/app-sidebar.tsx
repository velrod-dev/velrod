import { Link, useMatchRoute } from '@tanstack/react-router'
import { NetworkIcon, ServerIcon } from 'lucide-react'
import { VelrodLogo } from '@/components/velrod-logo'
import {
  Sidebar,
  SidebarContent,
  SidebarGroup,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarRail,
  useSidebar,
} from '@/components/ui/sidebar'

const navItems = [
  { title: 'Clusters', to: '/clusters', icon: NetworkIcon },
  { title: 'Machines', to: '/machines', icon: ServerIcon },
] as const

export function AppSidebar() {
  const matchRoute = useMatchRoute()
  const { setOpenMobile } = useSidebar()
  // On phones the sidebar is a drawer; following a link should dismiss it
  const closeDrawer = () => setOpenMobile(false)

  return (
    <Sidebar collapsible="icon">
      <SidebarHeader>
        <SidebarMenu>
          <SidebarMenuItem>
            <SidebarMenuButton
              size="lg"
              tooltip="Velrod"
              render={<Link to="/" activeOptions={{ exact: true }} onClick={closeDrawer} />}
            >
              <span className="flex size-8 shrink-0 items-center justify-center">
                {/* The menu button sizes every nested svg to size-4; the logo keeps the full slot */}
                <VelrodLogo className="size-8!" />
              </span>
              <span className="font-semibold">Velrod</span>
            </SidebarMenuButton>
          </SidebarMenuItem>
        </SidebarMenu>
      </SidebarHeader>
      <SidebarContent>
        <nav aria-label="Primary">
          <SidebarGroup>
            <SidebarMenu>
              {navItems.map((item) => (
                <SidebarMenuItem key={item.to}>
                  <SidebarMenuButton
                    tooltip={item.title}
                    isActive={!!matchRoute({ to: item.to, fuzzy: true })}
                    render={<Link to={item.to} onClick={closeDrawer} />}
                  >
                    <item.icon aria-hidden="true" />
                    <span>{item.title}</span>
                  </SidebarMenuButton>
                </SidebarMenuItem>
              ))}
            </SidebarMenu>
          </SidebarGroup>
        </nav>
      </SidebarContent>
      <SidebarRail />
    </Sidebar>
  )
}
