import { QueryClientProvider } from "@tanstack/react-query";
import { createRootRoute, Outlet } from "@tanstack/react-router";
import { createQueryClient } from "../api/query";
import { AuthProvider } from "../auth/AuthProvider";
import { TopNav } from "../components/TopNav";
import { ThemeProvider } from "../theme/ThemeProvider";

export const Route = createRootRoute({
  component: RootLayout,
});

const queryClient = createQueryClient();

function RootLayout() {
  return (
    <ThemeProvider>
      <AuthProvider>
        <QueryClientProvider client={queryClient}>
          <div className="app">
            <TopNav />
            <main className="app__main">
              <Outlet />
            </main>
          </div>
        </QueryClientProvider>
      </AuthProvider>
    </ThemeProvider>
  );
}
