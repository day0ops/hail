import { QueryClientProvider } from "@tanstack/react-query";
import { createRootRoute, Outlet, useRouterState } from "@tanstack/react-router";
import { createQueryClient } from "../api/query";
import { AuthProvider, AuthSurface, useAuth } from "../auth/AuthProvider";
import { TopNav } from "../components/TopNav";
import { ThemeProvider } from "../theme/ThemeProvider";

export const Route = createRootRoute({
  component: RootLayout,
});

const queryClient = createQueryClient();

/**
 * Paths that always use the Keycloak session, whatever guest is stored: the
 * presenter pages, and the sign-in callback, which only completes that session.
 */
function isOidcOnlyPath(pathname: string): boolean {
  return pathname === "/callback" || pathname === "/ops" || pathname.startsWith("/ops/");
}

function RootLayout() {
  // The router serves /ops/ as /ops but keeps the slash, which every path check below would miss.
  const pathname = useRouterState({ select: (s) => s.location.pathname.replace(/\/+$/, "") });
  return (
    <ThemeProvider>
      <AuthProvider>
        <AuthSurface oidcOnly={isOidcOnlyPath(pathname)}>
          <QueryClientProvider client={queryClient}>
            <Shell pathname={pathname} />
          </QueryClientProvider>
        </AuthSurface>
      </AuthProvider>
    </ThemeProvider>
  );
}

function Shell({ pathname }: { pathname: string }) {
  const { status, user } = useAuth();
  // The console brings its own header, but a user without the ops role sees only a message there and needs this one.
  const ownHeader = pathname === "/ops" && (!user || user.roles.includes("ops"));
  // /join carries the brand in its own chrome, and the ended screen's nav links would only lead back to it.
  const nav = !ownHeader && pathname !== "/join" && status !== "ended";
  return (
    <div className="app">
      {nav && <TopNav />}
      <main className="app__main">
        <Outlet />
      </main>
    </div>
  );
}
