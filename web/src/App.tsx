import { lazy, Suspense } from "react";
import { BootScreen } from "./components/InstanceScreen";

const Dashboard = lazy(() => import("./Dashboard"));
const PublicStatus = lazy(async () => ({
  default: (await import("./views/PublicStatusView")).PublicStatusView,
}));

export function App({ pathname }: { pathname: string }) {
  const statusSlug = pathname.match(/^\/status\/([a-z0-9-]+)$/i)?.[1];
  return (
    <Suspense fallback={statusSlug ? null : <BootScreen />}>
      {statusSlug ? <PublicStatus slug={statusSlug} /> : <Dashboard />}
    </Suspense>
  );
}
