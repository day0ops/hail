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
  const pathname = useRouterState({ select: (s) => s.location.pathname });
  return (
    <ThemeProvider>
      <AuthProvider>
        <AuthSurface oidcOnly={isOidcOnlyPath(pathname)}>
          <QueryClientProvider client={queryClient}>
            <Shell bare={pathname === "/join"} />
          </QueryClientProvider>
        </AuthSurface>
      </AuthProvider>
    </ThemeProvider>
  );
}

function Shell({ bare }: { bare: boolean }) {
  const { status } = useAuth();
  // /join and the ended screen carry the brand in their own card, and nav links would only lead back to them.
  const nav = !bare && status !== "ended";
  return (
    <div className="app">
      {nav && <TopNav />}
      <main className="app__main">
        <Outlet />
      </main>
    </div>
  );
}
