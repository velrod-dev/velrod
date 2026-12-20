import { Link, useMatchRoute } from '@tanstack/react-router'
import { BoxesIcon, LayoutDashboardIcon, NetworkIcon, ServerIcon, UsersIcon } from 'lucide-react'
import { UserMenu } from '@/components/user-menu'
import { useAllowed } from '@/hooks/use-allowed'
import { VelrodLogo } from '@/components/velrod-logo'
import {
  Sidebar,
  SidebarContent,
  SidebarFooter,
  SidebarGroup,
  SidebarHeader,
  SidebarMenu,
  SidebarMenuButton,
  SidebarMenuItem,
  SidebarRail,
  SidebarTrigger,
  useSidebar,
} from '@/components/ui/sidebar'

// Users is for admins alone, as the page is
const navItems = [
  { title: 'Overview', to: '/', icon: LayoutDashboardIcon, admin: false },
  { title: 'Projects', to: '/projects', icon: BoxesIcon, admin: false },
  { title: 'Clusters', to: '/clusters', icon: NetworkIcon, admin: false },
  { title: 'Nodes', to: '/nodes', icon: ServerIcon, admin: false },
  { title: 'Users', to: '/users', icon: UsersIcon, admin: true },
] as const

export function AppSidebar() {
  const matchRoute = useMatchRoute()
  const { setOpenMobile } = useSidebar()
  const administer = useAllowed('administer')
  // On phones the sidebar is a drawer; following a link should dismiss it
  const closeDrawer = () => setOpenMobile(false)

  return (
    <Sidebar variant="inset" collapsible="icon">
      <SidebarHeader className="flex-row items-center justify-between px-1 py-1.5 group-data-[collapsible=icon]:flex-col group-data-[collapsible=icon]:px-2">
        <Link
          to="/"
          onClick={closeDrawer}
          className="flex h-8 min-w-0 items-center gap-2 rounded-md px-1 outline-none focus-visible:outline-hidden ring-sidebar-ring focus-visible:ring-2 group-data-[collapsible=icon]:w-8 group-data-[collapsible=icon]:justify-center group-data-[collapsible=icon]:px-0"
        >
          <VelrodLogo className="shrink-0" />
          {/* Visually hidden, not removed, when collapsed: it stays the link's name */}
          <span className="truncate text-[0.9375rem] font-semibold tracking-tight group-data-[collapsible=icon]:sr-only">
            Velrod
          </span>
        </Link>
        <SidebarTrigger className="text-muted-foreground" />
      </SidebarHeader>
      <SidebarContent>
        <nav aria-label="Primary">
          <SidebarGroup className="px-0 group-data-[collapsible=icon]:px-2">
            <SidebarMenu className="gap-0.5">
              {navItems.filter((item) => !item.admin || administer).map((item) => (
                <SidebarMenuItem key={item.to}>
                  <SidebarMenuButton
                    tooltip={item.title}
                    // Every page is under /, so only the home page itself makes Overview current
                    isActive={!!matchRoute({ to: item.to, fuzzy: item.to !== '/' })}
                    render={<Link to={item.to} onClick={closeDrawer} />}
                    className="px-3 text-muted-foreground"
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
      <SidebarFooter className="px-0 group-data-[collapsible=icon]:px-2">
        <UserMenu />
      </SidebarFooter>
      <SidebarRail />
    </Sidebar>
  )
}
