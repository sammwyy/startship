import { RouterProvider } from "react-router-dom";
import { QueryClient, QueryClientProvider } from "@tanstack/react-query";
import { SessionProvider } from "./providers/SessionProvider";
import { UIProvider } from "./providers/UIProvider";
import { router } from "./router";

const client = new QueryClient({
  defaultOptions: {
    queries: { retry: false, staleTime: 1000, refetchOnWindowFocus: false },
  },
});

export default function Dashboard() {
  return (
    <QueryClientProvider client={client}>
      <SessionProvider>
        <UIProvider>
          <RouterProvider router={router} />
        </UIProvider>
      </SessionProvider>
    </QueryClientProvider>
  );
}
